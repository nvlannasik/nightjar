package inspect

import (
	"context"
	"encoding/json"
	"net/url"
	"path"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type crdVersion struct {
	Name    string `json:"name"`
	Served  bool   `json:"served"`
	Storage bool   `json:"storage"`
}

type crdRow struct {
	Name        string            `json:"name"`
	Group       string            `json:"group"`
	Scope       string            `json:"scope"`
	Versions    []crdVersion      `json:"versions"`
	Established string            `json:"established,omitempty"`
	Age         *mcpserver.JSTime `json:"age,omitempty"`
}

func listCRDs(ctx context.Context, kc kubernetes.Interface, _ mcpserver.Args) (any, error) {
	var res struct {
		Items []struct {
			Metadata metav1.ObjectMeta `json:"metadata"`
			Spec     struct {
				Group    string       `json:"group"`
				Scope    string       `json:"scope"`
				Versions []crdVersion `json:"versions"`
			} `json:"spec"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := getJSON(ctx, kc, "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", nil, &res); err != nil {
		return nil, err
	}
	rows := make([]crdRow, 0, len(res.Items))
	for _, c := range res.Items {
		row := crdRow{Name: c.Metadata.Name, Group: c.Spec.Group, Scope: c.Spec.Scope, Versions: c.Spec.Versions, Age: k8s.Age(c.Metadata.CreationTimestamp)}
		if row.Versions == nil {
			row.Versions = []crdVersion{}
		}
		for _, cond := range c.Status.Conditions {
			if cond.Type == "Established" {
				row.Established = cond.Status
				break
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// customResourcePath is the path client-node's CustomObjectsApi builds: cluster-scoped without a
// namespace ("" is absent: `namespace ? ... : ...`), one object with a name.
func customResourcePath(a mcpserver.Args) string {
	p := "/apis/" + url.PathEscape(a.Str("group")) + "/" + url.PathEscape(a.Str("version"))
	if ns := a.Str("namespace"); ns != "" {
		p += "/namespaces/" + url.PathEscape(ns)
	}
	p += "/" + url.PathEscape(a.Str("plural"))
	if name := a.Str("name"); name != "" {
		p += "/" + url.PathEscape(name)
	}
	return path.Clean(p)
}

func getCustomResources(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
	for _, k := range []string{"group", "version", "plural"} {
		if a.Str(k) == "" {
			return nil, &mcpserver.ValidationError{Msg: k + ": Too small: expected string to have >=1 characters"}
		}
	}
	res := kc.CoreV1().RESTClient().Get().AbsPath(customResourcePath(a)).Do(ctx)
	if err := res.Error(); err != nil { // Error, not Raw: only it reads the API's own Status message
		return nil, err
	}
	raw, err := res.Raw()
	if err != nil {
		return nil, err
	}
	if a.Str("name") != "" { // the full object: spec + status (a HelmRelease's chart, values, sourceRef)
		return mcpserver.Normalize(raw)
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return k8s.CompactCustomResources(list.Items, false)
}

func crdTools(c *k8s.Clients) []mcpserver.Tool {
	return []mcpserver.Tool{
		k8s.Def(c, "k8s_list_crds", "Failed to list CRDs", listCRDs),
		k8s.DefL(c, "k8s_get_custom_resources", func(a mcpserver.Args) string {
			return "Failed to read " + a.Str("plural") + "." + a.Str("group")
		}, getCustomResources),
	}
}
