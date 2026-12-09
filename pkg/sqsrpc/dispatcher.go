// Package sqsrpc is the agent's request/reply over SQS: send on a per-target request queue, get
// the answer on ONE shared response queue, routed by requestId. It knows nothing of what the
// bodies mean (TS SqsMcpDispatcher, sqs-client.ts). A request is never retried here: a retry is
// a second requestId, and a write whose reply was lost would run twice.
package sqsrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/google/uuid"

	napi "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/logger"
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
	payload, err := json.Marshal(body(id))
	if err != nil {
		return nil, fmt.Errorf("bridge %s: encode request: %w", label, err)
	}
	w := &waiter{label: label, ch: make(chan reply, 1)}
	if err := d.register(id, w, timeout); err != nil {
		return nil, err
	}
	_, err = d.sqs.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl: &url, MessageBody: aws.String(string(payload)),
		MessageGroupId: &id, MessageDeduplicationId: &id,
		MessageAttributes: telemetry.InjectSQS(ctx),
	})
	if err != nil {
		d.mu.Lock()
		delete(d.pending, id)
		d.mu.Unlock()
		return nil, fmt.Errorf("bridge %s: send: %w", label, err)
	}
	logger.FromContext(ctx).Debug("[sqsrpc] sent", "label", label, "requestId", id)
	return d.wait(ctx, id, w, timeout)
}

func (d *Dispatcher) register(id string, w *waiter, timeout time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errors.New("sqs dispatcher shutting down")
	}
	d.longestTimeout = max(d.longestTimeout, timeout)
	d.pending[id] = w
	return nil
}

func (d *Dispatcher) wait(ctx context.Context, id string, w *waiter, timeout time.Duration) (json.RawMessage, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-w.ch:
		return r.raw, r.err
	case <-timer.C:
		d.abandon(id, w)
		return nil, fmt.Errorf("bridge %s did not answer within %ss", w.label, strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64))
	case <-ctx.Done():
		d.abandon(id, w)
		return nil, ctx.Err()
	}
}

// abandon gives up on a request but keeps its id, so a late reply is dropped, not mistaken for another replica's.
func (d *Dispatcher) abandon(id string, w *waiter) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending[id] == w {
		delete(d.pending, id)
		d.issued[id] = time.Now().Add(2 * d.longestTimeout)
	}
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
		w.ch <- reply{err: errors.New("MCP SQS dispatcher shutting down")}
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
