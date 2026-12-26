package summary

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/internal/agent/replytext"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// CallTimeout is the call's own limit, inside the step's context.
const CallTimeout = 60 * time.Second

// lightFirst is how much of CallTimeout the light lane gets alone: a router stops when the caller's time is over,
// so a silent light backend would take the whole minute and the heavy lane would never be tried.
var lightFirst = 25 * time.Second

const recentDays = 30

// ErrSkipped is an incident that gets no call: a child of another, or one with no analysis to read.
var ErrSkipped = errors.New("no analysis to summarise")

// ErrUnusable is an answer of the model with nothing usable in it: the row is fine, the call is not at fault.
var ErrUnusable = errors.New("the answer had nothing usable")

// Summarizer is the one small call after an analysis is stored.
type Summarizer struct {
	llm   llm.Client // instrumented once (New), so the masking client under it is the one that sends
	usage *usage.Store
	store *Store
}

// New wraps client with trace.InstrumentLLM (rec and u may be nil). Pass the masked client the
// investigation uses, so what leaves is masked the same way.
func New(client llm.Client, rec *trace.Recorder, u *usage.Store, s *Store) *Summarizer {
	return &Summarizer{llm: trace.InstrumentLLM(client, rec), usage: u, store: s}
}

// Summarize is Run for the live path: a failure is one "[summary]" line and the error, a skip is neither.
func (s *Summarizer) Summarize(ctx context.Context, incidentID int64) error {
	_, err := s.Run(ctx, incidentID)
	if errors.Is(err, ErrSkipped) {
		return nil
	}
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("[summary] incident %d: %v", incidentID, err))
	}
	return err
}

// Run reads the row, makes one call and writes what is usable; it returns what it wrote. An answer with
// nothing usable writes nothing, so an earlier headline of the row stays.
func (s *Summarizer) Run(ctx context.Context, id int64) (Summary, error) {
	r, err := s.store.read(ctx, id)
	if err != nil {
		return Summary{}, err
	}
	rootCause := rcatext.Section(r.RCA, "Root Cause")
	if r.Child || rootCause == "" {
		return Summary{}, ErrSkipped
	}
	// A low confidence, or an answer that asked for input, reached no conclusion: no cause is offered.
	noCause := guards.ParseConfidence(r.RCA) == "low"
	if _, asked := replytext.AnswerAsksForInput(r.RCA); asked {
		noCause = true
	}
	var offered []Cause
	if !noCause {
		if offered, err = s.store.Recent(ctx, recentDays, maxCauses); err != nil {
			return Summary{}, err
		}
	}
	text := rootCause
	if tldr := rcatext.Section(r.RCA, "TL;DR"); tldr != "" {
		text = "Summary: " + tldr + "\n\nRoot cause: " + rootCause
	}
	cctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	if r.Thread != "" {
		cctx = logger.WithCorrelationID(cctx, r.Thread)
	}
	resp, err := s.chat(ctx, cctx, r, buildPrompt(r.Alertname, r.Namespace, r.Cluster, text, offered))
	if err != nil {
		return Summary{}, err
	}
	sum, err := parse(loop.ExtractText(resp.Content))
	if err != nil {
		return Summary{}, fmt.Errorf("%w: %v", ErrUnusable, err)
	}
	h := newHaystack(r.RCA, r.Alertname, r.Namespace, r.Cluster, r.Labels)
	sum = vet(sum, h, offered, noCause)
	if sum == (Summary{}) {
		return Summary{}, ErrUnusable
	}
	if err := s.store.Save(ctx, id, sum); err != nil {
		return Summary{}, err
	}
	return sum, nil
}

// chat is the call: on the light lane for lightFirst; when that limit alone ended it (the router has gone up by
// itself on any other error), once more on the heavy lane with what is left of cctx. Each answer is accounted, on the
// step's ctx (the call's may be over when the answer came in the last moment).
func (s *Summarizer) chat(ctx, cctx context.Context, r row, prompt string) (llm.Response, error) {
	msgs := []wire.Message{{Role: "user", Content: wire.Content{Text: prompt}}}
	lctx, stop := context.WithTimeout(cctx, lightFirst)
	resp, err := s.llm.Chat(llm.WithRoute(lctx, llm.RouteLight), msgs, nil, system)
	lightLimit := errors.Is(lctx.Err(), context.DeadlineExceeded) && cctx.Err() == nil
	stop()
	if err != nil && lightLimit {
		resp, err = s.llm.Chat(llm.WithRoute(cctx, llm.RouteHeavy), msgs, nil, system)
	}
	if err == nil && s.usage != nil && resp.Usage != nil {
		s.usage.Record(ctx, usage.Row{ThreadTs: r.Thread, Backend: resp.Backend, Route: resp.Route, Model: resp.Model, Usage: *resp.Usage})
	}
	return resp, err
}

// vet drops what may not be kept: a cause that was not offered, a name that occurs nowhere, any cause
// when none was to be given. A label equal to an offered one, without regard to case, is that one.
func vet(sum Summary, h haystack, offered []Cause, noCause bool) Summary {
	if sum.Headline != "" && h.missing(sum.Headline) != "" {
		sum.Headline = ""
	}
	if noCause {
		sum.CauseID, sum.CauseLabel = nil, ""
		return sum
	}
	if sum.CauseID != nil && !hasID(offered, *sum.CauseID) {
		sum.CauseID = nil
	}
	if sum.CauseLabel != "" {
		if i := indexLabel(offered, sum.CauseLabel); i >= 0 {
			sum.CauseID, sum.CauseLabel = &offered[i].ID, ""
		} else if h.missing(sum.CauseLabel) != "" {
			sum.CauseLabel = ""
		}
	}
	return sum
}

func hasID(cs []Cause, id int64) bool {
	for _, c := range cs {
		if c.ID == id {
			return true
		}
	}
	return false
}

func indexLabel(cs []Cause, label string) int {
	for i, c := range cs {
		if strings.EqualFold(strings.TrimSpace(c.Label), strings.TrimSpace(label)) {
			return i
		}
	}
	return -1
}
