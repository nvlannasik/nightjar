// Package sqsrpc is the agent's request/reply over SQS: send on a per-target request queue, get
// the answer on ONE shared response queue, routed by requestId. It knows nothing of what the
// bodies mean (TS SqsMcpDispatcher, sqs-client.ts). A request is never retried here: a retry is
// a second requestId, and a write whose reply was lost would run twice.
package sqsrpc

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/google/uuid"

	napi "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/response"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// Options tunes a Dispatcher; zero values are the production defaults.
type Options struct {
	PollWaitSeconds int32         // long-poll wait; default 10
	RetryDelay      time.Duration // pause after a failed receive; default 2s
	NewID           func() string // requestId source; default uuid v4
}

type reply struct {
	raw json.RawMessage
	err error
}

type waiter struct {
	label string
	ch    chan reply // buffered 1: the router never blocks on a waiter that left
}

// Dispatcher owns the shared response queue. One per process.
type Dispatcher struct {
	sqs           napi.SQSAPI
	responseQueue string
	o             Options

	mu             sync.Mutex
	responseURL    string
	requestURLs    map[string]string
	pending        map[string]*waiter
	issued         map[string]time.Time // tombstones: our own timed-out requests
	longestTimeout time.Duration
	stop           context.CancelFunc
	done           chan struct{}
	closed         bool
}

// NewDispatcher builds an idle dispatcher; the receive loop starts on the first Request.
func NewDispatcher(c napi.SQSAPI, responseQueue string, o Options) *Dispatcher {
	if o.PollWaitSeconds == 0 {
		o.PollWaitSeconds = 10
	}
	if o.RetryDelay == 0 {
		o.RetryDelay = 2 * time.Second
	}
	if o.NewID == nil {
		o.NewID = uuid.NewString
	}
	return &Dispatcher{
		sqs: c, responseQueue: responseQueue, o: o,
		requestURLs: map[string]string{}, pending: map[string]*waiter{}, issued: map[string]time.Time{},
		longestTimeout: 60 * time.Second,
	}
}

// Request sends body(requestId) to requestQueue and returns the raw `response` of the reply. The
// body builder is where the caller puts its deadline and traceId.
func (d *Dispatcher) Request(ctx context.Context, requestQueue string, body func(requestID string) any, timeout time.Duration, label string) (json.RawMessage, error) {
	if err := d.ensureStarted(ctx); err != nil {
		return nil, err
	}
	url, err := d.requestURL(ctx, requestQueue)
	if err != nil {
		return nil, err
	}
	id := d.o.NewID()
	payload, err := response.Marshal(body(id)) // not json.Marshal: it escapes < > & (6 bytes each), JSON.stringify does not
	if err != nil {
		return nil, fmt.Errorf("bridge %s: encode request: %w", label, err)
	}
	w := &waiter{label: label, ch: make(chan reply, 1)}
	timer := time.NewTimer(timeout) // started before the send, as TS: the body's deadline counts from here
	defer timer.Stop()
	if err := d.register(id, w, timeout); err != nil {
		return nil, err
	}
	// Not cancelled with ctx: SQS may accept a message whose caller gave up, and the id must then be tombstoned.
	_, err = d.sqs.SendMessage(context.WithoutCancel(ctx), &sqs.SendMessageInput{
		QueueUrl: &url, MessageBody: aws.String(string(payload)),
		MessageGroupId: &id, MessageDeduplicationId: &id,
		MessageAttributes: telemetry.InjectSQS(ctx),
	})
	if err != nil {
		// The send may have landed anyway: keep the id so its reply is dropped, not released forever.
		d.abandon(id, w)
		return nil, &Error{Kind: ErrSend, Label: label, RequestID: id, Cause: err}
	}
	logger.FromContext(ctx).Debug("[sqsrpc] sent", "label", label, "requestId", id)
	return d.wait(ctx, id, w, timer, timeout)
}

func (d *Dispatcher) register(id string, w *waiter, timeout time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return &Error{Kind: ErrShutdown, Msg: "sqs dispatcher shutting down"}
	}
	d.longestTimeout = max(d.longestTimeout, timeout)
	d.pending[id] = w
	return nil
}

func (d *Dispatcher) wait(ctx context.Context, id string, w *waiter, timer *time.Timer, timeout time.Duration) (json.RawMessage, error) {
	select {
	case r := <-w.ch:
		return r.raw, r.err
	case <-timer.C:
		if !d.abandon(id, w) {
			r := <-w.ch // answered as the timer fired: the reply was already deleted, so use it
			return r.raw, r.err
		}
		return nil, &Error{Kind: ErrTimeout, Label: w.label, RequestID: id, Timeout: timeout}
	case <-ctx.Done():
		if !d.abandon(id, w) {
			r := <-w.ch
			return r.raw, r.err
		}
		return nil, ctx.Err()
	}
}

// abandon gives up on a request but keeps its id, so a late reply is dropped, not mistaken for another
// replica's. False means the waiter was already answered (its reply is in w.ch).
func (d *Dispatcher) abandon(id string, w *waiter) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending[id] != w {
		return false
	}
	delete(d.pending, id)
	d.issued[id] = time.Now().Add(2 * d.longestTimeout)
	return true
}

func (d *Dispatcher) requestURL(ctx context.Context, name string) (string, error) {
	d.mu.Lock()
	url, ok := d.requestURLs[name]
	d.mu.Unlock()
	if ok {
		return url, nil
	}
	url, err := napi.ResolveQueueURL(ctx, d.sqs, name, "[sqsrpc] queue %q not found, creating")
	if err != nil {
		return "", err // not cached: the next call looks again
	}
	d.mu.Lock()
	d.requestURLs[name] = url
	d.mu.Unlock()
	return url, nil
}

// Shutdown fails every pending waiter and stops the receive loop. Safe to call twice.
func (d *Dispatcher) Shutdown() {
	d.mu.Lock()
	d.closed = true
	for id, w := range d.pending {
		w.ch <- reply{err: &Error{Kind: ErrShutdown, RequestID: id, Msg: "MCP SQS dispatcher shutting down"}}
		delete(d.pending, id)
	}
	clear(d.issued)
	stop, done := d.stop, d.done
	d.mu.Unlock()
	if stop != nil {
		stop()
		<-done
	}
}
