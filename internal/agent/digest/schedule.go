package digest

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Outcome is what one tick did.
type Outcome string

// The outcomes of RunIfDue.
const (
	NotDue  Outcome = "not-due"
	Settled Outcome = "settled"
	Lost    Outcome = "lost"
	Failed  Outcome = "failed"
	Posted  Outcome = "posted"
)

const (
	firstTick = 30 * time.Second
	tickEvery = 5 * time.Minute
	// tickTimeout bounds a tick that shutdown let finish: up to three sources at collect's 20 s each, then
	// the post (15 s), inside the 110 s shutdown deadline.
	tickTimeout = 90 * time.Second
)

// Claimer is the per-day claim and the record of what was posted (Store).
type Claimer interface {
	Enabled() bool
	Claim(ctx context.Context, day, channel string) (bool, error)
	Posted(ctx context.Context, day, ts, text string) error
}

// Builder is the digest text for a moment (the agent's healthDigest: CollectDigest + RenderDigest).
type Builder func(ctx context.Context, now time.Time) (text string, err error)

// Scheduler posts the digest once a day, from DIGEST_TIME until 3 h after it. The first replica to
// claim the day in Postgres posts it; every other sees the claim taken and stays quiet. A claim whose
// post then fails is logged and the day skipped, never retried into a second message.
type Scheduler struct {
	Cfg     config.Digest
	Claims  Claimer
	Build   Builder
	Poster  slackx.Poster
	Now     func() time.Time // nil = time.Now
	First   time.Duration    // delay before the first tick; zero = 30 s
	Every   time.Duration    // zero = 5 min
	mu      sync.Mutex
	settled string // the last local day this replica settled: no claim query until the next
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Run ticks until ctx is cancelled. It returns at once when the digest is off (DIGEST_ENABLED=false,
// no channel, no database).
func (s *Scheduler) Run(ctx context.Context) {
	log := logger.FromContext(ctx)
	c := s.Cfg
	switch {
	case !c.Enabled:
		log.Info("[digest] off (DIGEST_ENABLED=false)")
		return
	case !s.Claims.Enabled():
		log.Info("[digest] off — needs Postgres for the per-day claim (set DB_HOST)")
		return
	case c.Channel == "":
		log.Info("[digest] off — no DIGEST_CHANNEL or SLACK_ALERT_CHANNEL")
		return
	}
	log.Info("[digest] daily at " + c.Time + " " + c.TimeZone + " to " + c.Channel) // TS's line
	first, every := s.First, s.Every
	if first == 0 {
		first = firstTick
	}
	if every == 0 {
		every = tickEvery
	}
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		// A tick that began finishes (see host-watch): a won claim must reach its post.
		tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tickTimeout)
		if _, err := s.RunIfDue(tctx, s.now()); err != nil {
			log.Error("[digest] tick failed", slog.Any("err", err))
		}
		cancel()
		t.Reset(every)
	}
}

// RunIfDue is one tick at now.
func (s *Scheduler) RunIfDue(ctx context.Context, now time.Time) (Outcome, error) {
	log := logger.FromContext(ctx)
	due, day := DigestDue(now, s.Cfg.Time, s.Cfg.TimeZone)
	if !due || s.Cfg.Channel == "" {
		return NotDue, nil
	}
	s.mu.Lock()
	if s.settled == day {
		s.mu.Unlock()
		return Settled, nil
	}
	s.mu.Unlock()
	won, err := s.Claims.Claim(ctx, day, s.Cfg.Channel)
	if err != nil {
		return Failed, err // unsettled: the next tick asks again
	}
	s.mu.Lock()
	s.settled = day
	s.mu.Unlock()
	if !won {
		return Lost, nil
	}
	text, err := s.Build(ctx, now)
	if err != nil {
		return Failed, err
	}
	ts, err := s.Poster.Post(ctx, slackx.Message{Channel: s.Cfg.Channel, Text: text, NoUnfurl: true})
	if err != nil {
		return Failed, err
	}
	if ts != "" {
		if err := s.Claims.Posted(ctx, day, ts, text); err != nil {
			log.Warn("[digest] posted but not recorded", slog.Any("err", err))
		}
	}
	log.Info("[digest] posted", slog.String("day", day), slog.String("channel", s.Cfg.Channel))
	return Posted, nil
}
