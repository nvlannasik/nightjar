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

// TrackJob tracks an alert investigation with its job as the meta, so a drain that cuts it can keep
// the job for the next pod (slack.CutNotifier saves Accepted.Resume).
func (t WorkTracker) TrackJob(job Job) func() {
	return t.W.Track(slack.Accepted{Channel: job.Channel, ThreadTs: job.ThreadTs, Kind: slack.KindAlert, Resume: &job})
}

// JobTracker is a Tracker that can carry an alert's resume job (WorkTracker is one); one that is not
// is told the work by kind only and a cut investigation is not kept.
type JobTracker interface{ TrackJob(job Job) func() }
