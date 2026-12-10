package intake

import (
	"context"

	"github.com/nvlannasik/nightjar/internal/agent/slack"
)

// WorkTracker is the Tracker over the app's slack.InFlightWork: router turns are named by the
// drain as "mention" work.
type WorkTracker struct {
	W *slack.InFlightWork[slack.Accepted]
}

func (t WorkTracker) Ctx() context.Context { return t.W.Ctx() }

func (t WorkTracker) Track(channel, threadTs, kind string) func() {
	return t.W.Track(slack.Accepted{Channel: channel, ThreadTs: threadTs, Kind: kind})
}
