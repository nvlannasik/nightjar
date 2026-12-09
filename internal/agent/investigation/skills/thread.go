package skills

import (
	"log/slog"
	"slices"
	"strings"
	"sync"
)

const (
	// MaxThreadSkills caps the playbooks one investigation may accumulate; shape skills ride outside it.
	// Earliest wins: the alert's own playbook outranks one a later log line suggested.
	MaxThreadSkills = 5
	// CarriedSkills is how many matched playbooks a thread carries into its NEXT turn. Without decay the
	// cap is a one-way ratchet and a long conversation is frozen on whatever it picked up first.
	CarriedSkills = 2
	// MaxTrackedThreads bounds the map; eviction is insertion order.
	MaxTrackedThreads = 500
)

// Threads is the per-thread skill set, shared by a run's delegates, so every method locks.
type Threads struct {
	mu    sync.Mutex
	order []string
	m     map[string][]*Skill
}

// NewThreads returns an empty tracker.
func NewThreads() *Threads { return &Threads{m: map[string][]*Skill{}} }

// Len is the number of tracked threads.
func (t *Threads) Len() int { t.mu.Lock(); defer t.mu.Unlock(); return len(t.m) }

// Has reports whether a thread is tracked.
func (t *Threads) Has(id string) bool { t.mu.Lock(); defer t.mu.Unlock(); _, ok := t.m[id]; return ok }

// Names lists a thread's skills by name, in selection order.
func (t *Threads) Names(id string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []string{}
	for _, s := range t.m[id] {
		out = append(out, s.Name)
	}
	return out
}

// Set replaces a thread's skills (rehydration after a restart). A new thread joins at the recent end.
func (t *Threads) Set(id string, ss []*Skill) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.m[id]; !ok {
		t.order = append(t.order, id)
	}
	t.m[id] = slices.Clone(ss)
}

// Delete forgets a thread (a delegate's, once its findings are back).
func (t *Threads) Delete(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, id)
	if i := slices.Index(t.order, id); i >= 0 {
		t.order = slices.Delete(t.order, i, i+1)
	}
}

// SelectForThread selects for one message and folds the result into the thread's running set,
// capping playbooks (not shape skills) at MaxThreadSkills.
func (t *Threads) SelectForThread(r *Registry, id, trigger string) []*Skill {
	t.mu.Lock()
	defer t.mu.Unlock()
	known := t.m[id]
	already := make(map[string]struct{}, len(known))
	for _, s := range known {
		already[s.Name] = struct{}{}
	}
	sel := r.SelectExcluding(trigger, already)
	if len(sel.Overflow) > 0 {
		slog.Info("skills over the cap, not loaded", "thread", id, "skills", strings.Join(sel.Overflow, ", "))
	}
	all := append(slices.Clone(known), sel.Selected...)
	var merged []*Skill
	var capped []string
	playbooks := 0
	for _, s := range all {
		if s.IsShape() {
			merged = append(merged, s)
			continue
		}
		if playbooks++; playbooks <= MaxThreadSkills {
			merged = append(merged, s)
		} else {
			capped = append(capped, s.Name)
		}
	}
	if len(capped) > 0 {
		slog.Info("skills past the per-thread cap, not loaded", "thread", id, "cap", MaxThreadSkills, "skills", strings.Join(capped, ", "))
	}
	t.touch(id) // re-insert so this thread becomes the most recent
	t.m[id] = merged
	for len(t.m) > MaxTrackedThreads {
		delete(t.m, t.order[0])
		t.order = t.order[1:]
	}
	return slices.Clone(merged)
}

func (t *Threads) touch(id string) {
	if i := slices.Index(t.order, id); i >= 0 {
		t.order = slices.Delete(t.order, i, i+1)
	}
	t.order = append(t.order, id)
}

// DecayThreadSkills shrinks a thread's playbooks at the start of a NEW turn and returns the dropped
// names. Only called between turns: inside one investigation selection stays append-only. A
// mode-keyed skill is never inherited — the caller re-selects it from the tag on the next line.
// keep <= 0 keeps every non-mode skill, as JS `slice(-0)` does.
func (t *Threads) DecayThreadSkills(id string, keep int) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	known := t.m[id]
	if len(known) == 0 {
		return nil
	}
	var kept []*Skill
	for _, s := range known {
		if !s.KeysOnMode() {
			kept = append(kept, s)
		}
	}
	if keep > 0 && len(kept) > keep {
		kept = kept[len(kept)-keep:] // insertion order is recency order: the tail is the newest
	}
	if len(kept) == len(known) {
		return nil
	}
	t.m[id] = kept
	var dropped []string
	for _, s := range known {
		if !slices.Contains(kept, s) {
			dropped = append(dropped, s.Name)
		}
	}
	return dropped
}

// ResolveSkillNames maps stored names back to skills of the LIVE registry, in stored order. A name
// that no longer resolves is dropped rather than carried as a dangling string.
func ResolveSkillNames(r *Registry, names []string) []*Skill {
	by := make(map[string]*Skill, len(r.skills))
	for _, s := range r.skills {
		by[s.Name] = s
	}
	var out []*Skill
	for _, n := range names {
		if s, ok := by[n]; ok {
			out = append(out, s)
		}
	}
	return out
}
