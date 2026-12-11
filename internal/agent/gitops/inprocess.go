package gitops

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	igitops "github.com/nvlannasik/nightjar/internal/gitops"
)

type inProcess struct{ h *igitops.Handler }

// NewInProcess runs the shared handler here instead of through the worker.
func NewInProcess(h *igitops.Handler) Client { return inProcess{h} }

func (c inProcess) Do(ctx context.Context, req sqsgitops.Request) (sqsgitops.Payload, error) {
	if req.RequestID == "" { // the SQS path gets one from the dispatcher; the PR branch name uses it
		req.RequestID = uuid.NewString()
	}
	r := c.h.Handle(ctx, req)
	if r.Error != "" {
		return sqsgitops.Payload{}, fmt.Errorf("GitOps worker error: %s", r.Error)
	}
	if r.Response == nil {
		return sqsgitops.Payload{}, fmt.Errorf("GitOps worker returned an empty envelope for requestId=%s", r.RequestID)
	}
	return *r.Response, nil
}
