package slackapp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// progress is the ":spinthinking: Round N" notice for one mention. The notice is created on the FIRST
// tool round, not up front: a one-round answer ("what can you do?") then posts nothing extra at all,
// while a scan that is about to spend minutes says so from the moment it starts spending them. No
// timer, and no "thinking..." message left hanging over a reply that already landed. clear deletes it
// rather than updating it to "done": a leftover "Round 3" line reads like the agent is still going.
//
// Posts and updates go out in order on their own goroutine (the loop never waits on Slack); a failed
// or dropped one is only a lost progress line, and stop waits for the last one, each Slack call
// having its own timeout.
type progress struct {
	p       slackx.Poster
	channel string
	thread  string

	ch   chan string
	wg   sync.WaitGroup
	once sync.Once

	mu sync.Mutex
	ts string
}

func newProgress(ctx context.Context, p slackx.Poster, channel, thread string) *progress {
	pr := &progress{p: p, channel: channel, thread: thread, ch: make(chan string, 64)}
	pr.wg.Go(func() {
		for text := range pr.ch {
			pr.send(ctx, text)
		}
	})
	return pr
}

func (pr *progress) send(ctx context.Context, text string) {
	pr.mu.Lock()
	ts := pr.ts
	pr.mu.Unlock()
	if ts != "" {
		if err := pr.p.Update(ctx, slackx.Message{Channel: pr.channel, TS: ts, Text: text}); err != nil {
			slog.DebugContext(ctx, "[slack] progress update failed", "thread", pr.thread, "err", err)
		}
		return
	}
	ts, err := pr.p.Post(ctx, slackx.Message{Channel: pr.channel, ThreadTS: pr.thread, Text: text})
	if err != nil {
		slog.DebugContext(ctx, "[slack] progress notice failed", "thread", pr.thread, "err", err)
		return
	}
	pr.mu.Lock()
	pr.ts = ts
	pr.mu.Unlock()
}

// onProgress is loop.InvestigateOptions.OnProgress: it never blocks (a full queue drops the line).
func (pr *progress) onProgress(round int, tools []string) {
	text := fmt.Sprintf(":spinthinking: Round %d", round)
	if len(tools) > 0 {
		text += " — " + strings.Join(tools, ", ")
	}
	select {
	case pr.ch <- text:
	default:
	}
}

// stop ends the notice's goroutine after the updates already queued went out.
func (pr *progress) stop() { pr.once.Do(func() { close(pr.ch); pr.wg.Wait() }) }

// clear removes the notice once the answer is under it.
func (pr *progress) clear(ctx context.Context) {
	pr.stop()
	pr.mu.Lock()
	ts := pr.ts
	pr.mu.Unlock()
	if ts == "" {
		return
	}
	if err := pr.p.Delete(ctx, pr.channel, ts); err != nil {
		slog.DebugContext(ctx, "[slack] could not remove the progress notice", "thread", pr.thread, "err", err)
	}
}
