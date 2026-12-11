package slack

import (
	"context"
	"testing"
)

// The nil rule both intake and slackapp follow (one rule, one place): no Queue fails the start, no Sem
// is unbounded, no Work is no drain.
func TestSharedNilRule(t *testing.T) {
	func() {
		defer func() {
			if r := recover(); r != "intake: slack.Shared.Queue is required" {
				t.Errorf("Require without a Queue: %v", r)
			}
		}()
		Shared{}.Require("intake")
	}()
	Shared{Queue: NewThreadQueue(nil)}.Require("intake")

	var s Shared
	for range 3 { // unbounded: nobody waits
		release, err := s.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	turn, stop := s.TurnCtx(ctx)
	defer stop()
	s.Track(Accepted{})()
	if s.Draining() || turn.Err() != nil {
		t.Error("no Work is no drain")
	}

	s = Shared{Sem: NewSemaphore(1), Work: NewInFlightWork[Accepted]()}
	release, err := s.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release() // idempotent: a double release must not free a slot nobody holds
	if _, err := s.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Acquire(gone); err == nil {
		t.Fatal("a slot was taken by a done ctx while the only one is held")
	}
	if s.Draining() {
		t.Fatal("draining before the drain")
	}
	s.Work.Drain(0)
	if !s.Draining() {
		t.Fatal("not draining after the drain")
	}
}
