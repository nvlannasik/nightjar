package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

type sqsClient struct {
	d       *sqsrpc.Dispatcher
	queue   string
	timeout time.Duration
}

// NewSQS sends each request to the gitops request queue; the reply comes back on the shared
// response queue. One send per call: a lost reply is an error, never a retry.
func NewSQS(d *sqsrpc.Dispatcher, requestQueue string, timeout time.Duration) Client {
	return &sqsClient{d: d, queue: requestQueue, timeout: timeout}
}

func (c *sqsClient) Do(ctx context.Context, req sqsgitops.Request) (sqsgitops.Payload, error) {
	raw, err := c.d.Request(ctx, c.queue, func(id string) any { req.RequestID = id; return req }, c.timeout, "gitops")
	if err != nil {
		return sqsgitops.Payload{}, wordError(err, c.timeout)
	}
	var p sqsgitops.Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return sqsgitops.Payload{}, fmt.Errorf("GitOps worker sent an unreadable response: %w", err)
	}
	return p, nil
}

// wordError gives the dispatcher's typed errors the TS texts (sqs.ts); anything else passes through.
func wordError(err error, timeout time.Duration) error {
	var e *sqsrpc.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Kind {
	case sqsrpc.ErrRemote:
		return fmt.Errorf("GitOps worker error: %s", e.Msg)
	case sqsrpc.ErrEmptyEnvelope:
		return fmt.Errorf("GitOps worker returned an empty envelope for requestId=%s", e.RequestID)
	case sqsrpc.ErrTimeout:
		return fmt.Errorf("GitOps SQS timeout after %dms for requestId=%s", timeout.Milliseconds(), e.RequestID)
	case sqsrpc.ErrSend:
		return e.Cause
	case sqsrpc.ErrShutdown:
		return errors.New("GitOps SQS client shutting down")
	}
	return err
}
