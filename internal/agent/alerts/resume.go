package alerts

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/pkg/cache"
)

const (
	resumePrefix = "resume"
	// ResumeTTL is how long a cut investigation waits for a pod to pick it up; past it the
	// thread's notice stands (a scale-to-zero that lasts is a decision, not an interruption).
	ResumeTTL = 30 * time.Minute
)

// ChangeScope: the alert's start time travels as ISO text.
type ChangeScope struct {
	AlertAt         string   `json:"alertAt"`
	Subjects        []string `json:"subjects"`
	ServiceSubjects []string `json:"serviceSubjects"`
}

// ResumeJob is an alert investigation a shutdown cut short, with everything needed to run it
// again in the same thread. JSON shape equals the TS ResumeJob.
type ResumeJob struct {
	Channel       string            `json:"channel"`
	ThreadTs      string            `json:"threadTs"`
	IssueText     string            `json:"issueText"`
	Labels        map[string]string `json:"labels"`
	Delegation    string            `json:"delegation"`
	AlertSeverity *string           `json:"alertSeverity"`
	ChangeScope   ChangeScope       `json:"changeScope"`
	NoticeTs      string            `json:"noticeTs,omitempty"`
	Running       InFlightEntry     `json:"running"` // registered again when it resumes
	CutAt         int64             `json:"cutAt"`   // ms
}

// ResumeQueue keeps cut jobs for the next pod; the DEL is the claim, so two replicas never run
// one twice. A nil cache keeps nothing.
type ResumeQueue struct{ c cache.Client }

func NewResumeQueue(c cache.Client) *ResumeQueue { return &ResumeQueue{c} }

// Save reports whether the job was kept; the caller words the thread's notice by it.
func (q *ResumeQueue) Save(ctx context.Context, j ResumeJob) bool {
	if q.c == nil {
		return false
	}
	// [] / {} not null: the TS reader iterates and indexes these
	if j.Labels == nil {
		j.Labels = map[string]string{}
	}
	if j.ChangeScope.Subjects == nil {
		j.ChangeScope.Subjects = []string{}
	}
	if j.ChangeScope.ServiceSubjects == nil {
		j.ChangeScope.ServiceSubjects = []string{}
	}
	s, err := marshal(j)
	if err == nil {
		err = q.c.Set(ctx, resumePrefix+":"+j.ThreadTs, s, ResumeTTL)
	}
	if err != nil {
		slog.Warn("[resume] could not keep the cut investigation", "thread", j.ThreadTs, "error", err)
		return false
	}
	return true
}

// Claim returns every kept job this call deleted; a key another pod deleted first is skipped.
func (q *ResumeQueue) Claim(ctx context.Context) []ResumeJob {
	if q.c == nil {
		return nil
	}
	keys, err := scanKeys(ctx, q.c, resumePrefix)
	var jobs []ResumeJob
	for _, k := range keys {
		if err != nil {
			break
		}
		var raw string
		var ok bool
		if raw, ok, err = q.c.Get(ctx, k); err != nil || !ok {
			continue
		}
		var n int64
		if n, err = q.c.Del(ctx, k); err != nil || n != 1 {
			continue
		}
		var j ResumeJob
		if json.Unmarshal([]byte(raw), &j) != nil {
			slog.Warn("[resume] key held no readable job — dropped", "key", k)
			continue
		}
		jobs = append(jobs, j)
	}
	if err != nil {
		slog.Warn("[resume] could not read the cut investigations", "error", err)
	}
	return jobs
}
