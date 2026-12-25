package api

import (
	"context"
	"errors"
	"net/http"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/slackapp"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// maxQuestion is the longest question, in characters (runes), after trimming.
const maxQuestion = 4000

var (
	errInvalidText = &apiError{http.StatusUnprocessableEntity, "invalid_text", "the question must be 1 to 4000 characters, with no control characters but line breaks and tabs", 0}
	errAskBusy     = &apiError{http.StatusConflict, "busy", "a question from the dashboard is already open in this thread", 0}
	errStopping    = &apiError{http.StatusServiceUnavailable, "stopping", "the agent is shutting down; try again once it is back", 0}
	errNoAsker     = errors.New("no slack app")
)

// questionOK is the trimmed text of a question that may be asked, or false. A control character other than a line
// break or a tab is refused: it would reach Slack and the model as it is.
func questionOK(raw string) (string, bool) {
	t := jsstr.Trim(raw)
	if t == "" || utf8.RuneCountInString(t) > maxQuestion {
		return "", false
	}
	for _, r := range t {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return "", false
		}
	}
	return t, true
}

// asker is the Slack app, or nil while there is none.
func (h *handlers) asker() ThreadAsker {
	if h.d.Asker == nil {
		return nil
	}
	return h.d.Asker()
}

// threadChannel is the channel a thread lives in: its incident's, else the one a mention in it noted. "" is a
// thread nothing is known of.
func (h *handlers) threadChannel(ctx context.Context, ts string) (string, error) {
	conv, err := h.conversations(ctx)
	if err != nil {
		return "", err
	}
	ch, err := h.d.Incidents.ThreadChannel(ctx, ts)
	if err != nil {
		return "", h.unavailable(ctx, "read the thread's channel", err)
	}
	if ch != "" {
		return ch, nil
	}
	vctx, cancel := context.WithTimeout(ctx, valkeyWait)
	defer cancel()
	if ch, err = conv.GetChannel(vctx, ts); err != nil {
		return "", h.unavailable(ctx, "read the thread's channel", err)
	}
	return ch, nil
}

// AskThread puts a question to the agent in a thread's Slack conversation (slackapp.App.Ask does the rest) and
// answers once the question is posted and its turn queued; the answer comes in the thread. The role is
// developer, checked before this runs. The order of the refusals is the contract's: 422, 404, 409, 429, 503.
func (h *handlers) AskThread(ctx context.Context, req gen.AskThreadRequestObject) (gen.AskThreadResponseObject, error) {
	by := remediation.DashboardUser(userFromCtx(ctx).Username)
	out, err := h.ask(ctx, req, by)
	h.asked(ctx, req.Ts, by, out, err)
	if err != nil {
		return nil, err
	}
	return gen.AskThread202JSONResponse{Status: gen.Queued}, nil
}

func (h *handlers) ask(ctx context.Context, req gen.AskThreadRequestObject, by string) (string, error) {
	text, ok := "", false
	if req.Body != nil {
		text, ok = questionOK(req.Body.Text)
	}
	if !ok {
		return "invalid", errInvalidText
	}
	if !threadTS.MatchString(req.Ts) {
		return "not_found", errNoThread
	}
	asker := h.asker()
	if asker == nil {
		return "failed", h.unavailable(ctx, "ask a thread", errNoAsker)
	}
	channel, err := h.threadChannel(ctx, req.Ts)
	if err != nil {
		return "failed", err
	}
	if channel == "" {
		return "not_found", errNoThread
	}
	got, err := asker.Ask(ctx, channel, req.Ts, by, text)
	if err != nil {
		outcome := "failed"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			outcome = "unknown" // the question may have been posted
		}
		return outcome, h.unavailable(ctx, "ask a thread", err)
	}
	switch got {
	case slackapp.Queued:
		return "queued", nil
	case slackapp.Unknown:
		return "not_found", errNoThread
	case slackapp.Busy:
		return "busy", errAskBusy
	case slackapp.Throttled:
		wait := asker.AskRetryAfter(by)
		return "throttled", &apiError{http.StatusTooManyRequests, "throttled", "too many questions; wait and try again", max(1, int((wait+time.Second-1)/time.Second))}
	case slackapp.Stopping:
		return "stopping", errStopping
	}
	return "failed", h.unavailable(ctx, "ask a thread", errors.New("unknown answer"))
}

// asked is the one log line of a question: which thread, by whom, how it ended and from where. Never the text.
func (h *handlers) asked(ctx context.Context, thread, by, outcome string, err error) {
	if err != nil && outcome == "" {
		outcome = "failed"
	}
	if !threadTS.MatchString(thread) {
		thread = "(not a thread)" // what a caller typed is not written into the log
	}
	h.d.Log.InfoContext(ctx, "[audit] dashboard question", "thread", thread, "by", by, "outcome", outcome,
		"address", clientIP(infoFrom(ctx).r))
}
