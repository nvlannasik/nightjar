package transport

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type fakeSQS struct {
	mu     sync.Mutex
	inputs []*sqs.ReceiveMessageInput
	script func(n int, in *sqs.ReceiveMessageInput) (*sqs.ReceiveMessageOutput, error)
}

func (f *fakeSQS) ReceiveMessage(_ context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, in)
	n := len(f.inputs)
	f.mu.Unlock()
	return f.script(n, in)
}
func (*fakeSQS) GetQueueUrl(context.Context, *sqs.GetQueueUrlInput, ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	return nil, errors.New("unexpected")
}
func (*fakeSQS) CreateQueue(context.Context, *sqs.CreateQueueInput, ...func(*sqs.Options)) (*sqs.CreateQueueOutput, error) {
	return nil, errors.New("unexpected")
}
func (*fakeSQS) SendMessage(context.Context, *sqs.SendMessageInput, ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	return nil, errors.New("unexpected")
}
func (*fakeSQS) DeleteMessage(context.Context, *sqs.DeleteMessageInput, ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	return nil, errors.New("unexpected")
}
func (*fakeSQS) ChangeMessageVisibility(context.Context, *sqs.ChangeMessageVisibilityInput, ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error) {
	return nil, errors.New("unexpected")
}
func (*fakeSQS) GetQueueAttributes(context.Context, *sqs.GetQueueAttributesInput, ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error) {
	return nil, errors.New("unexpected")
}
func (*fakeSQS) SetQueueAttributes(context.Context, *sqs.SetQueueAttributesInput, ...func(*sqs.Options)) (*sqs.SetQueueAttributesOutput, error) {
	return nil, errors.New("unexpected")
}

func msg(body, rh string) types.Message {
	return types.Message{Body: aws.String(body), ReceiptHandle: aws.String(rh)}
}

func TestPollReceiveHandlesEachMessageAndStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeSQS{script: func(n int, _ *sqs.ReceiveMessageInput) (*sqs.ReceiveMessageOutput, error) {
		if n == 1 {
			return &sqs.ReceiveMessageOutput{Messages: []types.Message{msg(`{"a":1}`, "rh-1"), msg(`{"b":2}`, "rh-2")}}, nil
		}
		cancel()
		return &sqs.ReceiveMessageOutput{}, nil
	}}
	var mu sync.Mutex
	got := map[string]string{}
	beats := 0
	pollRequests(ctx, PollDeps{Client: f, RequestURL: "https://q/req", Concurrency: 4, PollWaitSeconds: 1, VisibilitySeconds: 65,
		Backoff: time.Millisecond, Heartbeat: func() { beats++ },
		Handle: func(_ context.Context, b, rh string) error { mu.Lock(); got[rh] = b; mu.Unlock(); return nil }})
	if got["rh-1"] != `{"a":1}` || got["rh-2"] != `{"b":2}` || beats < 1 {
		t.Fatalf("got %v beats %d", got, beats)
	}
	in := f.inputs[0]
	if in.VisibilityTimeout != 65 || *in.QueueUrl != "https://q/req" || in.MaxNumberOfMessages != 4 || in.WaitTimeSeconds != 1 {
		t.Fatalf("input %+v", in)
	}
}

func TestPollHandlerErrorDoesNotStopLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeSQS{script: func(n int, _ *sqs.ReceiveMessageInput) (*sqs.ReceiveMessageOutput, error) {
		if n == 1 {
			return &sqs.ReceiveMessageOutput{Messages: []types.Message{msg("x", "rh")}}, nil
		}
		cancel()
		return &sqs.ReceiveMessageOutput{}, nil
	}}
	pollRequests(ctx, PollDeps{Client: f, RequestURL: "u", Concurrency: 1, PollWaitSeconds: 1, VisibilitySeconds: 65,
		Backoff: time.Millisecond, Heartbeat: func() {},
		Handle: func(context.Context, string, string) error { return errors.New("handler blew up") }})
	if len(f.inputs) < 2 {
		t.Fatalf("receives %d", len(f.inputs))
	}
}

func TestPollErrorBacksOffAndRetries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeSQS{script: func(n int, _ *sqs.ReceiveMessageInput) (*sqs.ReceiveMessageOutput, error) {
		if n == 1 {
			return nil, errors.New("throttled")
		}
		cancel()
		return &sqs.ReceiveMessageOutput{}, nil
	}}
	pollRequests(ctx, PollDeps{Client: f, RequestURL: "u", Concurrency: 1, PollWaitSeconds: 1, VisibilitySeconds: 65,
		Backoff: time.Millisecond, Heartbeat: func() {}, Handle: nil})
	if len(f.inputs) != 2 {
		t.Fatalf("receives %d", len(f.inputs))
	}
}

func TestPollConcurrencyCapAndDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	f := &fakeSQS{script: func(n int, in *sqs.ReceiveMessageInput) (*sqs.ReceiveMessageOutput, error) {
		switch n {
		case 1:
			return &sqs.ReceiveMessageOutput{Messages: []types.Message{msg("a", "1"), msg("b", "2")}}, nil
		case 2: // both slots busy would block before this; one slot is free here
			if in.MaxNumberOfMessages != 1 {
				t.Errorf("free slots: %d", in.MaxNumberOfMessages)
			}
			cancel()
		}
		return &sqs.ReceiveMessageOutput{}, nil
	}}
	done := make(chan struct{})
	finished := 0
	var mu sync.Mutex
	go func() {
		defer close(done)
		pollRequests(ctx, PollDeps{Client: f, RequestURL: "u", Concurrency: 3, PollWaitSeconds: 1, VisibilitySeconds: 65,
			Backoff: time.Millisecond, Heartbeat: func() {},
			Handle: func(context.Context, string, string) error {
				started <- struct{}{}
				<-release
				mu.Lock()
				finished++
				mu.Unlock()
				return nil
			}})
	}()
	<-started
	<-started
	select {
	case <-done:
		t.Fatal("returned before in-flight work drained")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done
	if finished != 2 {
		t.Fatalf("finished %d", finished)
	}
}

func TestPollMessageHandledInSendersTrace(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	const tid = "4bf92f3577b34da6a3ce929d0e0e4736"
	ctx, cancel := context.WithCancel(context.Background())
	m := msg("{}", "rh")
	m.MessageAttributes = map[string]types.MessageAttributeValue{
		"traceparent": {DataType: aws.String("String"), StringValue: aws.String("00-" + tid + "-00f067aa0ba902b7-01")}}
	f := &fakeSQS{script: func(n int, _ *sqs.ReceiveMessageInput) (*sqs.ReceiveMessageOutput, error) {
		if n == 1 {
			return &sqs.ReceiveMessageOutput{Messages: []types.Message{m}}, nil
		}
		cancel()
		return &sqs.ReceiveMessageOutput{}, nil
	}}
	var seen string
	pollRequests(ctx, PollDeps{Client: f, RequestURL: "u", Concurrency: 1, PollWaitSeconds: 1, VisibilitySeconds: 65,
		Backoff: time.Millisecond, Heartbeat: func() {},
		Handle: func(c context.Context, _, _ string) error {
			seen = trace.SpanContextFromContext(c).TraceID().String()
			return nil
		}})
	if seen != tid {
		t.Fatalf("trace %s", seen)
	}
	want := []string{"traceparent", "tracestate"}
	if got := f.inputs[0].MessageAttributeNames; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("attr names %v", got)
	}
}
