package gitops

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

const histBody = `{"requestId":"r","op":"history","helmRelease":{"name":"api","namespace":"flux-app"},"pathPrefix":"apps/dev/applications","since":"2026-10-07T00:00:00Z"}`

func apiTree() *fakeRepo {
	return newFake(RepoFile{Path: "apps/dev/applications/api/release.yaml", Content: hrDoc("api")}, RepoFile{Path: "apps/base/applications/api/release.yaml", Content: hrDoc("api")})
}

func hrDoc(name string) string {
	return "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: " + name + "\nspec:\n  values: {}\n"
}

// Incident 251 (2026-10-09): three parallel history requests each re-listed the tree and every
// release file, past the agent's 8 s wait.
func TestHistoryShareOneFileReadPerPrefixForTenMinutes(t *testing.T) {
	f := apiTree()
	h := newHandler(f, "")
	now := time.Unix(1_000_000, 0)
	h.now = func() time.Time { return now }
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); h.Handle(ctx, mustParse(t, histBody)) }()
	}
	wg.Wait()
	if len(f.lists) != 2 || len(f.reads) != 2 {
		t.Fatalf("a burst shares one read per prefix (overlay, base): lists %v reads %v", f.lists, f.reads)
	}
	now = now.Add(9 * time.Minute)
	h.Handle(ctx, mustParse(t, histBody))
	if len(f.lists) != 2 {
		t.Fatalf("still shared 9 min later: %v", f.lists)
	}
	now = now.Add(2 * time.Minute)
	h.Handle(ctx, mustParse(t, histBody))
	if len(f.lists) != 4 {
		t.Fatalf("expired after 10 min: %v", f.lists)
	}
}

// What writes a file reads fresh: dry_run, open_pr and revert_pr never see the memo.
func TestWritingOpsNeverReadTheHistoryMemo(t *testing.T) {
	f := apiTree()
	h := newHandler(f, "")
	ctx := context.Background()
	h.Handle(ctx, mustParse(t, histBody))
	before := len(f.lists)
	h.Handle(ctx, mustParse(t, `{"requestId":"r","op":"revert_pr","helmRelease":{"name":"api","namespace":"flux-app"},"sha":"abc1234","pathPrefix":"apps/dev/applications","dryRun":true}`))
	h.Handle(ctx, mustParse(t, `{"requestId":"r","op":"dry_run","helmRelease":{"name":"api","namespace":"flux-app"},"action":"scale","changes":[{"field":"replicas","from":1,"to":2}],"pathPrefix":"apps/dev/applications"}`))
	if len(f.lists) != before+4 { // revert: overlay + base, dry_run: overlay (+ base on tryBase)
		t.Fatalf("lists %v: revert and dry_run must list afresh", f.lists)
	}
}

type flakyTree struct {
	*fakeRepo
	fail bool
}

func (f *flakyTree) List(ctx context.Context, p string) ([]string, error) {
	if f.fail {
		return nil, errors.New("GitHub 502")
	}
	return f.fakeRepo.List(ctx, p)
}

func TestAFailedHistoryReadIsNotRemembered(t *testing.T) {
	f := &flakyTree{fakeRepo: apiTree(), fail: true}
	h := newHandler(f, "")
	ctx := context.Background()
	if r := h.Handle(ctx, mustParse(t, histBody)); r.Error == "" {
		t.Fatal("the failure must surface")
	}
	f.fail = false
	if r := h.Handle(ctx, mustParse(t, histBody)); r.Error != "" || !r.Response.OK {
		t.Fatalf("recovered read: %+v", r)
	}
}

type slowTree struct{ *fakeRepo }

func (s slowTree) List(ctx context.Context, p string) ([]string, error) {
	time.Sleep(200 * time.Millisecond)
	return s.fakeRepo.List(ctx, p)
}

// The agent waits 8 s for history: overlay and base are read at the same time.
func TestHistoryReadsOverlayAndBaseConcurrently(t *testing.T) {
	h := newHandler(slowTree{apiTree()}, "")
	start := time.Now()
	r := h.Handle(context.Background(), mustParse(t, histBody))
	if d := time.Since(start); d > 350*time.Millisecond || !r.Response.OK {
		t.Fatalf("took %v: %+v", d, r)
	}
}
