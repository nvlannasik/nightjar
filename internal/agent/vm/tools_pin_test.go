package vm

import (
	"context"
	"strings"
	"testing"
	"time"
)

// clockStore models vm_actions for the part of Review Focus 5 that needs no database: a row
// is claimable only while pending and younger than 15 minutes on the injected clock.
type clockStore struct {
	fakeStore
	now     *time.Time
	created time.Time
	status  string
}

func (s *clockStore) EnqueueRead(ctx context.Context, host, unit string, p ReadParams) (int64, bool, error) {
	s.created, s.status = *s.now, "pending"
	return s.fakeStore.EnqueueRead(ctx, host, unit, p)
}
func (s *clockStore) ActionResult(context.Context, int64) (string, map[string]any, bool, error) {
	return s.status, nil, true, nil
}
func (s *clockStore) ExpireAction(ctx context.Context, id int64) error {
	if s.status == "pending" {
		s.status = "expired"
	}
	return s.fakeStore.ExpireAction(ctx, id)
}

// claim is what the host's pull would get at the clock's now.
func (s *clockStore) claim() bool {
	return s.status == "pending" && s.now.Sub(s.created) < 15*time.Minute
}

// Review Focus 5: a VM action the host never claims never runs later, and the tool says so.
func TestUnclaimedVMActionNeverRunsLate(t *testing.T) {
	t.Run("journal read past its poll window is expired by the tool", func(t *testing.T) {
		now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
		id := int64(55)
		s := &clockStore{fakeStore: fakeStore{reg: &struct{ Units []string }{}, cands: []SnapshotCandidate{{Name: "m1"}}, readID: &id}, now: &now}
		tools := WithTools(&fakeInner{}, s, ToolOptions{Sleep: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }})
		out, err := tools.CallTool(context.Background(), JournalTool, map[string]any{"node": "m1", "unit": "kubelet"})
		if err != nil || !strings.Contains(out, "did not pick the read up within 40 s") {
			t.Fatalf("out = %q, %v", out, err)
		}
		if len(s.expired) != 1 || s.status != "expired" {
			t.Errorf("the tool must expire the read: expired=%v status=%s", s.expired, s.status)
		}
		if now.Sub(s.created) != 40*time.Second {
			t.Errorf("the poll window ran %v on the injected clock", now.Sub(s.created))
		}
		if s.claim() {
			t.Error("a host pulling now would still get the read")
		}
		now = now.Add(time.Second) // even a host that wakes a moment later
		if s.claim() {
			t.Error("the read ran late")
		}
	})

	t.Run("against the real store", func(t *testing.T) {
		pool, ctx := newDB(t), context.Background()
		store := NewStore(pool)
		if err := store.Heartbeat(ctx, "vm-a", []string{"nginx.service"}, "5", nil, HostPlace{}); err != nil {
			t.Fatal(err)
		}
		tools := WithTools(&fakeInner{}, store, ToolOptions{Sleep: func(context.Context, time.Duration) error { return nil }})
		out, err := tools.CallTool(ctx, JournalTool, map[string]any{"node": "vm-a", "unit": "nginx"})
		if err != nil || !strings.Contains(out, "did not pick the read up") {
			t.Fatalf("out = %q, %v", out, err)
		}
		if got, err := store.Claim(ctx, "vm-a"); err != nil || got != nil {
			t.Fatalf("the unclaimed journal read was handed to the host later: %+v %v", got, err)
		}
		// A restart is queued by the tool and left for 15 minutes: the host never gets it.
		out, err = tools.CallTool(ctx, RestartTool, map[string]any{"host": "vm-a", "unit": "nginx.service"})
		if err != nil || !strings.HasPrefix(out, "queued for vm-a") {
			t.Fatalf("out = %q, %v", out, err)
		}
		exec(t, pool, `UPDATE vm_actions SET created_at = now() - interval '15 minutes' WHERE action = 'restart'`)
		if got, err := store.Claim(ctx, "vm-a"); err != nil || got != nil {
			t.Fatalf("a restart older than 15 min was claimed: %+v %v", got, err)
		}
	})
}
