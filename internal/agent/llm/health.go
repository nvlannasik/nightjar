package llm

import (
	"sync"
	"time"
)

// terminalCooloffFactor: a 120 s cool-off becomes 30 minutes for credit and key failures.
const terminalCooloffFactor = 15

// Health is the per-backend failover memory, per PROCESS on purpose: a backend unreachable from
// one pod is usually unreachable because of that pod, and benching it fleet-wide on one pod's
// evidence is a bigger failure than the one it prevents. Shared by every concurrent investigation,
// so mutex-guarded; the clock is injected.
type Health struct {
	mu        sync.Mutex
	threshold int
	cooloff   time.Duration
	now       func() time.Time
	fails     map[string]int
	skipUntil map[string]time.Time
}

// NewHealth: threshold <= 0 disables the memory.
func NewHealth(threshold int, cooloff time.Duration, now func() time.Time) *Health {
	return &Health{threshold: threshold, cooloff: cooloff, now: now, fails: map[string]int{}, skipUntil: map[string]time.Time{}}
}

// Threshold is the consecutive-failure count that benches a backend.
func (h *Health) Threshold() int { return h.threshold }

// Succeeded clears the record entirely: half-open recovery needs no separate state.
func (h *Health) Succeeded(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.fails, name)
	delete(h.skipUntil, name)
}

// Failed returns the cool-off it just started, or 0 while the backend is under the threshold. A
// terminal failure (credit, key) skips the threshold and cools off 15 times longer.
func (h *Health) Failed(name string, terminal bool) time.Duration {
	if h.threshold <= 0 {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fails[name]++
	if h.fails[name] < h.threshold && !terminal {
		return 0
	}
	cooloff := h.cooloff
	if terminal {
		cooloff *= terminalCooloffFactor
	}
	h.skipUntil[name] = h.now().Add(cooloff)
	delete(h.fails, name) // the next failure after the cool-off starts a fresh window
	return cooloff
}

// Cooling reports whether name is benched right now.
func (h *Health) Cooling(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.coolingLocked(name)
}

func (h *Health) coolingLocked(name string) bool {
	until, ok := h.skipUntil[name]
	if !ok {
		return false
	}
	if until.After(h.now()) {
		return true
	}
	delete(h.skipUntil, name)
	return false
}

// Usable is which of names to actually try. Never empty: when every candidate is cooling, the
// cool-off is ignored and all are tried, so "all backends failed" means they were asked.
func (h *Health) Usable(names []string) map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	open := map[string]bool{}
	for _, n := range names {
		if !h.coolingLocked(n) {
			open[n] = true
		}
	}
	if len(open) == 0 {
		for _, n := range names {
			open[n] = true
		}
	}
	return open
}
