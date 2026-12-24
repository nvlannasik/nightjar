package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/approval"
)

var (
	errInvalidDecision = &apiError{http.StatusUnprocessableEntity, "invalid_decision", "decision must be approve or reject", 0}
	errFixNotFound     = &apiError{http.StatusNotFound, "not_found", "no such fix", 0}
	errFixExpired      = &apiError{http.StatusConflict, "expired", "the approval window has passed", 0}
	errAlreadyDecided  = &apiError{http.StatusConflict, "already_decided", "this fix was already decided", 0}
	errNoDecider       = errors.New("no remediation flow")
)

// DecideRemediation approves or rejects a proposed fix: the flow's claim decides, and what the caller learns is
// the claim's answer, never how the write ended (the page reads the incident again for that). The role is
// admin, checked before this runs; nothing else here may start a write.
func (h *handlers) DecideRemediation(ctx context.Context, req gen.DecideRemediationRequestObject) (gen.DecideRemediationResponseObject, error) {
	if req.Body == nil || (req.Body.Decision != gen.Approve && req.Body.Decision != gen.Reject) {
		return nil, errInvalidDecision
	}
	var flow FixDecider
	if h.d.Decider != nil {
		flow = h.d.Decider()
	}
	if flow == nil {
		return nil, h.unavailable(ctx, "decide a fix", errNoDecider)
	}
	by := remediation.DashboardUser(userFromCtx(ctx).Username)
	got, err := flow.Decide(ctx, req.Id, by, req.Body.Decision == gen.Approve)
	h.decided(ctx, req.Id, string(req.Body.Decision), by, got, err)
	switch {
	case errors.Is(err, approval.ErrStopping), errors.Is(err, approval.ErrNoDecisions):
		return nil, errUnavailable
	case err != nil:
		return nil, h.unavailable(ctx, "decide a fix", err)
	}
	switch got {
	case approval.Executing:
		return gen.DecideRemediation202JSONResponse{Status: gen.Executing}, nil
	case approval.Rejected:
		return gen.DecideRemediation200JSONResponse{Status: gen.Rejected}, nil
	case approval.Expired:
		return nil, errFixExpired
	case approval.AlreadyDecided:
		return nil, errAlreadyDecided
	case approval.NotFound:
		return nil, errFixNotFound
	}
	return nil, h.unavailable(ctx, "decide a fix", errors.New("unknown decision"))
}

// decided is the one log line of a decision: which fix, what was asked, by whom and how it ended. Never the
// fix's parameters.
func (h *handlers) decided(ctx context.Context, id int64, decision, by string, got approval.Decision, err error) {
	outcome := map[approval.Decision]string{approval.Executing: "executing", approval.Rejected: "rejected", approval.Expired: "expired",
		approval.AlreadyDecided: "already_decided", approval.NotFound: "not_found"}[got]
	if err != nil {
		outcome = "failed"
	}
	h.d.Log.InfoContext(ctx, "[audit] remediation decision", "remediation", id, "decision", decision, "by", by, "outcome", outcome,
		"address", clientIP(infoFrom(ctx).r))
}
