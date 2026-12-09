package backend

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	napi "github.com/nvlannasik/nightjar/pkg/aws"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

// fakeSQS answers each sent request by queueing the reply answer(queueURL, body) returns (nil = silence).
type fakeSQS struct {
	napi.SQSAPI
	mu      sync.Mutex
	answer  func(queue string, body map[string]any) any
	sent    []string
	queues  []string
	inbox   []types.Message
	sendErr error
}

func (f *fakeSQS) GetQueueUrl(_ context.Context, in *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("https://q/" + *in.QueueName)}, nil
}

func (f *fakeSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	f.sent = append(f.sent, *in.MessageBody)
	f.queues = append(f.queues, *in.QueueUrl)
	var body map[string]any
	_ = json.Unmarshal([]byte(*in.MessageBody), &body)
	if a := f.answer(*in.QueueUrl, body); a != nil {
		b, _ := json.Marshal(a)
		f.inbox = append(f.inbox, types.Message{Body: aws.String(string(b)), ReceiptHandle: aws.String(body["requestId"].(string)),
			Attributes: map[string]string{"ApproximateReceiveCount": "1"}})
	}
	return &sqs.SendMessageOutput{}, nil
}

func (f *fakeSQS) ReceiveMessage(c context.Context, _ *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	select {
	case <-c.Done():
		return nil, c.Err()
	case <-time.After(3 * time.Millisecond):
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := &sqs.ReceiveMessageOutput{Messages: f.inbox}
	f.inbox = nil
	return out, nil
}

func (f *fakeSQS) DeleteMessage(context.Context, *sqs.DeleteMessageInput, ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	return &sqs.DeleteMessageOutput{}, nil
}

func newPrivate(f *fakeSQS, id string, timeout time.Duration) (*Private, *sqsrpc.Dispatcher) {
	d := sqsrpc.NewDispatcher(f, "llm-response.fifo", sqsrpc.Options{PollWaitSeconds: 1, NewID: func() string { return id }})
	return NewPrivate(d, "llm-request.fifo", timeout, 4096), d
}

func tsMessages() ([]wire.Message, []wire.ToolDefinition) {
	var m []wire.Message
	var td []wire.ToolDefinition
	_ = json.Unmarshal([]byte(`[{"role":"user","content":"investigate"},{"role":"assistant","content":[{"type":"text","text":"checking pods"},{"type":"tool_use","id":"call_1","name":"k8s_list_pods","input":{"namespace":"sarang-tani"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"no pods"}]}]`), &m)
	_ = json.Unmarshal([]byte(`[{"name":"k8s_list_pods","description":"list pods","inputSchema":{"type":"object","properties":{}}}]`), &td)
	return m, td
}

func silent(string, map[string]any) any { return nil }

// Golden = the body the TS SQSLLMClient sent for the same inputs (scratch tsx, requestId normalised).
func TestPrivateRequestBodyEqualsTS(t *testing.T) {
	f := &fakeSQS{answer: func(_ string, b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{"content": []any{}, "stopReason": "end_turn"}}
	}}
	p, d := newPrivate(f, "req-1", time.Second)
	defer d.Shutdown()
	m, td := tsMessages()
	if _, err := p.Chat(logger.WithCorrelationID(context.Background(), "1791903072.183579"), m, td, "hi"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Chat(context.Background(), m[:1], nil, "hi"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Chat(context.Background(), []wire.Message{{Role: "user", Content: wire.Content{Text: "a>b && c<d"}}}, nil, "hi"); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"private_body_trace.json", "private_body_notrace.json", "private_body_html.json"} {
		want, _ := os.ReadFile("testdata/" + name)
		if f.sent[i] != string(want) {
			t.Errorf("%s:\n got %s\nwant %s", name, f.sent[i], want)
		}
	}
	if f.queues[0] != "https://q/llm-request.fifo" {
		t.Errorf("queue %s", f.queues[0])
	}
}

func TestPrivateReturnsWorkerResponse(t *testing.T) {
	f := &fakeSQS{answer: func(_ string, b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": "ok"}}, "stopReason": "end_turn", "usage": map[string]any{"inputTokens": 3, "outputTokens": 4}}}
	}}
	p, d := newPrivate(f, "r", time.Second)
	defer d.Shutdown()
	r, err := p.Chat(context.Background(), tsMessages0(), nil, "s")
	if err != nil || r.StopReason != "end_turn" || r.Usage.OutputTokens != 4 || p.MaxTokens() != 4096 || p.Model() != "" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}

func tsMessages0() []wire.Message { m, _ := tsMessages(); return m[:1] }

func TestPrivateErrorTextsEqualTS(t *testing.T) {
	f := &fakeSQS{answer: func(_ string, b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "error": "model exploded"}
	}}
	p, d := newPrivate(f, "req-1", 240*time.Second)
	defer d.Shutdown()
	check := func(want string) {
		t.Helper()
		if _, err := p.Chat(context.Background(), tsMessages0(), nil, "s"); err == nil || err.Error() != want {
			t.Fatalf("err=%v want %q", err, want)
		}
	}
	check("LLM worker error: model exploded")
	f.answer = func(_ string, b map[string]any) any { return map[string]any{"requestId": b["requestId"]} }
	check("LLM worker returned an empty envelope for requestId=req-1")
	f.answer = silent
	p.timeout = 50 * time.Millisecond
	check("SQS LLM timeout after 50ms for requestId=req-1")
	p.timeout = 240 * time.Second
	if got := p.timeoutText(&sqsrpc.Error{Kind: sqsrpc.ErrTimeout, RequestID: "x", Timeout: p.timeout}); got != "SQS LLM timeout after 240000ms for requestId=x" {
		t.Fatal(got)
	}
	// a publish failure is the raw SQS error, as TS rejects with it
	f.sendErr = errors.New("AccessDenied")
	check("AccessDenied")
}

// Review focus 4: one dispatcher, two backends, each reply reaches the one that asked.
func TestTwoPrivateBackendsShareDispatcher(t *testing.T) {
	f := &fakeSQS{answer: func(q string, b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": "from " + strings.TrimPrefix(q, "https://q/")}}, "stopReason": "end_turn"}}
	}}
	d := sqsrpc.NewDispatcher(f, "llm-response.fifo", sqsrpc.Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	a, b := NewPrivate(d, "light.fifo", time.Second, 1), NewPrivate(d, "heavy.fifo", time.Second, 2)
	var wg sync.WaitGroup
	got := make([]string, 40)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := Backend(a)
			if i%2 == 1 {
				p = b
			}
			r, err := p.Chat(context.Background(), tsMessages0(), nil, "s")
			if err != nil {
				got[i] = err.Error()
				return
			}
			got[i] = r.Content[0].Text
		}()
	}
	wg.Wait()
	for i, g := range got {
		want := "from light.fifo"
		if i%2 == 1 {
			want = "from heavy.fifo"
		}
		if g != want {
			t.Fatalf("call %d got %q want %q", i, g, want)
		}
	}
}

func TestPrivateResponseWithoutContentIsEmptyArray(t *testing.T) {
	f := &fakeSQS{answer: func(_ string, b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{"stopReason": "end_turn"}}
	}}
	p, d := newPrivate(f, "r", time.Second)
	defer d.Shutdown()
	r, err := p.Chat(context.Background(), tsMessages0(), nil, "s")
	if b, _ := json.Marshal(r); err != nil || !strings.Contains(string(b), `"content":[]`) {
		t.Fatalf("%s %v", b, err)
	}
}
