package watch

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Host silence (TS app/host-watch.ts, 2026-11-24): every minute, hosts whose devops-vm-agent stopped
// heartbeating are claimed (migrations/023: one replica gets each) and announced together in the alert
// channel; a host that reports again is posted in that announcement's thread. It runs in the agent, not in
// Prometheus, on purpose: when two of three control planes were down every kube_* alert was blind, and
// the heartbeats were the one signal still arriving.
const (
	tickEvery = time.Minute
	// tickTimeout bounds a tick that shutdown let finish (claim, post, give-back are single reads and one post).
	tickTimeout = time.Minute
)

// Store is the slice of vm.Store the loop uses.
type Store interface {
	Hosts(ctx context.Context) ([]vm.VMHostRow, error)
	ClaimSilent(ctx context.Context, minutes int) ([]vm.SilentHost, error)
	UnclaimSilent(ctx context.Context, names []string) error
	SilenceAnnounced(ctx context.Context, names []string, channel, ts string) error
	ClaimRecovered(ctx context.Context) ([]vm.RecoveredHost, error)
}

// Poster is the one Slack call the loop makes (slackx.Poster satisfies it).
type Poster interface {
	Post(ctx context.Context, m slackx.Message) (ts string, err error)
}

// Config is what the loop needs of the agent's config.
type Config struct {
	Enabled       bool
	SilentMinutes int
	AlertChannel  string
	HasDB         bool // incidents enabled: DB_HOST is set
	Tokens        int  // how many VM_AGENT_TOKENS
	Now           func() time.Time
}

// Watch is the loop. Build it with New; Run blocks until ctx ends.
type Watch struct {
	store    Store
	poster   Poster
	cfg      Config
	started  time.Time
	interval time.Duration
}

// New fixes the start time (TS: the constructor), which the start grace counts from.
func New(store Store, poster Poster, cfg Config) *Watch {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Watch{store: store, poster: poster, cfg: cfg, started: cfg.Now(), interval: tickEvery}
}

// offReason is why the loop does not run, in TS's words; "" when it runs.
func (w *Watch) offReason() string {
	switch {
	case !w.cfg.Enabled:
		return "[host-watch] off (HOST_WATCH_ENABLED=false)"
	case !w.cfg.HasDB:
		return "[host-watch] off — needs Postgres (set DB_HOST)"
	case w.cfg.Tokens == 0:
		return "[host-watch] off — no VM_AGENT_TOKENS, no host reports to watch"
	case w.cfg.AlertChannel == "":
		return "[host-watch] off — no SLACK_ALERT_CHANNEL"
	}
	return ""
}

// Run ticks every minute (the next one a minute after the last finished, as TS's setTimeout) until ctx
// ends. A panic in a tick costs that tick only.
func (w *Watch) Run(ctx context.Context) {
	if why := w.offReason(); why != "" {
		slog.InfoContext(ctx, why)
		return
	}
	slog.InfoContext(ctx, "[host-watch] a host silent for "+strconv.Itoa(w.cfg.SilentMinutes)+" min is announced in "+w.cfg.AlertChannel)
	timer := time.NewTimer(w.interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		// A tick that began finishes (TS stop() only cleared the timer): cancelling mid-claim would strand
		// the claim, its give-back included. Bounded, so Shutdown's wait is too.
		tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tickTimeout)
		if err := slack.Guard(tctx, "host-watch tick", func() error { w.Tick(tctx, w.cfg.Now()); return nil }); err != nil {
			slog.ErrorContext(tctx, "[host-watch] tick failed: "+err.Error())
		}
		cancel()
		timer.Reset(w.interval)
	}
}

// Posted is what one tick announced, by node (or name).
type Posted struct{ Silent, Recovered []string }

// Tick is one pass at now (public for the tests). Errors are logged here, as TS does.
func (w *Watch) Tick(ctx context.Context, now time.Time) Posted {
	var out Posted
	minutes := w.cfg.SilentMinutes
	// Recoveries first: a host that is back must not be counted silent in the same pass's quorum line.
	back, err := w.store.ClaimRecovered(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "[host-watch] tick failed: "+err.Error())
		return out
	}
	if len(back) > 0 {
		out.Recovered = w.recoveries(ctx, back, now)
	}
	// After any agent downtime every host looks silent until its next heartbeat (<= 60 s): say nothing
	// about silence until this process has been up longer than the threshold plus a minute.
	if now.Sub(w.started) < time.Duration(minutes+1)*time.Minute {
		return out
	}
	silent, err := w.store.ClaimSilent(ctx, minutes)
	if err != nil {
		slog.ErrorContext(ctx, "[host-watch] tick failed: "+err.Error())
		return out
	}
	if len(silent) > 0 {
		out.Silent = w.announce(ctx, silent, now)
	}
	return out
}

func labelOf(name string, node *string) string {
	if node != nil {
		return *node
	}
	return name
}

func (w *Watch) watched(ctx context.Context) ([]WatchedHost, error) {
	rows, err := w.store.Hosts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]WatchedHost, len(rows))
	for i, h := range rows {
		out[i] = WatchedHost{Name: h.Name, Node: h.Node, Cluster: h.Cluster, LastSeenSeconds: float64(h.LastSeenSeconds), Snapshot: h.Snapshot}
	}
	return out, nil
}

func (w *Watch) recoveries(ctx context.Context, back []vm.RecoveredHost, now time.Time) []string {
	all, err := w.watched(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "[host-watch] tick failed: "+err.Error())
		return nil
	}
	var done []string
	for _, h := range back {
		m := slackx.Message{Channel: w.cfg.AlertChannel, Text: RecoveryMessage(
			RecoveredInfo{Name: h.Name, Node: h.Node, Cluster: h.Cluster, SilentSince: h.SilentSince}, all, float64(w.cfg.SilentMinutes*60), now)}
		if h.Channel != nil {
			m.Channel = *h.Channel
		}
		if h.TS != nil && *h.TS != "" {
			m.ThreadTS = *h.TS
		}
		if _, err := w.post(ctx, m); err != nil {
			slog.WarnContext(ctx, "[host-watch] recovery of "+h.Name+" not posted: "+err.Error())
			continue
		}
		done = append(done, labelOf(h.Name, h.Node))
	}
	return done
}

// post runs the Slack call under Guard: a panicking poster is an error here, so the claims go back.
func (w *Watch) post(ctx context.Context, m slackx.Message) (ts string, err error) {
	err = slack.Guard(ctx, "host-watch post", func() error {
		var e error
		ts, e = w.poster.Post(ctx, m)
		return e
	})
	return ts, err
}

func (w *Watch) announce(ctx context.Context, silent []vm.SilentHost, now time.Time) []string {
	names := make([]string, len(silent))
	for i, h := range silent {
		names[i] = h.Name
	}
	if err := w.send(ctx, silent, names, now); err != nil {
		// Give the claims back so the next minute tries again: a silence nobody was told about is the one
		// failure this exists to prevent.
		_ = w.store.UnclaimSilent(ctx, names)
		slog.ErrorContext(ctx, "[host-watch] could not announce "+strings.Join(names, ", ")+" — will retry: "+err.Error())
		return nil
	}
	out := make([]string, len(silent))
	for i, h := range silent {
		out[i] = labelOf(h.Name, h.Node)
	}
	slog.WarnContext(ctx, "[host-watch] announced silent host(s): "+strings.Join(names, ", "))
	return out
}

func (w *Watch) send(ctx context.Context, silent []vm.SilentHost, names []string, now time.Time) error {
	all, err := w.watched(ctx)
	if err != nil {
		return err
	}
	byName := map[string]WatchedHost{}
	for _, h := range all {
		byName[h.Name] = h
	}
	entries := make([]SilentEntry, len(silent))
	for i, h := range silent {
		wh, ok := byName[h.Name]
		if !ok {
			wh = WatchedHost{Name: h.Name, Node: h.Node, Cluster: h.Cluster, Snapshot: h.Snapshot,
				LastSeenSeconds: float64(now.UnixMilli()-h.LastSeen.UnixMilli()) / 1000}
		}
		entries[i] = SilentEntry{WatchedHost: wh, LastSeen: h.LastSeen}
	}
	text := SilenceMessage(entries, all, float64(w.cfg.SilentMinutes*60), now)
	ts, err := w.post(ctx, slackx.Message{Channel: w.cfg.AlertChannel, Text: text})
	if err != nil {
		return err
	}
	if ts != "" {
		return w.store.SilenceAnnounced(ctx, names, w.cfg.AlertChannel, ts)
	}
	return nil
}
