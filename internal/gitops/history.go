package gitops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

const (
	maxCommits = 10
	// historyTTL: one alert asks for up to 3 HelmReleases at once and each cold read of the
	// overlay and base files is 3-14 s of GitHub calls, past the agent's 8 s wait (incident 251).
	// 10 min, not 60 s, so alerts minutes apart also hit a warm read.
	historyTTL = 10 * time.Minute
)

// histEntry is one shared read of a prefix's candidate files; done closes when it finished.
type histEntry struct {
	at    time.Time
	done  chan struct{}
	files []RepoFile
	err   error
}

// historyFiles reads prefix's candidate files for `history` only, shared across a burst and
// kept for historyTTL. History uses them just to find WHICH files define the HelmRelease, and
// commits are never cached. A failed read is dropped, not remembered. Never used by the ops
// that write a file from what they read.
func (h *Handler) historyFiles(ctx context.Context, prefix string) ([]RepoFile, error) {
	h.mu.Lock()
	e, ok := h.memo[prefix]
	if !ok || h.now().Sub(e.at) >= historyTTL {
		e = &histEntry{at: h.now(), done: make(chan struct{})}
		h.memo[prefix] = e
		// not the caller's ctx: a caller that gives up must not fail the burst sharing the read
		go func() {
			e.files, e.err = Candidates(context.WithoutCancel(ctx), h.repo, prefix)
			if e.err != nil {
				h.mu.Lock()
				if h.memo[prefix] == e {
					delete(h.memo, prefix)
				}
				h.mu.Unlock()
			}
			close(e.done)
		}()
	}
	h.mu.Unlock()
	select {
	case <-e.done:
		return e.files, e.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ambiguity is checked per set (overlay, base): an overlay/base pair is the expected shape,
// two unrelated workloads sharing a name must never fold into one history.
func ambiguity(name string, matches []RepoFile) string {
	if len(matches) <= 1 {
		return ""
	}
	return fmt.Sprintf("ambiguous: %d files define a HelmRelease named `%s` (%s)", len(matches), name, joinPaths(matches))
}

var sinceLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02"}

// parseSince accepts the ISO forms the agent sends.
func parseSince(s string) (time.Time, error) {
	for _, l := range sinceLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("history: unparseable since %q", s)
}

// history lists the commits that touched the HelmRelease's files (overlay + base), deduped by
// sha, newest first, capped at maxCommits. Read-only.
func (h *Handler) history(ctx context.Context, req sqsgitops.Request) (sqsgitops.Payload, error) {
	since, err := parseSince(req.Since)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	hr := *req.HelmRelease
	overlay, base, err := h.historyPair(ctx, req.PathPrefix)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	over, bas := ofName(overlay, hr.Name), ofName(base, hr.Name)
	for _, set := range [][]RepoFile{over, bas} {
		if r := ambiguity(hr.Name, set); r != "" {
			return refusal(r), nil
		}
	}
	paths := uniquePaths(over, bas)
	if len(paths) == 0 {
		return refusal(fmt.Sprintf("no HelmRelease file for `%s/%s` found in the repo", hr.Namespace, hr.Name)), nil
	}
	commits, err := h.repo.CommitsForPaths(ctx, paths, since)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	if commits == nil {
		commits = []sqsgitops.Commit{}
	}
	commits = commits[:min(len(commits), maxCommits)]
	slog.Info("gitops history", "requestId", req.RequestID, "release", hr.Namespace+"/"+hr.Name, "commits", len(commits), "files", len(paths))
	return sqsgitops.Payload{OK: true, Op: sqsgitops.OpHistory, Commits: &commits}, nil
}

// uniquePaths lists the files' paths, overlay first, each once.
func uniquePaths(sets ...[]RepoFile) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, set := range sets {
		for _, f := range set {
			if !seen[f.Path] {
				seen[f.Path] = true
				out = append(out, f.Path)
			}
		}
	}
	return out
}

// historyPair reads overlay and base at the same time: a cold read of each is 3-4 s of GitHub
// calls and the agent waits 8 s for the whole history.
func (h *Handler) historyPair(ctx context.Context, prefix string) (overlay, base []RepoFile, err error) {
	basePrefix, hasBase := DeriveBasePrefix(prefix)
	var baseErr error
	var wg sync.WaitGroup
	if hasBase && prefix != "" {
		wg.Go(func() { base, baseErr = h.historyFiles(ctx, basePrefix) })
	}
	overlay, err = h.historyFiles(ctx, prefix)
	wg.Wait()
	return overlay, base, errors.Join(err, baseErr)
}
