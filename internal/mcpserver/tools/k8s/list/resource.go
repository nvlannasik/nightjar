package list

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type apiResourcesAnswer struct {
	Core   coreRow    `json:"core"`
	Groups []groupRow `json:"groups"`
}

type coreRow struct {
	APIVersion string           `json:"apiVersion"`
	Resources  []apiResourceRow `json:"resources"`
}

type apiResourceRow struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Namespaced bool   `json:"namespaced"`
}

type groupRow struct {
	Group            string   `json:"group"`
	PreferredVersion string   `json:"preferredVersion"`
	Versions         []string `json:"versions"`
}

// listAPIResources is the cluster-specific GVK map the agent needs to drive k8s_get_resource:
// the core (/api/v1) kinds and every API group with its versions. CRD types and their plurals
// are k8s_list_crds.
func listAPIResources(ctx context.Context, kc kubernetes.Interface, _ mcpserver.Args) (any, error) {
	core, err := kc.Discovery().ServerResourcesForGroupVersion("v1")
	if err != nil {
		return nil, err
	}
	// The legacy /apis, as ApisApi.getAPIVersions reads it. ServerGroups() asks for aggregated
	// discovery (>= 1.30) and drops a Stale version, so a group whose APIService is down
	// (metrics-server) would print with no versions.
	rawGroups, err := kc.Discovery().RESTClient().Get().AbsPath("/apis").Do(ctx).Raw()
	if err != nil {
		return nil, err
	}
	var groups metav1.APIGroupList
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return nil, err
	}
	out := apiResourcesAnswer{Core: coreRow{APIVersion: "v1", Resources: []apiResourceRow{}}, Groups: []groupRow{}}
	for _, r := range core.APIResources {
		if !strings.Contains(r.Name, "/") { // drop subresources (pods/log, pods/status)
			out.Core.Resources = append(out.Core.Resources, apiResourceRow{r.Name, r.Kind, r.Namespaced})
		}
	}
	for _, g := range groups.Groups {
		if g.Name == "" { // /apis has none; tolerate a server that lists it
			continue
		}
		versions := k8s.MapItems(g.Versions, func(v *metav1.GroupVersionForDiscovery) string { return v.GroupVersion })
		out.Groups = append(out.Groups, groupRow{g.Name, g.PreferredVersion.GroupVersion, versions})
	}
	return out, nil
}

// resourcePath is KubernetesObjectApi.specUriPath: the REST path the kind lives at, found by
// discovery. Like client-node it lowercases the whole path, and a namespaced read without a
// namespace reads "default" (a list without one spans the cluster).
func resourcePath(apiVersion string, r metav1.APIResource, ns, name string) string {
	root := "/api/" + apiVersion
	if strings.Contains(apiVersion, "/") {
		root = "/apis/" + apiVersion
	}
	parts := []string{root}
	if r.Namespaced {
		if ns == "" && name != "" {
			ns = "default"
		}
		if ns != "" {
			parts = append(parts, "namespaces", url.PathEscape(ns))
		}
	}
	parts = append(parts, r.Name)
	if name != "" {
		parts = append(parts, url.PathEscape(name))
	}
	return strings.ToLower(strings.Join(parts, "/"))
}

func lookupResource(kc kubernetes.Interface, apiVersion, kind string) (metav1.APIResource, error) {
	list, err := kc.Discovery().ServerResourcesForGroupVersion(apiVersion)
	if err != nil {
		var st apierrors.APIStatus
		if errors.As(err, &st) { // the API's own message, as conciseCause prefers it
			return metav1.APIResource{}, err
		}
		return metav1.APIResource{}, fmt.Errorf("Failed to fetch resource metadata for %s/%s: %w", apiVersion, kind, err)
	}
	for _, r := range list.APIResources {
		if r.Kind == kind {
			return r, nil
		}
	}
	return metav1.APIResource{}, fmt.Errorf("Unrecognized API version and kind: %s %s", apiVersion, kind)
}

func getResource(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
	for _, k := range []string{"api_version", "kind"} {
		if a.Str(k) == "" {
			return nil, &mcpserver.ValidationError{Msg: k + ": Too small: expected string to have >=1 characters"}
		}
	}
	r, err := lookupResource(kc, a.Str("api_version"), a.Str("kind"))
	if err != nil {
		return nil, err
	}
	res := kc.CoreV1().RESTClient().Get().AbsPath(resourcePath(a.Str("api_version"), r, a.Str("namespace"), a.Str("name"))).Do(ctx)
	if err := res.Error(); err != nil { // Error, not Raw: only it reads the API's own Status message
		return nil, err
	}
	raw, err := res.Raw()
	if err != nil {
		return nil, err
	}
	if a.Str("name") != "" {
		if isCoreSecret(a.Str("api_version"), r.Kind) {
			return readSecret(raw)
		}
		return readObject(raw)
	}
	return listObjects(raw)
}

// listObjects is the compact list. A kind client-node has a model for comes back from it with
// Dates; a custom resource list is plain JSON.
func listObjects(raw []byte) (any, error) {
	var env struct {
		APIVersion, Kind string
		Items            []json.RawMessage
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	return k8s.CompactCustomResources(env.Items, scheme.Scheme.Recognizes(schema.FromAPIVersionAndKind(env.APIVersion, env.Kind)))
}

// readObject is the full object, as client-node hands it back. A kind it has a model for is
// rebuilt from that model (keys in the model's order, dates as Dates, fields the model lacks
// dropped); any other is a KubernetesObject: apiVersion, kind and a modelled metadata first, the
// rest as the API sent it.
func readObject(raw []byte) (any, error) {
	var head struct{ APIVersion, Kind string }
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, err
	}
	if gvk := schema.FromAPIVersionAndKind(head.APIVersion, head.Kind); scheme.Scheme.Recognizes(gvk) {
		obj, err := scheme.Scheme.New(gvk)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, obj); err != nil {
			return nil, err
		}
		b, err := k8s.ModelJSON(obj, raw)
		return json.RawMessage(b), err
	}
	return genericObject(raw)
}

// topLevel reads a JSON object's members in order (a repeated key keeps its first place, last value).
func topLevel(raw []byte) ([]string, map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, errors.New("Unable to deseriliaze non-Kubernetes object")
	}
	var keys []string
	vals := map[string]json.RawMessage{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		if _, dup := vals[k]; !dup {
			keys = append(keys, k)
		}
		vals[k] = v
	}
	return keys, vals, nil
}

// member is one value of a KubernetesObject: metadata is rebuilt from V1ObjectMeta, the rest is
// plain JSON.
func member(k string, v json.RawMessage) ([]byte, error) {
	if k != "metadata" || string(v) == "null" {
		return mcpserver.Normalize(v)
	}
	var m metav1.ObjectMeta
	if err := json.Unmarshal(v, &m); err != nil {
		return nil, err
	}
	return k8s.ModelJSON(&m, v)
}

func genericObject(raw []byte) (any, error) {
	keys, vals, err := topLevel(raw)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for _, k := range append([]string{"apiVersion", "kind", "metadata"}, keys...) {
		v, ok := vals[k]
		if !ok {
			continue
		}
		delete(vals, k) // metadata is in keys too; the second visit finds nothing
		mv, err := member(k, v)
		if err != nil {
			return nil, err
		}
		if out.Len() > 1 {
			out.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		out.Write(kb)
		out.WriteByte(':')
		out.Write(mv)
	}
	out.WriteByte('}')
	return json.RawMessage(out.Bytes()), nil
}

func resourceTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{
		k8s.Def(c, "k8s_list_api_resources", "Failed to list API resources", listAPIResources),
		k8s.DefL(c, "k8s_get_resource", func(a mcpserver.Args) string {
			return fmt.Sprintf("Failed to get %s/%s", a.Str("api_version"), a.Str("kind"))
		}, getResource),
	}
}
