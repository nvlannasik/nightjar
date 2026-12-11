package gitops

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// hangTools never answers pods; every other tool fails.
type hangTools struct{ stubTools }

func (h *hangTools) CallTool(ctx context.Context, name string, _ map[string]any) (string, error) {
	if name == "k8s_list_pods" {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return "", errors.New("down")
}

func TestASourceThatThrowsOrHangsIsUnknownNeverOk(t *testing.T) {
	rec := &recClient{p: sqsgitops.Payload{OK: true, Op: "history", Commits: &[]sqsgitops.Commit{}}}
	start := time.Now()
	checks := PreflightChecks(context.Background(),
		PreflightDeps{Tools: &hangTools{}, Client: rec, Timeout: 20 * time.Millisecond},
		PreflightCard{Workload: &Workload{"apps", "api"}, HelmRelease: sqsgitops.HelmRef{Name: "api", Namespace: "flux-system"}})
	if time.Since(start) > 2*time.Second {
		t.Errorf("the reads were not bounded: %v", time.Since(start))
	}
	var got [][2]string
	for _, c := range checks {
		got = append(got, [2]string{c.Name, c.Status})
	}
	want := [][2]string{{"Workload now", "unknown"}, {"Firing alerts", "unknown"}, {"Flux release", "unknown"}, {"Git changes (24 h)", "ok"}}
	if len(got) != 4 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Errorf("got %v want %v", got, want)
	}
	if checks[0].Detail != "not read: no answer in 0.02s" || checks[1].Detail != "not read: down" {
		t.Errorf("details %q / %q", checks[0].Detail, checks[1].Detail)
	}
}

func TestReadsRunInParallel(t *testing.T) {
	// every read hangs to its own 100 ms bound: serial reads would take 4x that
	start := time.Now()
	PreflightChecks(context.Background(),
		PreflightDeps{Tools: &allHang{}, Client: &recClient{err: errors.New("x")}, Timeout: 100 * time.Millisecond},
		PreflightCard{Workload: &Workload{"apps", "api"}, HelmRelease: sqsgitops.HelmRef{Name: "api", Namespace: "f"}})
	if d := time.Since(start); d > 350*time.Millisecond {
		t.Errorf("took %v, the reads are not parallel", d)
	}
}

type allHang struct{ stubTools }

func (*allHang) CallTool(ctx context.Context, _ string, _ map[string]any) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestImageChangeAsksTheRealRegistryWhenNoneIsInjected(t *testing.T) {
	r := newRegistry(t, 404)
	img := r.image("nvlannasik/orders-api:9.9.9")
	checks := PreflightChecks(context.Background(),
		PreflightDeps{Tools: &stubTools{}, HTTP: r.Client()},
		PreflightCard{HelmRelease: sqsgitops.HelmRef{Name: "orders-api", Namespace: "flux-app"}, Changes: []sqsgitops.Change{{Field: "image", From: "a:1", To: img}}})
	if len(checks) != 2 || checks[0].Name != "Image exists" || checks[0].Status != "warn" {
		t.Errorf("%+v", checks)
	}
}
