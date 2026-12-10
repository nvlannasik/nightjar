// Package changes is the change timeline: what changed in the alert's namespace in the 24 h before
// it fired, read from the cluster (mcp-server k8s_change_timeline) and the GitOps repo (history)
// BEFORE the investigation starts (TS agent/changes). The rule every function keeps: a source that
// could not be read is UNREAD, never "no changes".
package changes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

const (
	window          = 24 * time.Hour
	maxHelmReleases = 3
	timelineMaxAge  = 24 * time.Hour
	timelineMaxLen  = 500
)

// Diff is one field edit of a change.
type Diff struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// Change is one cluster-side change (a rollout, a config update).
type Change struct {
	At       string `json:"at"`
	Source   string `json:"source"`
	Kind     string `json:"kind"`
	Workload string `json:"workload"`
	Revision string `json:"revision,omitempty"`
	Diff     []Diff `json:"diff,omitempty"`
}

// Commit is a GitOps commit that touched a HelmRelease's files.
type Commit struct {
	sqsgitops.Commit
	HelmRelease string `json:"helmRelease"`
}

// MarshalJSON keeps TS's key order: the commit's keys, then helmRelease.
func (c Commit) MarshalJSON() ([]byte, error) {
	type plain struct {
		SHA         string   `json:"sha"`
		At          string   `json:"at"`
		Author      string   `json:"author"`
		Message     string   `json:"message"`
		URL         string   `json:"url"`
		Paths       []string `json:"paths"`
		HelmRelease string   `json:"helmRelease"`
	}
	return json.Marshal(plain{c.SHA, c.At, c.Author, c.Message, c.URL, c.Paths, c.HelmRelease})
}

// UnmarshalJSON reads the flat shape MarshalJSON writes.
func (c *Commit) UnmarshalJSON(b []byte) error {
	var v struct {
		sqsgitops.Commit
		HelmRelease string `json:"helmRelease"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*c = Commit{v.Commit, v.HelmRelease}
	return nil
}

// Window is the span the timeline covers.
type Window struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ChangeTimeline is what the investigation and the Slack card read; it is stored as the incident's
// `changes` jsonb, so its JSON is the TS shape.
type ChangeTimeline struct {
	Namespace string   `json:"namespace"`
	Window    Window   `json:"window"`
	Changes   []Change `json:"changes"`
	Commits   []Commit `json:"commits"`
	Unread    []string `json:"unread"`
	Subjects  []string `json:"subjects"`
}

// GitHistory is the GitOps `history` op (3e plugs it in; nil = no GitOps bridge configured, so the
// git source does not exist here and is not "unread" either). A refusal is a Payload with OK=false.
type GitHistory interface {
	History(ctx context.Context, helmRelease sqsgitops.HelmRef, pathPrefix, since string) (sqsgitops.Payload, error)
}

// OverlayResolver is the overlay pathPrefix of a HelmRelease on the ctx's cluster (the remediator's
// resolveOverlayPath, 3e's); ok=false is "could not tell".
type OverlayResolver func(ctx context.Context, hr sqsgitops.HelmRef) (prefix string, ok bool)

// Timeouts bound each source.
type Timeouts struct{ MCP, Git time.Duration }

// Deps is everything CollectChanges reads.
type Deps struct {
	Tools mcpclient.Tools
	// History nil = no GitOps bridge configured: the git source does not exist here, so it is
	// silent (no git line, not Unread), as in TS. Overlay nil means "unresolved": off the local
	// cluster that is refused (UNKNOWN), never the whole-repo fallback.
	History  GitHistory
	Overlay  OverlayResolver
	Reg      cluster.Registry
	Now      func() time.Time
	Timeouts Timeouts
	Cache    *TimelineCache // optional: the per-thread copy TimelineFor serves
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d Deps) timeouts() Timeouts {
	if d.Timeouts == (Timeouts{}) {
		return Timeouts{MCP: 5 * time.Second, Git: 8 * time.Second}
	}
	return d.Timeouts
}

var errTimeout = errors.New("timeout")

// within runs fn and gives up after d, even if fn ignores its ctx (TS Promise.race).
func within[T any](ctx context.Context, d time.Duration, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	go func() { v, err := fn(ctx); ch <- res{v, err} }()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		var zero T
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return zero, errTimeout
		}
		return zero, ctx.Err()
	}
}

func msg(err error) string { return jsstr.Cut16(err.Error(), 160) }

func isoMs(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func parseAt(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	return t, err == nil
}

func nameOf(workload string) string { return workload[strings.LastIndex(workload, "/")+1:] }

func isSubject(name string, subjects []string) bool {
	for _, s := range subjects {
		if s == name || strings.HasPrefix(s, name+"-") {
			return true
		}
	}
	return false
}

type clusterRead struct {
	Changes      []Change            `json:"changes"`
	HelmReleases []sqsgitops.HelmRef `json:"helmReleases"`
	Unread       []string            `json:"unread"`
}

// CollectChanges builds the timeline for an alert group; nil when the group names no namespace.
// labels pick the cluster (this runs before the investigation binds one). The error is reserved:
// every source failure is an Unread line, never an error.
func CollectChanges(ctx context.Context, d Deps, labels map[string]string, alertAt time.Time, subjects []string, threadID string) (*ChangeTimeline, error) {
	ns := labels["namespace"]
	if ns == "" {
		return nil, nil
	}
	name, applies := cluster.AlertCluster(labels, d.Reg)
	if applies {
		var p *string
		if name != "" {
			p = &name
		}
		ctx = cluster.WithCluster(ctx, p)
	}
	now := d.now()
	from := alertAt.Add(-window)
	t := &ChangeTimeline{Namespace: ns, Window: Window{isoMs(from), isoMs(now)}, Changes: []Change{}, Commits: []Commit{}, Unread: []string{}, Subjects: append([]string{}, subjects...)}
	hrs := d.readCluster(ctx, t, from, now)
	if d.History != nil {
		d.readGit(ctx, t, hrs, from, name, applies)
	}
	sortTimeline(t)
	slog.Info("changes", "namespace", ns, "changes", len(t.Changes), "commits", len(t.Commits), "unread", strings.Join(t.Unread, "; "))
	if threadID != "" && d.Cache != nil {
		d.Cache.put(threadID, t, d.now())
	}
	return t, nil
}

func (d Deps) readCluster(ctx context.Context, t *ChangeTimeline, from, now time.Time) []sqsgitops.HelmRef {
	hours := min(168, max(1, int((now.Sub(from)+time.Hour-1)/time.Hour)))
	raw, err := within(ctx, d.timeouts().MCP, func(c context.Context) (string, error) {
		return d.Tools.CallTool(c, "k8s_change_timeline", map[string]any{"namespace": t.Namespace, "sinceHours": hours})
	})
	if err != nil {
		t.Unread = append(t.Unread, "cluster: "+msg(err))
		return nil
	}
	var p clusterRead
	if json.Unmarshal([]byte(raw), &p) != nil {
		// not JSON: the MCP client's "Error: ..." text — keep its words
		t.Unread = append(t.Unread, "cluster: "+jsstr.Cut16(raw, 160))
		return nil
	}
	for _, c := range p.Changes {
		if at, ok := parseAt(c.At); ok && !at.Before(from) {
			t.Changes = append(t.Changes, c)
		}
	}
	t.Unread = append(t.Unread, p.Unread...)
	return p.HelmReleases
}

func (d Deps) readGit(ctx context.Context, t *ChangeTimeline, hrs []sqsgitops.HelmRef, from time.Time, clusterName string, applies bool) {
	// Subjects first (stable): MCP lists HelmReleases alphabetically, and the cut below must not drop
	// the alerting workload's own release in favour of earlier-alphabetical ones.
	sorted := append([]sqsgitops.HelmRef{}, hrs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return isSubject(sorted[i].Name, t.Subjects) && !isSubject(sorted[j].Name, t.Subjects)
	})
	sorted = sorted[:min(len(sorted), maxHelmReleases)]
	type out struct {
		commits []Commit
		unread  string
	}
	res := make([]out, len(sorted))
	var wg sync.WaitGroup
	for i, hr := range sorted {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i] = d.history(ctx, hr, t.Window.From, from, clusterName, applies)
		}()
	}
	wg.Wait()
	for _, r := range res {
		t.Commits = append(t.Commits, r.commits...)
		if r.unread != "" {
			t.Unread = append(t.Unread, r.unread)
		}
	}
}

func (d Deps) history(ctx context.Context, hr sqsgitops.HelmRef, since string, from time.Time, clusterName string, applies bool) (r struct {
	commits []Commit
	unread  string
}) {
	fail := func(why string) { r.unread = fmt.Sprintf("git history %s: %s", hr.Name, why) }
	p, err := within(ctx, d.timeouts().Git, func(c context.Context) (sqsgitops.Payload, error) {
		prefix := ""
		if d.Overlay != nil {
			prefix, _ = d.Overlay(c, hr)
		}
		// Never a request with no pathPrefix for a non-local cluster: HelmRelease names repeat across
		// clusters' overlays, so an unresolved one there is UNKNOWN, not the local repo (TS overlayRefusal).
		if prefix == "" && d.Reg.Strict && applies && clusterName != d.Reg.Local {
			n := clusterName
			if n == "" {
				n = "null"
			}
			return sqsgitops.Payload{Reason: fmt.Sprintf("cannot tell which overlay in the repository is %s's for %s", n, hr.Name)}, nil
		}
		return d.History.History(c, hr, prefix, since)
	})
	switch {
	case err != nil:
		fail(msg(err))
	case !p.OK:
		fail(p.Reason)
	case p.Commits == nil:
		// ok:true without commits is malformed (or the wrong op): TS throws on p.commits.filter
		fail("Cannot read properties of undefined (reading 'filter')")
	default:
		for _, c := range *p.Commits {
			if at, ok := parseAt(c.At); ok && !at.Before(from) {
				r.commits = append(r.commits, Commit{c, hr.Name})
			}
		}
	}
	return r
}

func sortTimeline(t *ChangeTimeline) {
	sort.SliceStable(t.Changes, func(i, j int) bool {
		a, b := t.Changes[i], t.Changes[j]
		return less(isSubject(nameOf(a.Workload), t.Subjects), a.At, isSubject(nameOf(b.Workload), t.Subjects), b.At)
	})
	sort.SliceStable(t.Commits, func(i, j int) bool {
		a, b := t.Commits[i], t.Commits[j]
		return less(isSubject(a.HelmRelease, t.Subjects), a.At, isSubject(b.HelmRelease, t.Subjects), b.At)
	})
}

// less: subjects first, then newest first (byte order of ISO strings stands in for localeCompare).
func less(sa bool, ata string, sb bool, atb string) bool {
	if sa != sb {
		return sa
	}
	return ata > atb
}
