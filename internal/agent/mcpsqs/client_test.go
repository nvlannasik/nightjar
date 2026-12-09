package mcpsqs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	napi "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

type fakeSQS struct {
	napi.SQSAPI
	mu       sync.Mutex
	answer   func(body map[string]any) any
	sent     []*sqs.SendMessageInput
	inbox    []types.Message
	deleted  []string
	released []string
}

func (f *fakeSQS) GetQueueUrl(_ context.Context, in *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("https://q/" + *in.QueueName)}, nil
}

func (f *fakeSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, in)
	var body map[string]any
	_ = json.Unmarshal([]byte(*in.MessageBody), &body)
	if f.answer != nil {
		if a := f.answer(body); a != nil {
			f.pushLocked(a, fmt.Sprintf("rh-%d", len(f.sent)))
		}
	}
	return &sqs.SendMessageOutput{}, nil
}

func (f *fakeSQS) pushLocked(body any, rh string) {
	b, _ := json.Marshal(body)
	f.inbox = append(f.inbox, types.Message{Body: aws.String(string(b)), ReceiptHandle: aws.String(rh),
		Attributes: map[string]string{"ApproximateReceiveCount": "1"}})
}

func (f *fakeSQS) push(body any, rh string) {
	f.mu.Lock()
	f.pushLocked(body, rh)
	f.mu.Unlock()
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, _ *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(3 * time.Millisecond):
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := &sqs.ReceiveMessageOutput{Messages: f.inbox}
	f.inbox = nil
	return out, nil
}

func (f *fakeSQS) DeleteMessage(_ context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	f.mu.Lock()
	f.deleted = append(f.deleted, *in.ReceiptHandle)
	f.mu.Unlock()
	return &sqs.DeleteMessageOutput{}, nil
}

func (f *fakeSQS) ChangeMessageVisibility(_ context.Context, in *sqs.ChangeMessageVisibilityInput, _ ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error) {
	f.mu.Lock()
	f.released = append(f.released, *in.ReceiptHandle)
	f.mu.Unlock()
	return &sqs.ChangeMessageVisibilityOutput{}, nil
}

func (f *fakeSQS) sends() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) }

func (f *fakeSQS) body(i int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b map[string]any
	_ = json.Unmarshal([]byte(*f.sent[i].MessageBody), &b)
	return b
}

func setup(f *fakeSQS, o Options) (*Client, *sqsrpc.Dispatcher) {
	d := sqsrpc.NewDispatcher(f, "devops-mcp-response.fifo", sqsrpc.Options{PollWaitSeconds: 1})
	return NewClient(d, "lab2", "devops-mcp-lab2-request.fifo", o), d
}

func ok(content string, isErr bool) func(map[string]any) any {
	return func(b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{"content": content, "isError": isErr}}
	}
}

func TestCallToolOneSendContractShapeRoutedContent(t *testing.T) {
	f := &fakeSQS{answer: ok(`[{"name":"web-1"}]`, false)}
	c, d := setup(f, Options{CallTimeout: 2 * time.Second})
	defer d.Shutdown()
	before := time.Now().UnixMilli()
	out, err := c.CallTool(context.Background(), "k8s_list_pods", map[string]any{"namespace": "sample-apps"})
	if err != nil || out != `[{"name":"web-1"}]` {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if f.sends() != 1 || *f.sent[0].QueueUrl != "https://q/devops-mcp-lab2-request.fifo" {
		t.Fatalf("sent=%d", f.sends())
	}
	b := f.body(0)
	keys := make([]string, 0, len(b))
	for k := range b {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "args,deadline,op,requestId,tool" || b["op"] != "call_tool" {
		t.Fatalf("keys=%v", keys)
	}
	if b["deadline"].(float64) < float64(before+2000) {
		t.Fatalf("deadline %v < now+2s", b["deadline"])
	}
	if *f.sent[0].MessageGroupId != b["requestId"] || *f.sent[0].MessageDeduplicationId != b["requestId"] {
		t.Fatal("FIFO group/dedup must be the requestId")
	}
}

func TestBridgeClientNeverRetries(t *testing.T) {
	for name, answer := range map[string]func(map[string]any) any{
		"timed out": nil,
		"bridge error": func(b map[string]any) any {
			return map[string]any{"requestId": b["requestId"], "error": "expired"}
		},
		"empty envelope": func(b map[string]any) any { return map[string]any{"requestId": b["requestId"]} },
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSQS{answer: answer}
			c, d := setup(f, Options{CallTimeout: 50 * time.Millisecond})
			defer d.Shutdown()
			if _, err := c.CallTool(context.Background(), "k8s_restart_deployment", map[string]any{"name": "web"}); err == nil {
				t.Fatal("want an error")
			}
			if f.sends() != 1 {
				t.Fatalf("sends=%d: a retry is a second request, a write would run twice", f.sends())
			}
		})
	}
}

func TestTimeoutAndBridgeErrorTexts(t *testing.T) {
	f := &fakeSQS{}
	c, d := setup(f, Options{CallTimeout: 50 * time.Millisecond})
	defer d.Shutdown()
	if _, err := c.CallTool(context.Background(), "t", nil); err == nil || err.Error() != "bridge lab2 did not answer within 0.05s" {
		t.Fatalf("err=%v", err)
	}
	f.answer = func(b map[string]any) any { return map[string]any{"requestId": b["requestId"], "error": "expired"} }
	if _, err := c.CallTool(context.Background(), "t", nil); err == nil || err.Error() != "bridge lab2: expired" {
		t.Fatalf("err=%v", err)
	}
	f.answer = func(b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{"tools": []any{}}}
	}
	if _, err := c.CallTool(context.Background(), "t", nil); err == nil || err.Error() != "bridge lab2 answered call_tool without content" {
		t.Fatalf("err=%v", err)
	}
}

func TestIsErrorReturnsAsText(t *testing.T) {
	f := &fakeSQS{answer: ok("Error: pods is forbidden", true)}
	c, d := setup(f, Options{CallTimeout: 2 * time.Second})
	defer d.Shutdown()
	if out, err := c.CallTool(context.Background(), "k8s_list_pods", nil); err != nil || out != "Error: pods is forbidden" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestOtherReplicaReleasedLateReplyDeleted(t *testing.T) {
	f := &fakeSQS{}
	c, d := setup(f, Options{CallTimeout: 30 * time.Millisecond})
	defer d.Shutdown()
	if _, err := c.CallTool(context.Background(), "k8s_list_pods", nil); err == nil {
		t.Fatal("want timeout")
	}
	ours := f.body(0)["requestId"]
	f.push(map[string]any{"requestId": "someone-else", "response": map[string]any{"content": "x"}}, "rh-other")
	f.push(map[string]any{"requestId": ours, "response": map[string]any{"content": "late"}}, "rh-late")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		done := len(f.released) == 1 && len(f.deleted) == 1
		f.mu.Unlock()
		if done {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.released) != 1 || f.released[0] != "rh-other" || len(f.deleted) != 1 || f.deleted[0] != "rh-late" {
		t.Fatalf("released=%v deleted=%v", f.released, f.deleted)
	}
}

func TestConnectCachesToolsUnreachableDoesNotFail(t *testing.T) {
	tools := []any{map[string]any{"name": "k8s_list_pods", "description": "list", "inputSchema": map[string]any{}}}
	for i := 0; i < 4; i++ {
		tools = append(tools, map[string]any{"name": fmt.Sprintf("t%d", i), "description": "x", "inputSchema": map[string]any{}})
	}
	up := &fakeSQS{answer: func(b map[string]any) any {
		if b["op"] != "list_tools" {
			return nil
		}
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{"tools": tools}}
	}}
	c, d := setup(up, Options{ListTimeout: 2 * time.Second, Refresh: time.Minute})
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.ListTools(context.Background())
	if len(got) != 5 || got[0].Name != "k8s_list_pods" {
		t.Fatalf("tools=%v", got)
	}
	if cap(got) != len(got) { // spare capacity lets a caller's append write into our array
		t.Fatalf("len=%d cap=%d", len(got), cap(got))
	}
	_ = c.Close()
	d.Shutdown()

	down := &fakeSQS{}
	c2, d2 := setup(down, Options{ListTimeout: 30 * time.Millisecond, Refresh: time.Minute})
	defer d2.Shutdown()
	if err := c2.Connect(context.Background()); err != nil {
		t.Fatalf("Connect must never fail: %v", err)
	}
	if got, _ := c2.ListTools(context.Background()); len(got) != 0 {
		t.Fatalf("tools=%v", got)
	}
	if c2.Ping(context.Background()) != nil {
		t.Fatal("Ping must be nil")
	}
	_ = c2.Close()
}

func TestRefreshKeepsLastToolsWhenListFails(t *testing.T) {
	var mu sync.Mutex
	up := true
	f := &fakeSQS{answer: func(b map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		if !up {
			return nil
		}
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{"tools": []any{map[string]any{"name": "a", "description": "", "inputSchema": map[string]any{}}}}}
	}}
	c, d := setup(f, Options{ListTimeout: 30 * time.Millisecond, Refresh: 20 * time.Millisecond})
	defer d.Shutdown()
	_ = c.Connect(context.Background())
	mu.Lock()
	up = false
	mu.Unlock()
	time.Sleep(150 * time.Millisecond) // several failed refreshes
	_ = c.Close()
	if got, _ := c.ListTools(context.Background()); len(got) != 1 {
		t.Fatalf("tools=%v", got)
	}
}

func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../contracts/sqsmcp/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestRequestBodyEqualsTS(t *testing.T) {
	f := &fakeSQS{}
	ids := []string{"r-1", "r-2"}
	d := sqsrpc.NewDispatcher(f, "r.fifo", sqsrpc.Options{PollWaitSeconds: 1, NewID: func() string { id := ids[0]; ids = ids[1:]; return id }})
	defer d.Shutdown()
	now := func() time.Time { return time.UnixMilli(1760000000000) }
	c := NewClient(d, "lab2", "q.fifo", Options{CallTimeout: 30 * time.Second, ListTimeout: time.Second, Now: now})

	// The caller's ctx ends first so neither call waits out its timeout; the bodies are already sent.
	ctx, cancel := context.WithTimeout(logger.WithCorrelationID(context.Background(), "1791903072.183579"), 50*time.Millisecond)
	defer cancel()
	_, _ = c.CallTool(ctx, "k8s_list_pods", map[string]any{"namespace": "sample-apps"})
	lctx, lcancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer lcancel()
	_ = c.Connect(lctx)
	_ = c.Close()

	for i, want := range []string{"request_call_tool.json", "request_list_tools.json"} {
		f.mu.Lock()
		got := *f.sent[i].MessageBody
		f.mu.Unlock()
		if got != golden(t, want) {
			t.Fatalf("%s:\n got %s\nwant %s", want, got, golden(t, want))
		}
	}
}

func TestRefreshCarriesNoTraceFromTheStarter(t *testing.T) {
	f := &fakeSQS{}
	c, d := setup(f, Options{ListTimeout: 10 * time.Millisecond, Refresh: 20 * time.Millisecond})
	defer d.Shutdown()
	_ = c.Connect(logger.WithCorrelationID(context.Background(), "thread-A"))
	time.Sleep(150 * time.Millisecond)
	_ = c.Close()
	if f.sends() < 3 {
		t.Fatalf("sends=%d, want the initial list plus refreshes", f.sends())
	}
	for i := 1; i < f.sends(); i++ {
		if _, has := f.body(i)["traceId"]; has {
			t.Fatalf("refresh %d carried the starter's traceId", i)
		}
	}
}

func TestConnectAfterCloseRearmsRefresh(t *testing.T) {
	f := &fakeSQS{}
	c, d := setup(f, Options{ListTimeout: 10 * time.Millisecond, Refresh: 20 * time.Millisecond})
	defer d.Shutdown()
	_ = c.Connect(context.Background())
	_ = c.Close()
	n := f.sends()
	_ = c.Connect(context.Background())
	time.Sleep(100 * time.Millisecond)
	_ = c.Close()
	if f.sends() <= n+1 {
		t.Fatalf("sends %d -> %d: Connect after Close did nothing", n, f.sends())
	}
}

// JSON.stringify leaves < > & alone; encoding/json would send 6 bytes each and eat the SQS size ceiling.
func TestRequestBodyDoesNotEscapeHTML(t *testing.T) {
	f := &fakeSQS{}
	d := sqsrpc.NewDispatcher(f, "r.fifo", sqsrpc.Options{PollWaitSeconds: 1, NewID: func() string { return "r-1" }})
	defer d.Shutdown()
	c := NewClient(d, "lab2", "q.fifo", Options{CallTimeout: 30 * time.Second, ListTimeout: time.Second, Now: func() time.Time { return time.UnixMilli(1760000000000) }})
	ctx, cancel := context.WithTimeout(logger.WithCorrelationID(context.Background(), "1791903072.183579"), 50*time.Millisecond)
	defer cancel()
	_, _ = c.CallTool(ctx, "k8s_list_pods", map[string]any{"namespace": "a>b && c<d"})
	f.mu.Lock()
	got := *f.sent[0].MessageBody
	f.mu.Unlock()
	if want := golden(t, "request_call_tool_html.json"); got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}
