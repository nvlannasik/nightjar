package slackapp

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Asked is how Ask answered. Only Queued started anything.
type Asked int

// What Ask can answer, in the order it decides them.
const (
	Queued    Asked = iota + 1 // the question is posted in the thread and its turn is queued
	Unknown                    // a thread the agent knows no channel for
	Busy                       // a question from the dashboard is already open in the thread
	Throttled                  // the person asked ten questions in the last ten minutes
	Stopping                   // the agent is shutting down
)

const (
	askPerWindow = 10
	askWindow    = 10 * time.Minute
)

var errNotDashboardUser = errors.New("an asker must be a dashboard account")

// askState is what limits the dashboard's door, in this process's memory (the agent runs one replica):
// one open question per thread, ten accepted per person in ten minutes. Both maps are emptied as their entries
// end or age out, so they hold only what is live.
type askState struct {
	mu     sync.Mutex
	open   map[string]string      // thread -> who asked, until its turn is over
	recent map[string][]time.Time // person -> when each accepted question was taken
}

// take decides and, for Queued, takes the thread and a place in the person's ten, in one step: of two
// questions at the same moment one is Queued and the other Busy.
func (s *askState) take(thread, by string, now time.Time, stopping bool) Asked {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open, s.recent = map[string]string{}, map[string][]time.Time{}
	}
	for who, at := range s.recent {
		if at = slices.DeleteFunc(at, func(t time.Time) bool { return !t.After(now.Add(-askWindow)) }); len(at) == 0 {
			delete(s.recent, who)
		} else {
			s.recent[who] = at
		}
	}
	switch {
	case s.open[thread] != "":
		return Busy
	case len(s.recent[by]) >= askPerWindow:
		return Throttled
	case stopping:
		return Stopping
	}
	s.open[thread] = by
	s.recent[by] = append(s.recent[by], now)
	return Queued
}

// free ends a thread's open question; uncount also gives back the place in the person's ten (a question that
// was never posted is not one of them).
func (s *askState) free(thread, by string, uncount bool, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, thread)
	if !uncount {
		return
	}
	if i := slices.IndexFunc(s.recent[by], at.Equal); i >= 0 {
		s.recent[by] = slices.Delete(s.recent[by], i, i+1)
	}
	if len(s.recent[by]) == 0 {
		delete(s.recent, by)
	}
}

// Answering is whether a question from the dashboard is open in the thread.
func (a *App) Answering(thread string) bool {
	a.ask.mu.Lock()
	defer a.ask.mu.Unlock()
	return a.ask.open[thread] != ""
}

// AskRetryAfter is when the person's oldest counted question leaves their ten minutes, at least a second.
func (a *App) AskRetryAfter(by string) time.Duration {
	a.ask.mu.Lock()
	defer a.ask.mu.Unlock()
	at := a.ask.recent[by]
	if len(at) == 0 {
		return time.Second
	}
	return max(time.Second, at[0].Add(askWindow).Sub(a.Now()))
}

// Ask is a question that comes from outside Slack (the dashboard's): it is posted in the thread as the person's
// words, escaped so it can ping nobody, and then taken as a mention of that thread (the same queue, memory and
// rules; a word that is a command in Slack is only a word here). by is remediation.DashboardUser's, and goes
// nowhere as a Slack id. The post and the turn run on the drain's context and are waited for by Wait, so a caller
// who leaves, or whose ctx ends first, changes nothing: it only does not learn how it went. A question Slack
// refuses starts nothing and costs no place in the person's ten.
func (a *App) Ask(ctx context.Context, channel, thread, by, text string) (Asked, error) {
	name, ok := remediation.DashboardName(by)
	if !ok {
		return 0, errNotDashboardUser
	}
	if channel == "" || thread == "" {
		return Unknown, nil
	}
	now := a.Now()
	stopping := a.Draining() || (a.Stopping != nil && a.Stopping())
	if got := a.ask.take(thread, by, now, stopping); got != Queued {
		return got, nil
	}
	tc, stop := a.TurnCtx(ctx)
	// Tracked from the moment it is taken: a drain that comes while Slack is slow still names the thread. The
	// turn's own tracking (queueTurn) overlaps this one for a moment; the notifier says one thing per thread.
	done := a.Track(slack.Accepted{Channel: channel, ThreadTs: thread, Kind: slack.KindMention})
	a.bg.Add(1) // before the answer: the shutdown closes the API, then waits, so nothing is added after Wait
	out := make(chan error, 1)
	go func() {
		defer a.bg.Done()
		defer stop()
		defer done()
		out <- a.postQuestion(tc, channel, thread, by, name, text, now)
	}()
	select {
	case err := <-out:
		if err != nil {
			return 0, err
		}
		return Queued, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// postQuestion posts the question and links its turn; the thread's slot is freed when the turn is over, or here
// when no turn was linked.
func (a *App) postQuestion(tc context.Context, channel, thread, by, name, text string, at time.Time) error {
	posted, linked := false, false
	defer func() {
		if !linked {
			a.ask.free(thread, by, !posted, at)
		}
	}()
	err := slack.Guard(tc, "ask", func() error {
		for i, part := range askedParts(name, text) {
			_, err := a.Poster.Post(tc, slackx.Message{Channel: channel, ThreadTS: thread, Text: part, NoUnfurl: true, NoUnfurlMedia: true})
			if err != nil && i == 0 {
				return err
			}
			if err != nil { // the question stands, partly: its turn must follow, the model has all of it
				slog.WarnContext(tc, "[ask] a later part of the question was not posted", "thread", thread, "by", by, "err", err)
				continue
			}
			posted = true
		}
		// by is the audit. The model reads what Slack would have delivered, so an answer that repeats it pings nobody.
		a.queueMention(tc, channel, thread, by, "", slackEscape(text), func() { a.ask.free(thread, by, false, at) })
		linked = true
		return nil
	})
	if err != nil {
		slog.WarnContext(tc, "[ask] the question was not posted", "thread", thread, "by", by, "err", err)
	}
	return err
}

// askPostLimit is how long (UTF-16 units, as Slack counts) one part of a question may be. Slack cuts a longer
// post where it likes, which could leave a line without its mark, so the parts are ours.
const askPostLimit = 3500

var (
	slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	// lineBreaks are the breaks that are not \n; each starts a line of its own in the thread, so each becomes one
	// before the text is quoted.
	lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n", "\u0085", "\n")
)

// askedParts is the question as the thread reads it: the person's name on a line of its own, then every line of the
// text quoted ("> " before the escaped line, empty lines too), so nothing typed can pass for a line of the agent's.
// Slack reads &, < and > as markup (a mention, a channel call, a link), so they are escaped, in the name too. A line
// longer than a part is cut, each piece with its mark.
func askedParts(name, text string) []string {
	var parts []string
	cur := slackEscape(name) + " asks on the dashboard:"
	// a piece must fit behind the name, so the first post is never the name alone
	room := askPostLimit - jsstr.Len16(cur) - 1
	for _, line := range strings.Split(lineBreaks.Replace(text), "\n") {
		for _, q := range quotedPieces(line, room) {
			if jsstr.Len16(cur)+1+jsstr.Len16(q) > askPostLimit {
				parts, cur = append(parts, cur), q
			} else {
				cur += "\n" + q
			}
		}
	}
	return append(parts, cur)
}

// quotedPieces is one line, escaped and quoted, in as many pieces of at most limit units as needed (one for an empty line).
func quotedPieces(line string, limit int) []string {
	var out []string
	cur := "> "
	for _, r := range line {
		e := slackEscape(string(r))
		if jsstr.Len16(cur)+jsstr.Len16(e) > limit-2 {
			out, cur = append(out, cur), "> "
		}
		cur += e
	}
	return append(out, cur)
}
