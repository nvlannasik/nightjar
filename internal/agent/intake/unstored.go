package intake

import (
	"encoding/json"
	"sort"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
)

// Unstored is the alert investigations of this replica whose incident row does not exist yet, keyed
// by Slack thread (TS SlackApp.unstored). An entry's Resolved is the resolve that arrived meanwhile.
type Unstored struct {
	mu sync.Mutex
	m  map[string]alerts.InFlightEntry
}

func NewUnstored() *Unstored { return &Unstored{m: map[string]alerts.InFlightEntry{}} }

func (u *Unstored) Set(threadTs string, e alerts.InFlightEntry) {
	u.mu.Lock()
	u.m[threadTs] = e
	u.mu.Unlock()
}

func (u *Unstored) Delete(threadTs string) {
	u.mu.Lock()
	delete(u.m, threadTs)
	u.mu.Unlock()
}

// Snapshot is a copy, for correlation candidates.
func (u *Unstored) Snapshot() map[string]alerts.InFlightEntry {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make(map[string]alerts.InFlightEntry, len(u.m))
	for k, v := range u.m {
		out[k] = v
	}
	return out
}

// threads is the thread timestamps in order, so a lookup is deterministic.
func (u *Unstored) threads() []string {
	ts := make([]string, 0, len(u.m))
	for k := range u.m {
		ts = append(ts, k)
	}
	sort.Strings(ts)
	return ts
}

// Find is the investigation of an alert key.
func (u *Unstored) Find(key string) (threadTs string, e alerts.InFlightEntry, ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, ts := range u.threads() {
		if u.m[ts].Key == key {
			return ts, u.m[ts], true
		}
	}
	return "", alerts.InFlightEntry{}, false
}

// Hold keeps resolved for the investigation of key; false when this replica runs none.
func (u *Unstored) Hold(key string, resolved json.RawMessage) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, ts := range u.threads() {
		if e := u.m[ts]; e.Key == key {
			e.Resolved = resolved
			u.m[ts] = e
			return true
		}
	}
	return false
}

// Drop forgets a held resolve (the group fired again) and says whether there was one.
func (u *Unstored) Drop(threadTs string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	e, ok := u.m[threadTs]
	had := ok && e.Resolved != nil
	if had {
		e.Resolved = nil
		u.m[threadTs] = e
	}
	return had
}

// Held is the resolve kept for the thread's investigation, nil if none.
func (u *Unstored) Held(threadTs string) json.RawMessage {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.m[threadTs].Resolved
}
