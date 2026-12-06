package worker

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
)

// fakeSQS records every call in order. All state is behind mu (the suite runs under -race).
type fakeSQS struct {
	mu       sync.Mutex
	calls    []string
	sent     []*sqs.SendMessageInput
	deleted  []string
	recvIn   []*sqs.ReceiveMessageInput
	setAttrs []*sqs.SetQueueAttributesInput
	visCalls int
	queues   map[string][]types.Message // by queue URL; popped by ReceiveMessage
	failSend func(in *sqs.SendMessageInput) error
}

func newFake() *fakeSQS { return &fakeSQS{queues: map[string][]types.Message{}} }

func (f *fakeSQS) rec(s string) { f.calls = append(f.calls, s) }

func (f *fakeSQS) enqueue(url string, m ...types.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queues[url] = append(f.queues[url], m...)
}

func (f *fakeSQS) GetQueueUrl(_ context.Context, in *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec("geturl:" + *in.QueueName)
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("q://" + *in.QueueName)}, nil
}

func (*fakeSQS) CreateQueue(context.Context, *sqs.CreateQueueInput, ...func(*sqs.Options)) (*sqs.CreateQueueOutput, error) {
	return nil, fmt.Errorf("unexpected create")
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	f.recvIn = append(f.recvIn, in)
	q := f.queues[*in.QueueUrl]
	n := min(len(q), int(in.MaxNumberOfMessages))
	out := q[:n]
	f.queues[*in.QueueUrl] = q[n:]
	f.mu.Unlock()
	if n == 0 {
		select {
		case <-time.After(2 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &sqs.ReceiveMessageOutput{Messages: out}, nil
}

func (f *fakeSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec(fmt.Sprintf("send:%s:%s/%s", *in.QueueUrl, aws.ToString(in.MessageGroupId), aws.ToString(in.MessageDeduplicationId)))
	if f.failSend != nil {
		if err := f.failSend(in); err != nil {
			return nil, err
		}
	}
	f.sent = append(f.sent, in)
	return &sqs.SendMessageOutput{}, nil
}

func (f *fakeSQS) DeleteMessage(_ context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec("delete:" + *in.QueueUrl + ":" + *in.ReceiptHandle)
	f.deleted = append(f.deleted, *in.ReceiptHandle)
	return &sqs.DeleteMessageOutput{}, nil
}

func (f *fakeSQS) ChangeMessageVisibility(_ context.Context, in *sqs.ChangeMessageVisibilityInput, _ ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.visCalls++
	f.rec(fmt.Sprintf("vis:%s:%d", *in.QueueUrl, in.VisibilityTimeout))
	return &sqs.ChangeMessageVisibilityOutput{}, nil
}

func (f *fakeSQS) GetQueueAttributes(context.Context, *sqs.GetQueueAttributesInput, ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error) {
	return &sqs.GetQueueAttributesOutput{Attributes: map[string]string{"QueueArn": "arn:dlq"}}, nil
}

func (f *fakeSQS) SetQueueAttributes(_ context.Context, in *sqs.SetQueueAttributesInput, _ ...func(*sqs.Options)) (*sqs.SetQueueAttributesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setAttrs = append(f.setAttrs, in)
	return &sqs.SetQueueAttributesOutput{}, nil
}

func (f *fakeSQS) sentTo(url string) []*sqs.SendMessageInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*sqs.SendMessageInput
	for _, s := range f.sent {
		if *s.QueueUrl == url {
			out = append(out, s)
		}
	}
	return out
}

func (f *fakeSQS) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeSQS) vis() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.visCalls
}

const (
	reqURL  = "q://llm-request.fifo"
	respURL = "q://llm-response.fifo"
	dlqURL  = "q://llm-request-dlq.fifo"
	gitURL  = "q://gitops-request.fifo"
)

func testCfg() SQSConfig {
	return SQSConfig{
		RequestQueue: "llm-request.fifo", ResponseQueue: "llm-response.fifo", DLQ: "llm-request-dlq.fifo",
		GitOpsQueue: "gitops-request.fifo", MaxConcurrency: 4, MaxMessages: 5, MaxReceiveCount: 3,
		PollWaitSeconds: 1, VisibilityTimeoutSeconds: 300,
	}
}

func msg(body, rh string, receives int) types.Message {
	return types.Message{Body: aws.String(body), ReceiptHandle: aws.String(rh),
		Attributes: map[string]string{"ApproximateReceiveCount": fmt.Sprint(receives)}}
}

func body(id string) string {
	return `{"requestId":"` + id + `","messages":[],"tools":[],"systemPrompt":"s"}`
}

type llmFn func(context.Context, sqsllm.Request) sqsllm.Response

func (f llmFn) Handle(ctx context.Context, r sqsllm.Request) sqsllm.Response { return f(ctx, r) }

type gitFn func(context.Context, sqsgitops.Request) sqsgitops.Reply

func (f gitFn) Handle(ctx context.Context, r sqsgitops.Request) sqsgitops.Reply { return f(ctx, r) }

func okLLM(_ context.Context, r sqsllm.Request) sqsllm.Response {
	return sqsllm.Response{RequestID: r.RequestID, Response: &sqsllm.LLMResponse{StopReason: "end_turn"}}
}

// start runs the worker until the returned stop func is called; stop waits for Run to return.
func start(t *testing.T, f *fakeSQS, llm llmHandler, gh gitopsHandler) (cancel func(), done chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c := &consumer{cfg: testCfg(), sqs: f, llm: llm, gh: gh, extendEvery: time.Hour, backoff: time.Millisecond}
	done = make(chan error, 1)
	go func() { done <- c.run(ctx) }()
	t.Cleanup(cancel)
	return cancel, done
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; calls=", what)
}

func has(calls []string, prefix string) bool {
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func (f *fakeSQS) deletes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

func (f *fakeSQS) receives() []*sqs.ReceiveMessageInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*sqs.ReceiveMessageInput(nil), f.recvIn...)
}

func (f *fakeSQS) attrs() []*sqs.SetQueueAttributesInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*sqs.SetQueueAttributesInput(nil), f.setAttrs...)
}

func (f *fakeSQS) pending(url string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queues[url])
}
