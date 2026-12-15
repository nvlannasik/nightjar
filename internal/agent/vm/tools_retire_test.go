package vm

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

// failingStore loses the database mid-poll and records the deadline the expiry was given.
type failingStore struct {
	fakeStore
	expireLeft time.Duration
}

func (s *failingStore) ActionResult(context.Context, int64) (string, map[string]any, bool, error) {
	return "", nil, false, errors.New("conn reset")
}

func (s *failingStore) ExpireAction(ctx context.Context, id int64) error {
	if dl, ok := ctx.Deadline(); ok {
		s.expireLeft = time.Until(dl)
	}
	return s.fakeStore.ExpireAction(ctx, id)
}

// M7: a read whose poll fails is retired before the error returns (nobody polls it again, so it must not
// run later), and the detached expiry is bounded.
func TestAFailedPollRetiresTheRead(t *testing.T) {
	id := int64(9)
	s := &failingStore{fakeStore: fakeStore{reg: &struct{ Units []string }{}, cands: []SnapshotCandidate{{Name: "m1"}}, readID: &id}}
	tools := WithTools(&fakeInner{}, s, ToolOptions{Sleep: func(context.Context, time.Duration) error { return nil }})
	if _, err := tools.CallTool(context.Background(), JournalTool, map[string]any{"node": "m1", "unit": "kubelet"}); err == nil {
		t.Fatal("a lost database is an error")
	}
	if len(s.expired) != 1 || s.expired[0] != id {
		t.Errorf("expired %v: the read must be retired", s.expired)
	}
	if s.expireLeft <= 0 || s.expireLeft > 5*time.Second {
		t.Errorf("the expiry had %v, want a 5 s bound", s.expireLeft)
	}
}

// M8: Number(x) for a string argument, as JS reads it (lines, minutes, hours).
func TestJSNumberReadsStringsAsJS(t *testing.T) {
	for in, want := range map[string]float64{"": 0, " 12 ": 12, "0x10": 16, "Infinity": math.Inf(1), "-Infinity": math.Inf(-1), "1e2": 100, ".5": 0.5} {
		if got := jsNumber(in); got != want {
			t.Errorf("Number(%q) = %v, want %v", in, got, want)
		}
	}
	for _, in := range []string{"inf", "-inf", "nan", "NaN", "1_000", "0x1p4", "12px"} {
		if got := jsNumber(in); !math.IsNaN(got) {
			t.Errorf("Number(%q) = %v, want NaN", in, got)
		}
	}
}
