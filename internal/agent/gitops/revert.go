package gitops

import (
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
)

// PickRevertCommit is the commit a revert PR undoes: the newest commit for helmRelease in the
// change timeline, never a sha from model output. before (an ISO time, "" = none) bounds it to
// commits at or before the broken rollout. ok is false when there is none; unparsable times never match.
func PickRevertCommit(t *changes.ChangeTimeline, helmRelease, before string) (c changes.Commit, ok bool) {
	if t == nil {
		return c, false
	}
	var bound time.Time
	if before != "" {
		var err error
		if bound, err = time.Parse(time.RFC3339Nano, before); err != nil {
			return c, false
		}
	}
	var best time.Time
	for _, k := range t.Commits {
		at, err := time.Parse(time.RFC3339Nano, k.At)
		if k.HelmRelease != helmRelease || err != nil || (before != "" && at.After(bound)) {
			continue
		}
		if !ok || at.After(best) {
			c, best, ok = k, at, true
		}
	}
	return c, ok
}
