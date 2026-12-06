package inspect

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// k8s_change_timeline: the reads behind the pure diffing in changes.go. Each source is read
// independently and a failing one is NAMED in `unread`: the agent must never read "helm: 403"
// as "no Helm upgrade happened".

const maxChanges = 50

type rolloutGroup struct {
	workload  string
	revisions []revision
}

type helmRelease struct {
	name, namespace string
	history         []helmEntry
}

type timelineSources interface {
	rollouts(ctx context.Context, namespace string) ([]rolloutGroup, error)
	helmReleases(ctx context.Context, namespace string) ([]helmRelease, error)
	configMaps(ctx context.Context, namespace string) ([]configMapMeta, error)
}

type helmReleaseRef struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type timeline struct {
	Namespace string `json:"namespace"`
	Window    struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"window"`
	Changes      []change         `json:"changes"`
	HelmReleases []helmReleaseRef `json:"helmReleases"`
	Unread       []string         `json:"unread"`
}

// unreadMsg is the API's own reason, not the raw HTTP dump: the same helper withUpstream uses, so
// `unread` reads like every other upstream failure here.
func unreadMsg(err error) string { return k8s.JSSlice(mcpserver.ConciseCause(err), 200) }

func buildTimeline(ctx context.Context, src timelineSources, namespace string, sinceHours float64, now time.Time) timeline {
	w := window{now.Add(-time.Duration(sinceHours * float64(time.Hour))), now}
	out := timeline{Namespace: namespace, Changes: []change{}, HelmReleases: []helmReleaseRef{}, Unread: []string{}}
	changes := []change{}
	var referenced map[string]bool
	if groups, err := src.rollouts(ctx, namespace); err != nil {
		out.Unread = append(out.Unread, "rollout: "+unreadMsg(err))
	} else {
		var current []podTemplate
		for _, g := range groups {
			changes = append(changes, rolloutChanges(g.workload, g.revisions, w)...)
			// the templates in use now are each workload's newest revision
			newest := slicesMaxRevision(g.revisions)
			current = append(current, newest.template)
		}
		referenced = referencedConfigMaps(current)
	}
	if releases, err := src.helmReleases(ctx, namespace); err != nil {
		out.Unread = append(out.Unread, "helm: "+unreadMsg(err))
	} else {
		for _, h := range releases {
			out.HelmReleases = append(out.HelmReleases, helmReleaseRef{h.name, h.namespace})
			changes = append(changes, helmChanges(h.name, h.history, w)...)
		}
	}
	if cms, err := src.configMaps(ctx, namespace); err != nil {
		out.Unread = append(out.Unread, "config: "+unreadMsg(err))
	} else {
		changes = append(changes, configChanges(cms, referenced, w)...)
	}
	sort.SliceStable(changes, func(i, j int) bool { return strings.Compare(changes[j].At, changes[i].At) < 0 }) // newest first
	out.Changes = changes[:min(maxChanges, len(changes))]
	out.Window.From, out.Window.To = mcpserver.ISOFromMillis(float64(w.from.UnixMilli())), mcpserver.ISOFromMillis(float64(w.to.UnixMilli()))
	return out
}

// slicesMaxRevision is revisions sorted by revision descending, first (a tie keeps the earlier).
func slicesMaxRevision(revs []revision) revision {
	best := revs[0]
	for _, r := range revs[1:] {
		if r.revision > best.revision {
			best = r
		}
	}
	return best
}

// sinceHoursArg is z.number().int().min(1).max(168).default(24).
func sinceHoursArg(a mcpserver.Args) (float64, error) {
	v, ok := a["sinceHours"].(float64)
	switch {
	case !ok:
		return 24, nil
	case v != math.Trunc(v):
		return 0, &mcpserver.ValidationError{Msg: "sinceHours: Invalid input: expected int, received number"}
	case v < 1:
		return 0, &mcpserver.ValidationError{Msg: "sinceHours: Too small: expected number to be >=1"}
	case v > 168:
		return 0, &mcpserver.ValidationError{Msg: "sinceHours: Too big: expected number to be <=168"}
	}
	return v, nil
}

func changesTool(c *k8s.Clients, now func() time.Time) mcpserver.Tool {
	return mcpserver.Def("k8s_change_timeline", func(ctx context.Context, a mcpserver.Args) (any, error) {
		hours, err := sinceHoursArg(a)
		if err != nil {
			return nil, err
		}
		return buildTimeline(ctx, k8sSources{c}, k8s.Namespace(a), hours, now()), nil
	})
}

// k8sSources reads the three sources. With no usable kubeconfig each one fails with it, as
// getApi() threw inside each async source.
type k8sSources struct{ c *k8s.Clients }

func (s k8sSources) get(ctx context.Context, p string, out any) error {
	if err := s.c.Ready(); err != nil {
		return err
	}
	return getJSON(ctx, s.c.Kube, p, nil, out)
}

type wireMeta struct {
	Name              string            `json:"name"`
	Annotations       map[string]string `json:"annotations"`
	CreationTimestamp *string           `json:"creationTimestamp"`
	OwnerReferences   []struct {
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Controller bool   `json:"controller"`
	} `json:"ownerReferences"`
	ManagedFields []struct {
		Time *string `json:"time"`
	} `json:"managedFields"`
}

// controller is the first owner reference marked as the controller.
func (m wireMeta) controller() (kind, name string, ok bool) {
	for _, o := range m.OwnerReferences {
		if o.Controller {
			return o.Kind, o.Name, true
		}
	}
	return "", "", false
}

// isoOf is ts() of a client-node Date: toISOString, "" when there is none.
func isoOf(s *string) string {
	if s == nil || *s == "" {
		return ""
	}
	ms := mcpserver.ParseJSDate(*s)
	if math.IsNaN(ms) {
		return ""
	}
	return mcpserver.ISOFromMillis(ms)
}

type groupBook struct {
	order  []string
	groups map[string][]revision
}

func (g *groupBook) push(workload string, r revision) {
	if g.groups == nil {
		g.groups = map[string][]revision{}
	}
	if _, ok := g.groups[workload]; !ok {
		g.order = append(g.order, workload)
	}
	g.groups[workload] = append(g.groups[workload], r)
}

func (s k8sSources) rollouts(ctx context.Context, ns string) ([]rolloutGroup, error) {
	var rs struct {
		Items []struct {
			Metadata wireMeta `json:"metadata"`
			Spec     struct {
				Template json.RawMessage `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	var cr struct {
		Items []struct {
			Metadata wireMeta        `json:"metadata"`
			Revision float64         `json:"revision"`
			Data     json.RawMessage `json:"data"`
		} `json:"items"`
	}
	if err := s.get(ctx, "/apis/apps/v1/namespaces/"+ns+"/replicasets", &rs); err != nil {
		return nil, err
	}
	if err := s.get(ctx, "/apis/apps/v1/namespaces/"+ns+"/controllerrevisions", &cr); err != nil {
		return nil, err
	}
	var book groupBook
	for _, r := range rs.Items {
		kind, name, _ := r.Metadata.controller()
		ann, has := r.Metadata.Annotations["deployment.kubernetes.io/revision"]
		quoted, _ := json.Marshal(ann)
		rev := mcpserver.JSNumber(quoted)
		if !has {
			rev = math.NaN()
		}
		if kind != "Deployment" || math.IsNaN(rev) || math.IsInf(rev, 0) {
			continue
		}
		book.push("Deployment/"+name, revision{rev, isoOf(r.Metadata.CreationTimestamp), parseTemplate(r.Spec.Template, true)})
	}
	for _, c := range cr.Items {
		kind, name, _ := c.Metadata.controller()
		if kind != "StatefulSet" && kind != "DaemonSet" {
			continue
		}
		var data struct {
			Spec struct {
				Template json.RawMessage `json:"template"`
			} `json:"spec"`
		}
		_ = json.Unmarshal(c.Data, &data)
		book.push(kind+"/"+name, revision{c.Revision, isoOf(c.Metadata.CreationTimestamp), parseTemplate(data.Spec.Template, false)})
	}
	out := []rolloutGroup{}
	for _, w := range book.order {
		out = append(out, rolloutGroup{w, book.groups[w]})
	}
	return out, nil
}

func (s k8sSources) helmReleases(ctx context.Context, ns string) ([]helmRelease, error) {
	var res struct {
		Items []struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Spec struct {
				TargetNamespace *string `json:"targetNamespace"`
			} `json:"spec"`
			Status struct {
				History []struct {
					Version      *float64 `json:"version"`
					ChartVersion *string  `json:"chartVersion"`
					ConfigDigest *string  `json:"configDigest"`
					LastDeployed *string  `json:"lastDeployed"`
				} `json:"history"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := s.get(ctx, "/apis/helm.toolkit.fluxcd.io/v2/helmreleases", &res); err != nil {
		return nil, err
	}
	out := []helmRelease{}
	for _, h := range res.Items {
		target := h.Metadata.Namespace
		if h.Spec.TargetNamespace != nil {
			target = *h.Spec.TargetNamespace
		}
		if target != ns {
			continue
		}
		rel := helmRelease{name: h.Metadata.Name, namespace: h.Metadata.Namespace, history: []helmEntry{}}
		for _, e := range h.Status.History {
			rel.history = append(rel.history, helmEntry{e.Version, e.ChartVersion, e.ConfigDigest, e.LastDeployed})
		}
		out = append(out, rel)
	}
	return out, nil
}

// configMaps lists full ConfigMaps for their managedFields (ponytail: a metadata-only list if a
// namespace's ConfigMaps get large).
func (s k8sSources) configMaps(ctx context.Context, ns string) ([]configMapMeta, error) {
	var res struct {
		Items []struct {
			Metadata wireMeta `json:"metadata"`
		} `json:"items"`
	}
	if err := s.get(ctx, "/api/v1/namespaces/"+ns+"/configmaps", &res); err != nil {
		return nil, err
	}
	out := []configMapMeta{}
	for _, c := range res.Items {
		cm := configMapMeta{name: c.Metadata.Name}
		for _, f := range c.Metadata.ManagedFields {
			if t := isoOf(f.Time); t != "" {
				cm.fields = append(cm.fields, t)
			}
		}
		out = append(out, cm)
	}
	return out, nil
}
