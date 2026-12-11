package gitops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

const (
	devPrefix = "apps/dev/applications"
	stgPrefix = "apps/stg/applications"
	inventory = `{"scanned":{"namespaces":1,"complete":true},"namespaces":[{"name":"sample-apps","workloads":[{"kind":"Deployment","name":"orders-api","desired":1,"images":["x:1"],"managedBy":{"type":"helmrelease","name":"orders-api","namespace":"flux-app"}}],"services":[],"ingresses":[]}]}`
)

var regDevStg = cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}

// fluxTools is a cluster's MCP server for what Task 6 reads: the HelmRelease's labels and the Flux
// Kustomization's spec.path, per the cluster the ctx is bound to. A cluster missing from paths has a
// Kustomization nobody can read.
type fluxTools struct {
	paths map[string]string
	mu    sync.Mutex
	asked []string // "<cluster>:<plural>"
}

func (*fluxTools) Connect(context.Context) error { return nil }
func (*fluxTools) Close() error                  { return nil }
func (*fluxTools) Ping(context.Context) error    { return nil }
func (*fluxTools) ListTools(context.Context) ([]llm.ToolDefinition, error) {
	return nil, nil
}
func (f *fluxTools) CallTool(ctx context.Context, name string, a map[string]any) (string, error) {
	cl, _, _ := cluster.Current(ctx)
	switch name {
	case "k8s_change_timeline":
		return `{"changes":[],"helmReleases":[{"name":"orders-api","namespace":"flux-app"}],"unread":[]}`, nil
	case "k8s_cluster_inventory":
		return inventory, nil
	case "k8s_get_custom_resources":
		plural, _ := a["plural"].(string)
		f.mu.Lock()
		f.asked = append(f.asked, cl+":"+plural)
		f.mu.Unlock()
		if plural == "helmreleases" {
			return `{"metadata":{"labels":{"kustomize.toolkit.fluxcd.io/name":"apps","kustomize.toolkit.fluxcd.io/namespace":"flux-system"}}}`, nil
		}
		if p, ok := f.paths[cl]; ok {
			return fmt.Sprintf(`{"spec":{"path":"./%s/"}}`, p), nil
		}
		return `Error: kustomizations.kustomize.toolkit.fluxcd.io "apps" not found`, nil
	}
	return `{"resultType":"vector","result":[]}`, nil
}

func (f *fluxTools) changesDeps(c Client) changes.Deps {
	return changes.Deps{Tools: f, History: HistorySource{C: c}, Overlay: OverlayResolverFor(f), Reg: regDevStg, Now: func() time.Time { return time.UnixMilli(1_700_000_000_000) }}
}

func (f *fluxTools) sources(c Client) onboarding.Sources {
	return onboarding.Sources{Tools: f, Locator: LocateSource{C: c}, Overlay: OverlayResolverFor(f), Reg: regDevStg, Now: func() time.Time { return time.UnixMilli(1_700_000_000_000) }}
}

func collect(t *testing.T, d changes.Deps, clusterLabel string) *changes.ChangeTimeline {
	t.Helper()
	labels := map[string]string{"namespace": "sample-apps", "cluster": clusterLabel}
	tl, err := changes.CollectChanges(context.Background(), d, labels, time.UnixMilli(1_700_000_000_000), []string{"orders-api"}, "")
	if err != nil || tl == nil {
		t.Fatalf("timeline %v %v", tl, err)
	}
	return tl
}

func TestHistoryResolvesTheOverlayUnderTheAlertsCluster(t *testing.T) {
	for cl, want := range map[string]string{"dev": devPrefix, "stg": stgPrefix} {
		f := &fluxTools{paths: map[string]string{"dev": devPrefix, "stg": stgPrefix}}
		rec := &recClient{p: sqsgitops.Payload{OK: true, Op: "history", Commits: &[]sqsgitops.Commit{}}}
		tl := collect(t, f.changesDeps(rec), cl)
		if len(rec.reqs) != 1 || rec.reqs[0].Op != sqsgitops.OpHistory || rec.reqs[0].PathPrefix != want {
			t.Errorf("%s: requests %+v, want one history under %s", cl, rec.reqs, want)
		}
		if len(tl.Unread) != 0 {
			t.Errorf("%s: unread %v", cl, tl.Unread)
		}
	}
}

func TestOffLocalUnresolvedOverlayGivesNoGitSource(t *testing.T) {
	f := &fluxTools{paths: map[string]string{"dev": devPrefix}} // stg's Kustomization cannot be read
	rec := &recClient{p: sqsgitops.Payload{OK: true, Op: "history", Commits: &[]sqsgitops.Commit{}}}
	tl := collect(t, f.changesDeps(rec), "stg")
	if len(rec.reqs) != 0 {
		t.Errorf("requests %+v, want none", rec.reqs)
	}
	if got := strings.Join(tl.Unread, "|"); got != "git history orders-api: cannot tell which overlay in the repository is stg's for orders-api" {
		t.Errorf("unread %q", got)
	}
}

func TestStgModelBuildSendsNoLocateWithoutAPathPrefix(t *testing.T) {
	f := &fluxTools{paths: map[string]string{"dev": devPrefix}}
	rec := &recClient{p: sqsgitops.Payload{OK: true, Op: "locate", Revision: "abc"}}
	m := onboarding.BuildClusterModel(context.Background(), f.sources(rec), "stg", "")
	if m == nil || len(rec.reqs) != 0 {
		t.Fatalf("model %v, requests %+v: stg must send no locate", m != nil, rec.reqs)
	}
	if got := strings.Join(m.Unknowns, "|"); !strings.Contains(got, "could not locate HelmRelease files under the default prefix: cannot tell which overlay in the repository is stg's") {
		t.Errorf("unknowns %q", got)
	}
	f.paths["stg"] = stgPrefix
	onboarding.BuildClusterModel(context.Background(), f.sources(rec), "stg", "")
	if len(rec.reqs) != 1 || rec.reqs[0].Op != sqsgitops.OpLocate || rec.reqs[0].PathPrefix != stgPrefix {
		t.Errorf("a resolved stg overlay: requests %+v", rec.reqs)
	}
}

const refusalText = "GitOps changes for %s need its overlay path, and flux-app/orders-api's Flux Kustomization could not be read; a restart or a pod delete is still possible."

// Review Focus 2: a Flux-managed target on a non-local cluster whose overlay does not resolve gets a
// refusal with the reason. It never gets a PR, a history read or a locate at the worker's default
// prefix, because HelmRelease names repeat across base, dev and stg.
func TestOffLocalUnresolvedOverlayNeverUsesDefaultPrefix(t *testing.T) {
	hr := sqsgitops.HelmRef{Name: "orders-api", Namespace: "flux-app"}
	named := "stg"
	for _, c := range []struct {
		name    string
		bind    *string // the ctx's cluster; nil = bound to nothing (an unbound strict run)
		label   string  // the alert's cluster label
		wantFor string
	}{
		{"non-local cluster", &named, "stg", "stg"},
		{"unbound strict run", nil, "", "this cluster"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fluxTools{} // no cluster can resolve a Kustomization
			rec := &recClient{p: sqsgitops.Payload{OK: true, Op: "history", Commits: &[]sqsgitops.Commit{}}}
			ctx := cluster.WithCluster(context.Background(), c.bind)

			prefix, ok := ResolveOverlayPath(ctx, f, hr)
			if ok || prefix != "" {
				t.Fatalf("the Kustomization is unreadable, got %q %v", prefix, ok)
			}
			if got, want := OverlayRefusal(ctx, regDevStg, hr, ok), fmt.Sprintf(refusalText, c.wantFor); got != want {
				t.Errorf("refusal\n got %q\nwant %q", got, want)
			}
			// even a resolver that claims success with nothing must not reach the default prefix
			liar := func(ctx context.Context, h sqsgitops.HelmRef) (string, bool) {
				_, _ = ResolveOverlayPath(ctx, f, h)
				return "", true
			}
			for name, ov := range map[string]changes.OverlayResolver{"real": OverlayResolverFor(f), "resolver claims ok with an empty prefix": liar} {
				d := f.changesDeps(rec)
				d.Overlay = ov
				collect(t, d, c.label)
				s := f.sources(rec)
				s.Overlay = ov
				onboarding.BuildClusterModel(context.Background(), s, c.label, "")
				d2 := PreflightDeps{Tools: f, Client: rec, Reg: regDevStg}
				checks := PreflightChecks(ctx, d2, PreflightCard{HelmRelease: hr})
				for _, ch := range checks {
					if ch.Name == historyName && ch.Status != "unknown" {
						t.Errorf("%s: preflight history check %+v, want unknown", name, ch)
					}
				}
				if len(rec.reqs) != 0 {
					b, _ := json.Marshal(rec.reqs)
					t.Fatalf("%s: a GitOps request reached the client without a resolved overlay: %s", name, b)
				}
			}
		})
	}
	t.Run("the local cluster keeps the worker's default", func(t *testing.T) {
		local := "dev"
		if got := OverlayRefusal(cluster.WithCluster(context.Background(), &local), regDevStg, hr, false); got != "" {
			t.Errorf("local refused: %q", got)
		}
		if got := OverlayRefusal(cluster.WithCluster(context.Background(), nil), cluster.Registry{}, hr, false); got != "" {
			t.Errorf("single-cluster mode refused: %q", got)
		}
		if got := OverlayRefusal(cluster.WithCluster(context.Background(), &named), regDevStg, hr, true); got != "" {
			t.Errorf("a resolved overlay refused: %q", got)
		}
	})
}
