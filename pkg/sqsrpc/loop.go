package sqsrpc

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	napi "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Orphan release, as TS releaseVisibilitySeconds: a message another replica owns goes straight
// back (0 s) until it has been seen this many times, then backs off so a dead owner's reply
// stops spinning every poll.
const (
	releaseFastLimit = 20
	orphanBackoffSec = 60
)

func releaseVisibilitySeconds(receiveCount int) int32 {
	if receiveCount > releaseFastLimit {
		return orphanBackoffSec
	}
	return 0
}

type envelope struct {
	RequestID string          `json:"requestId"`
	Response  json.RawMessage `json:"response"`
	Error     string          `json:"error"`
}

// parseEnvelope is TS parseResponseBody: nil for anything that can never be routed.
func parseEnvelope(body string) *envelope {
	var e envelope
	if body == "" || json.Unmarshal([]byte(body), &e) != nil || e.RequestID == "" {
		return nil
	}
	return &e
}

func (d *Dispatcher) ensureStarted(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return &Error{Kind: ErrShutdown, Msg: "sqs dispatcher shutting down"}
	}
	if d.stop != nil {
		return nil
	}
	url, err := napi.ResolveQueueURL(ctx, d.sqs, d.responseQueue, "[sqsrpc] queue %q not found, creating")
	if err != nil {
		return err // not marked started: the next call tries again
	}
	d.responseURL = url
	// A fresh root, not the first caller's ctx: the loop belongs to no investigation or trace (TS untraced()).
	loopCtx, stop := context.WithCancel(context.Background())
	d.stop = stop
	d.done = make(chan struct{})
	logger.FromContext(ctx).Info("[sqsrpc] response queue", "url", url)
	go d.loop(loopCtx, url, d.done)
	return nil
}

func (d *Dispatcher) loop(ctx context.Context, url string, done chan struct{}) {
	defer close(done)
	log := logger.FromContext(ctx)
	for ctx.Err() == nil {
		out, err := d.sqs.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl: &url, MaxNumberOfMessages: 10, WaitTimeSeconds: d.o.PollWaitSeconds,
			MessageSystemAttributeNames: []types.MessageSystemAttributeName{types.MessageSystemAttributeNameApproximateReceiveCount},
		})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Error("[sqsrpc] dispatcher error, retrying", "err", err, "in", d.o.RetryDelay.String())
			select {
			case <-ctx.Done():
			case <-time.After(d.o.RetryDelay):
			}
			continue
		}
		d.purgeTombstones()
		for _, m := range out.Messages {
			if err := d.route(ctx, url, m); err != nil {
				log.Error("[sqsrpc] routing failed (left for redelivery)", "err", err)
			}
		}
	}
}

func (d *Dispatcher) route(ctx context.Context, url string, m types.Message) error {
	log := logger.FromContext(ctx)
	e := parseEnvelope(aws.ToString(m.Body))
	if e == nil {
		log.Error("[sqsrpc] unroutable response body, deleting", "body", truncate(aws.ToString(m.Body), 200))
		return d.del(ctx, url, m)
	}
	d.mu.Lock()
	w := d.pending[e.RequestID]
	_, late := d.issued[e.RequestID]
	d.mu.Unlock()
	switch {
	case w != nil:
		if err := d.del(ctx, url, m); err != nil {
			return err
		}
		d.deliver(e, w)
		return nil
	case late:
		log.Warn("[sqsrpc] late reply dropped", "requestId", e.RequestID)
		return d.del(ctx, url, m)
	}
	return d.release(ctx, url, m) // another replica's
}

func (d *Dispatcher) deliver(e *envelope, w *waiter) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// Gone if the waiter timed out between the lookup and now: abandon already tombstoned it.
	if d.pending[e.RequestID] != w {
		return
	}
	delete(d.pending, e.RequestID)
	d.issued[e.RequestID] = time.Now().Add(2 * d.longestTimeout)
	// Under the lock, so "not pending" always means the reply is already in w.ch (buffered 1).
	switch {
	case e.Error != "":
		w.ch <- reply{err: &Error{Kind: ErrRemote, Label: w.label, RequestID: e.RequestID, Msg: e.Error}}
	case len(e.Response) == 0 || string(e.Response) == "null":
		w.ch <- reply{err: &Error{Kind: ErrEmptyEnvelope, Label: w.label, RequestID: e.RequestID}}
	default:
		w.ch <- reply{raw: e.Response}
	}
}

func (d *Dispatcher) del(ctx context.Context, url string, m types.Message) error {
	_, err := d.sqs.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: &url, ReceiptHandle: m.ReceiptHandle})
	return err
}

func (d *Dispatcher) release(ctx context.Context, url string, m types.Message) error {
	n := 1
	fmt.Sscanf(m.Attributes[string(types.MessageSystemAttributeNameApproximateReceiveCount)], "%d", &n) //nolint:errcheck // unparsable keeps 1
	_, err := d.sqs.ChangeMessageVisibility(ctx, &sqs.ChangeMessageVisibilityInput{
		QueueUrl: &url, ReceiptHandle: m.ReceiptHandle, VisibilityTimeout: releaseVisibilitySeconds(n),
	})
	return err
}

func (d *Dispatcher) purgeTombstones() {
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, exp := range d.issued {
		if !now.Before(exp) {
			delete(d.issued, id)
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
