package llm

import (
	"slices"
	"sort"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(ms int)     { c.mu.Lock(); c.t = time.UnixMilli(int64(ms)); c.mu.Unlock() }

func newHealth(threshold, cooloffMs int) (*Health, *clock) {
	c := &clock{t: time.UnixMilli(0)}
	return NewHealth(threshold, time.Duration(cooloffMs)*time.Millisecond, c.now), c
}

func TestHealthBenchesAfterThresholdAndSuccessClears(t *testing.T) {
	h, c := newHealth(2, 1000)
	if h.Failed("a", false) != 0 || h.Cooling("a") {
		t.Fatal("one strike is a transient")
	}
	if h.Failed("a", false) != time.Second {
		t.Fatal("second consecutive failure benches")
	}
	c.set(500)
	if !h.Cooling("a") {
		t.Fatal("cooling at 500")
	}
	c.set(1500)
	if h.Cooling("a") {
		t.Fatal("comes back on its own")
	}
	h.Failed("b", false)
	h.Succeeded("b")
	if h.Failed("b", false) != 0 {
		t.Fatal("the counter reset")
	}
}

func TestHealthUsableNeverEmpty(t *testing.T) {
	h, c := newHealth(1, 60_000)
	h.Failed("a", false)
	h.Failed("b", false)
	c.set(100)
	got := func() []string {
		var o []string
		for n := range h.Usable([]string{"a", "b"}) {
			o = append(o, n)
		}
		sort.Strings(o)
		return o
	}
	if !slices.Equal(got(), []string{"a", "b"}) {
		t.Fatalf("all cooling: %v", got())
	}
	h.Succeeded("b")
	if !slices.Equal(got(), []string{"b"}) {
		t.Fatalf("one open: %v", got())
	}
}

func TestHealthThresholdZeroDisables(t *testing.T) {
	h, _ := newHealth(0, 60_000)
	h.Failed("a", false)
	h.Failed("a", true)
	if h.Cooling("a") {
		t.Fatal("disabled memory cooled")
	}
}

func TestHealthTerminalBenchesAtOnceAndLonger(t *testing.T) {
	h, c := newHealth(2, 1000)
	if got := h.Failed("a", true); got != 15*time.Second {
		t.Fatalf("got %v", got)
	}
	c.set(14_000)
	if !h.Cooling("a") {
		t.Fatal("cooling at 14s")
	}
	c.set(16_000)
	if h.Cooling("a") {
		t.Fatal("finite: credits get topped up")
	}
}
