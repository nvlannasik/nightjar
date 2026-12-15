package gitops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	igitops "github.com/nvlannasik/nightjar/internal/gitops"
)

// hungRepo is a GitHub that accepts the history read and never answers until the caller gives up.
type hungRepo struct{ fakeRepo }

func (hungRepo) CommitsForPaths(ctx context.Context, _ []string, _ time.Time) ([]sqsgitops.Commit, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// I3: the approve path runs in-process GitOps on a detached ctx; SQS_GITOPS_TIMEOUT_SECONDS caps it the
// way it caps worker mode.
func TestInProcessIsCappedAtTheGitopsTimeout(t *testing.T) {
	c := NewInProcess(igitops.NewHandlerFor(hungRepo{}, ""), 50*time.Millisecond)
	done := make(chan error, 1)
	go func() {
		_, err := c.Do(context.WithoutCancel(context.Background()), sqsgitops.Request{RequestID: "rid", Op: sqsgitops.OpHistory, HelmRelease: &sqsgitops.HelmRef{Name: "api", Namespace: "flux-app"}, PathPrefix: apiPfx, Since: "2026-10-08T00:00:00Z"})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != "GitOps in-process timeout after 50ms for requestId=rid" {
			t.Fatalf("%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a hung in-process repo held the call past the cap")
	}
	// a caller's own cancel is not the cap: it keeps the handler's error
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Do(cctx, sqsgitops.Request{RequestID: "rid", Op: sqsgitops.OpHistory, HelmRelease: &sqsgitops.HelmRef{Name: "api", Namespace: "flux-app"}, PathPrefix: apiPfx, Since: "2026-10-08T00:00:00Z"})
	if err == nil || !strings.HasPrefix(err.Error(), "GitOps worker error: ") {
		t.Fatalf("cancelled: %v", err)
	}
}
