package intake

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

// FlapWindowMinutes: a group that fires again within this long of resolving is the same incident
// flapping.
const FlapWindowMinutes = 60

// joinRunning: the group fired again while its investigation is still RUNNING, before the RCA is
// stored, so continueOpen and reopenFlap (both read stored incidents) cannot see it. One line goes
// into the running thread. A resolve this replica held for it is dropped: the group is firing again,
// so the incident must not close on store (CloseIfResolvedEarly also asks Alertmanager, which covers
// a resolve held on another replica).
//
// An entry left in Valkey by a pod that crashed (no drain) still reads as running until its
// 15-minute TTL: a re-fire inside that window joins a thread nobody is answering.
func (r *Router) joinRunning(ctx context.Context, labels map[string]string, firing []correlation.AlertItem, name string) (bool, error) {
	key := IncidentKey(labels)
	threadTs, entry, local := r.unstored.Find(key)
	if !local {
		var ok bool
		if threadTs, entry, ok = findRemote(r.InFlight.Remote(ctx), key); !ok {
			return false, nil
		}
	}
	channel := entry.Channel
	if channel == "" {
		channel = r.Channel
	}
	if channel == "" {
		return false, nil
	}
	dropped := local && r.unstored.Drop(threadTs)
	suffix := ""
	if dropped {
		suffix = " (the resolve that arrived meanwhile no longer applies)"
	}
	text := fmt.Sprintf("🔁 *Fired again while this investigation is still running* — %s%s. Same alert group, so it was "+
		"not investigated a second time%s; the RCA lands here.", name, firingNow(firing), suffix)
	if _, err := r.Poster.Post(ctx, msg(channel, threadTs, text)); err != nil {
		return false, err
	}
	slog.InfoContext(ctx, "alert fired again while its investigation runs — joined it, not re-investigated",
		"alert", name, "thread", threadTs, "held_resolve_dropped", dropped)
	return true, nil
}

// findRemote is the entry of key in the inflight: mirror, the lowest thread first.
func findRemote(m map[string]alerts.InFlightEntry, key string) (string, alerts.InFlightEntry, bool) {
	ts := make([]string, 0, len(m))
	for k := range m {
		ts = append(ts, k)
	}
	sort.Strings(ts)
	for _, k := range ts {
		if m[k].Key == key {
			return k, m[k], true
		}
	}
	return "", alerts.InFlightEntry{}, false
}

// firingNow is " — firing now: `a`, `b`" for the group's distinct pods, six at most.
func firingNow(firing []correlation.AlertItem) string {
	seen := map[string]bool{}
	var pods []string
	for _, a := range firing {
		if p := a.Labels["pod"]; p != "" && !seen[p] {
			seen[p] = true
			pods = append(pods, p)
		}
	}
	if len(pods) == 0 {
		return ""
	}
	shown := pods[:min(len(pods), 6)]
	more := ""
	if len(pods) > 6 {
		more = fmt.Sprintf(" and %d more", len(pods)-6)
	}
	return " — firing now: `" + strings.Join(shown, "`, `") + "`" + more
}

// continueOpen: the group is STILL FIRING and its incident is still open. Alertmanager re-sends it
// every repeat_interval (1 h) and the dedup claim lasts 12 h, so every ~13 h the claim lapsed and the
// next repeat started a full investigation in a new thread. One line goes into the open incident's
// thread instead, at most once per claim.
func (r *Router) continueOpen(ctx context.Context, labels map[string]string, name string) (bool, error) {
	open, err := r.Store.OpenForGroup(ctx, labels, incidents.DefaultOpenForGroupHours)
	if err != nil || open == nil {
		return false, err
	}
	hours := roundUnits(r.Now().Sub(open.At), time.Hour)
	text := fmt.Sprintf("⏳ *Still firing* — %s, %d h since this incident opened. Same alert, same labels, and the "+
		"incident is still open, so it was not investigated again. Mention me to look again, or say `resolved` "+
		"once it is fixed.", name, hours)
	if _, err := r.Poster.Post(ctx, msg(open.Channel, open.ThreadTs, text)); err != nil {
		return false, err
	}
	slog.InfoContext(ctx, "alert still firing — noted in the open incident, not re-investigated",
		"alert", name, "hours", hours, "incident", open.ID, "thread", open.ThreadTs)
	return true, nil
}

// reopenFlap: the same group resolved within FlapWindowMinutes. Matched on the stored group labels
// exactly (cluster, node or pod included), so another node's alert of the same name is its own
// incident. Not re-investigated: the thread holds the RCA and a human can mention the agent. The
// incident is reopened, so the next resolve closes it in the same thread.
func (r *Router) reopenFlap(ctx context.Context, labels map[string]string, name string) (bool, error) {
	prior, err := r.Store.RecentlyResolved(ctx, labels, FlapWindowMinutes)
	if err != nil || prior == nil {
		return false, err
	}
	reopened, err := r.Store.ReopenByID(ctx, prior.ID, "alertmanager-refire")
	if err != nil || reopened == nil {
		return false, err // another replica reopened it first: never two messages, never a lost alert
	}
	ago := roundUnits(r.Now().Sub(prior.At), time.Minute)
	text := fmt.Sprintf("🔁 *Fired again* — %s, %d min after it resolved. Same alert, same labels: this is the incident "+
		"above flapping, so it was reopened here instead of starting a new investigation. The RCA above still "+
		"stands — mention me if you want it checked again.", name, ago)
	if _, err := r.Poster.Post(ctx, msg(prior.Channel, prior.ThreadTs, text)); err != nil {
		return false, err
	}
	slog.InfoContext(ctx, "alert fired again after resolving — reopened, not re-investigated",
		"alert", name, "minutes", ago, "incident", prior.ID, "thread", prior.ThreadTs)
	return true, nil
}
