package gitops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	igitops "github.com/nvlannasik/nightjar/internal/gitops"
)

type inProcess struct {
	h       *igitops.Handler
	timeout time.Duration
}

var errCapped = errors.New("in-process gitops cap")

// NewInProcess runs the shared handler here instead of through the worker. Each call is capped at
// timeout (SQS_GITOPS_TIMEOUT_SECONDS, worker mode's bound): the approve path runs OpenPR/RevertPR on
// a detached ctx, so without the cap a hung GitHub call would hold the click forever.
func NewInProcess(h *igitops.Handler, timeout time.Duration) Client { return inProcess{h, timeout} }

func (c inProcess) Do(ctx context.Context, req sqsgitops.Request) (sqsgitops.Payload, error) {
	if req.RequestID == "" { // the SQS path gets one from the dispatcher; the PR branch name uses it
		req.RequestID = uuid.NewString()
	}
	ctx, cancel := context.WithTimeoutCause(ctx, c.timeout, errCapped)
	defer cancel()
	r := c.h.Handle(ctx, req)
	if r.Error != "" {
		if errors.Is(context.Cause(ctx), errCapped) {
			return sqsgitops.Payload{}, fmt.Errorf("GitOps in-process timeout after %dms for requestId=%s", c.timeout.Milliseconds(), req.RequestID)
		}
		return sqsgitops.Payload{}, fmt.Errorf("GitOps worker error: %s", r.Error)
	}
	if r.Response == nil {
		return sqsgitops.Payload{}, fmt.Errorf("GitOps worker returned an empty envelope for requestId=%s", r.RequestID)
	}
	return *r.Response, nil
}
