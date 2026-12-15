package gitops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// M10: nothing a preflight job runs can take the pod down: a panic before the history request (the clock,
// the overlay guard) or in a check built from an answer is that check's `unknown`.
func TestAPanickingPreflightJobIsUnknown(t *testing.T) {
	rec := &recClient{p: sqsgitops.Payload{OK: true, Op: "history", Commits: &[]sqsgitops.Commit{}}}
	checks := PreflightChecks(context.Background(),
		PreflightDeps{Tools: &stubTools{}, Client: rec, Timeout: time.Second, Now: func() time.Time { panic("clock") }},
		PreflightCard{HelmRelease: sqsgitops.HelmRef{Name: "api", Namespace: "flux-system"}})
	last := checks[len(checks)-1]
	if last.Name != historyName || last.Status != "unknown" || !strings.Contains(last.Detail, "panicked: clock") {
		t.Errorf("history = %+v", last)
	}
	d := PreflightDeps{Timeout: time.Second}
	c := read(d, "Workload now", func(context.Context) (string, error) { return "[]", nil },
		func(string) sqsgitops.Check { panic("parser") })(context.Background())
	if c.Name != "Workload now" || c.Status != "unknown" || !strings.Contains(c.Detail, "panicked: parser") {
		t.Errorf("check = %+v", c)
	}
}
