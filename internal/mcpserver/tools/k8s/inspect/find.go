package inspect

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/contracts/tools"
	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Every object carrying one EXACT name, across the kinds people name things by (find.ts), for the
// request that names an object and not its kind. Measured on bench C10: "clean up bench-c10-cache"
// assumed a Deployment, listed Deployments and answered "No deployment named ... found". It was a
// Service. An empty lookup reads exactly like absence.
//
// Exact names only, deliberately: a tool that returned "similar" names would hand the model the
// near-match candidate prompts/system.md has a measured rule against. A kind that could not be
// read is REPORTED, never dropped: "nothing found" among kinds that were not searched is not a
// finding.

// objectName is DNS-1123, every name a namespaced object can carry. Validated because the name is
// spliced into a fieldSelector: a comma there would add a second selector the caller never wrote.
var objectName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

// findKinds are the kinds a person names in a sentence. ReplicaSets are left out on purpose: their
// names carry a template hash nobody types, and a workload match already leads to them.
var findKinds = []struct{ kind, base, plural string }{
	{"Deployment", "/apis/apps/v1", "deployments"},
	{"StatefulSet", "/apis/apps/v1", "statefulsets"},
	{"DaemonSet", "/apis/apps/v1", "daemonsets"},
	{"CronJob", "/apis/batch/v1", "cronjobs"},
	{"Job", "/apis/batch/v1", "jobs"},
	{"Pod", "/api/v1", "pods"},
	{"Service", "/api/v1", "services"},
	{"Ingress", "/apis/networking.k8s.io/v1", "ingresses"},
	{"ConfigMap", "/api/v1", "configmaps"},
	{"Secret", "/api/v1", "secrets"}, // name only: nothing below reads anything but metadata
	{"ServiceAccount", "/api/v1", "serviceaccounts"},
	{"PersistentVolumeClaim", "/api/v1", "persistentvolumeclaims"},
}

type nameMatch struct {
	Kind      string        `json:"kind"`
	Namespace string        `json:"namespace,omitempty"`
	ManagedBy k8s.ManagedBy `json:"managedBy"`
	CreatedAt string        `json:"createdAt,omitempty"`
	OwnedBy   string        `json:"ownedBy,omitempty"`
}

// kindResult is the per-kind outcome before summarising: the items found, or that it failed.
type kindResult struct {
	kind   string
	items  []metav1.ObjectMeta
	failed bool
}

type nameAnswer struct {
	Name        string      `json:"name"`
	Scope       string      `json:"scope"`
	IsNamespace bool        `json:"isNamespace,omitempty"`
	Matches     []nameMatch `json:"matches"`
	Searched    []string    `json:"searched"`
	Unreadable  []string    `json:"unreadable,omitempty"`
	Note        string      `json:"note"`
}

// matchesOf flattens the per-kind results: the matches, the kinds that carry the name, the kinds
// searched and the kinds that could not be read.
func matchesOf(results []kindResult) (matches []nameMatch, kinds, searched, unreadable []string) {
	matches, kinds, searched, unreadable = []nameMatch{}, []string{}, []string{}, []string{}
	for _, r := range results {
		if r.failed {
			unreadable = append(unreadable, r.kind)
			continue
		}
		searched = append(searched, r.kind)
		for _, m := range r.items {
			matches = append(matches, matchOf(r.kind, m))
			if !contains(kinds, r.kind) {
				kinds = append(kinds, r.kind)
			}
		}
	}
	return matches, kinds, searched, unreadable
}

func matchOf(kind string, m metav1.ObjectMeta) nameMatch {
	p := k8s.ProvenanceOf(m.Labels, m.Annotations, m.CreationTimestamp.Time)
	nm := nameMatch{Kind: kind, Namespace: m.Namespace, ManagedBy: p.ManagedBy, CreatedAt: p.CreatedAt}
	for _, o := range m.OwnerReferences {
		if o.Controller != nil && *o.Controller {
			if o.Kind != "" && o.Name != "" {
				nm.OwnedBy = o.Kind + "/" + o.Name
			}
			break
		}
	}
	return nm
}

func summarizeByName(name, namespace string, results []kindResult, isNamespace bool) nameAnswer {
	matches, kinds, searched, unreadable := matchesOf(results)
	scope := "any namespace"
	if namespace != "" {
		scope = "namespace `" + namespace + "`"
	}
	note := nameNote(name, scope, kinds, len(matches), isNamespace)
	// Said in the RESULT, not only in the prompt: the result is what the model reads right before
	// it picks its next call. The agent's injection detector exempts this sentence by its exact
	// words; reword both together.
	if len(matches) > 0 {
		note += tools.FindByNameHint
	}
	if len(unreadable) > 0 {
		note += fmt.Sprintf(" Could NOT read: %s — absence there is unknown, not established.", strings.Join(unreadable, ", "))
	}
	out := nameAnswer{Name: name, Scope: "all namespaces", IsNamespace: isNamespace, Matches: matches, Searched: searched, Unreadable: unreadable, Note: note}
	if namespace != "" {
		out.Scope = namespace
	}
	return out
}

func contains(s []string, v string) bool {
	for _, e := range s {
		if e == v {
			return true
		}
	}
	return false
}

func nameNote(name, scope string, kinds []string, matches int, isNamespace bool) string {
	switch {
	case isNamespace:
		// Bench C05: "how is bench-c05 doing?" sent the NAMESPACE name here, the answer said
		// nothing carried it, and the model filled the gap with invented object names.
		note := fmt.Sprintf("`%s` is a NAMESPACE. Ask about what is in it with namespace-scoped tools (k8s_cluster_health or k8s_list_pods with namespace `%s`)", name, name)
		if matches > 0 {
			return note + "; an object inside some namespace also carries the name — see matches."
		}
		return note + ", not with this lookup."
	case matches == 0:
		return fmt.Sprintf("Nothing named `%s` exists in %s among the kinds searched. That IS evidence of absence for those kinds — but only for them: a custom resource can still carry the name (k8s_get_custom_resources).", name, scope)
	case len(kinds) > 1:
		return fmt.Sprintf("`%s` is carried by more than one kind (%s). Say which one you mean before acting on it — they are different objects that merely share a name.", name, strings.Join(kinds, ", "))
	}
	in := ""
	if matches > 1 {
		in = " in " + strconv.Itoa(matches) + " namespaces"
	}
	return fmt.Sprintf("`%s` is a %s%s. Use that kind with the tools for it.", name, kinds[0], in)
}

func listByName(ctx context.Context, kc kubernetes.Interface, cfg mcpserver.Config, namespace, name string) []kindResult {
	params := map[string]string{"fieldSelector": "metadata.name=" + name, "timeoutSeconds": strconv.Itoa(int(math.Ceil(cfg.UpstreamTimeout.Seconds())))}
	results := make([]kindResult, len(findKinds))
	var wg sync.WaitGroup
	for i, k := range findKinds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := k.base + "/" + k.plural
			if namespace != "" {
				p = k.base + "/namespaces/" + namespace + "/" + k.plural
			}
			var res struct {
				Items []struct {
					Metadata metav1.ObjectMeta `json:"metadata"`
				} `json:"items"`
			}
			r := kindResult{kind: k.kind}
			if err := getJSON(ctx, kc, p, params, &res); err != nil {
				r.failed = true
			}
			for _, it := range res.Items {
				r.items = append(r.items, it.Metadata)
			}
			results[i] = r
		}()
	}
	wg.Wait()
	return results
}

func findTool(c *k8s.Clients, cfg mcpserver.Config) mcpserver.Tool {
	return k8s.DefL(c, "k8s_find_by_name", func(a mcpserver.Args) string { return "Failed to look up objects named " + a.Str("name") },
		func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			name := a.Str("name")
			if len(name) > 253 {
				return nil, &mcpserver.ValidationError{Msg: "name: Too big: expected string to have <=253 characters"}
			}
			if !objectName.MatchString(name) {
				return nil, &mcpserver.ValidationError{Msg: "name: must be a Kubernetes object name: lowercase letters, digits, '-' and '.'"}
			}
			_, nsErr := kc.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
			return summarizeByName(name, a.Str("namespace"), listByName(ctx, kc, cfg, a.Str("namespace"), name), nsErr == nil), nil
		})
}
