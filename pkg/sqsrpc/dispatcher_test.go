package sqsrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel/trace"

	napi "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// fakeSQS answers each sent body (nil = stay silent) by queueing a reply for the next receive.
type fakeSQS struct {
	napi.SQSAPI
	mu       sync.Mutex
	answer   func(body map[string]any) any
	sent     []*sqs.SendMessageInput
	inbox    []types.Message
	deleted  []string
	released map[string]int32
	urls     int
	sendErr  error         // recorded, then returned
	sendWait time.Duration // simulated slow send
	recvCtxs []context.Context
}

func newFake(answer func(map[string]any) any) *fakeSQS {
	return &fakeSQS{answer: answer, released: map[string]int32{}}
}

func (f *fakeSQS) GetQueueUrl(_ context.Context, in *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	f.mu.Lock()
	f.urls++
	f.mu.Unlock()
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("https://q/" + *in.QueueName)}, nil
}

func (f *fakeSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	time.Sleep(f.sendWait)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, in)
	var body map[string]any
	_ = json.Unmarshal([]byte(*in.MessageBody), &body)
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	if a := f.answer(body); a != nil {
		f.push(a, fmt.Sprintf("rh-%d", len(f.sent)), "1")
	}
	return &sqs.SendMessageOutput{}, nil
}

func (f *fakeSQS) push(body any, rh, count string) {
	b, _ := json.Marshal(body)
	f.inbox = append(f.inbox, types.Message{Body: aws.String(string(b)), ReceiptHandle: aws.String(rh),
		Attributes: map[string]string{"ApproximateReceiveCount": count}})
}

func (f *fakeSQS) pushRaw(body, rh string) {
	f.mu.Lock()
	f.inbox = append(f.inbox, types.Message{Body: aws.String(body), ReceiptHandle: aws.String(rh)})
	f.mu.Unlock()
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, _ *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	f.recvCtxs = append(f.recvCtxs, ctx)
	f.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(3 * time.Millisecond):
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := min(len(f.inbox), 10)
	out := &sqs.ReceiveMessageOutput{Messages: f.inbox[:n:n]}
	f.inbox = f.inbox[n:]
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
	f.released[*in.ReceiptHandle] = in.VisibilityTimeout
	f.mu.Unlock()
	return &sqs.ChangeMessageVisibilityOutput{}, nil
}

func (f *fakeSQS) snapshot() (sent int, deleted []string, released map[string]int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel := map[string]int32{}
	for k, v := range f.released {
		rel[k] = v
	}
	return len(f.sent), append([]string(nil), f.deleted...), rel
}

func echo(content string) func(map[string]any) any {
	return func(b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{"content": content}}
	}
}

func body(id string) any { return map[string]any{"requestId": id, "op": "x"} }

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	for range 400 {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition never held")
}

func TestRequestRoutesReplyAndSendsFifoFields(t *testing.T) {
	f := newFake(echo("hi"))
	d := NewDispatcher(f, "resp.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	raw, err := d.Request(context.Background(), "req.fifo", body, 2*time.Second, "lab2")
	if err != nil || string(raw) != `{"content":"hi"}` {
		t.Fatalf("raw=%s err=%v", raw, err)
	}
	in := f.sent[0]
	var b map[string]any
	_ = json.Unmarshal([]byte(*in.MessageBody), &b)
	if *in.QueueUrl != "https://q/req.fifo" || *in.MessageGroupId != b["requestId"] || *in.MessageDeduplicationId != b["requestId"] {
		t.Fatalf("send = %+v", in)
	}
}

func TestErrorAndEmptyEnvelopeTexts(t *testing.T) {
	f := newFake(func(b map[string]any) any { return map[string]any{"requestId": b["requestId"], "error": "expired"} })
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	if _, err := d.Request(context.Background(), "q", body, time.Second, "lab2"); err == nil || err.Error() != "bridge lab2: expired" {
		t.Fatalf("err=%v", err)
	}
	f.answer = func(b map[string]any) any { return map[string]any{"requestId": b["requestId"]} }
	if _, err := d.Request(context.Background(), "q", body, time.Second, "lab2"); err == nil || err.Error() != "bridge lab2 returned an empty envelope" {
		t.Fatalf("err=%v", err)
	}
}

func TestTimeoutTextAndOneSend(t *testing.T) {
	f := newFake(func(map[string]any) any { return nil })
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	_, err := d.Request(context.Background(), "q", body, 50*time.Millisecond, "lab2")
	if err == nil || err.Error() != "bridge lab2 did not answer within 0.05s" {
		t.Fatalf("err=%v", err)
	}
	if n, _, _ := f.snapshot(); n != 1 {
		t.Fatalf("sends=%d, a retry would run a write twice", n)
	}
}

func TestLateReplyDropped(t *testing.T) {
	f := newFake(func(map[string]any) any { return nil })
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	_, _ = d.Request(context.Background(), "q", body, 20*time.Millisecond, "lab2")
	var first map[string]any
	_ = json.Unmarshal([]byte(*f.sent[0].MessageBody), &first)
	f.mu.Lock()
	f.push(map[string]any{"requestId": first["requestId"], "response": map[string]any{"content": "late"}}, "rh-late", "1")
	f.answer = echo("fresh")
	f.mu.Unlock()
	eventually(t, func() bool { _, del, _ := f.snapshot(); return contains(del, "rh-late") })
	if _, _, rel := f.snapshot(); len(rel) != 0 {
		t.Fatalf("late reply was released, not dropped: %v", rel)
	}
	raw, err := d.Request(context.Background(), "q", body, time.Second, "lab2")
	if err != nil || string(raw) != `{"content":"fresh"}` {
		t.Fatalf("a later waiter got %s / %v", raw, err)
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestOtherReplicasReplyReleasedWithTSVisibility(t *testing.T) {
	f := newFake(func(map[string]any) any { return nil })
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	go func() { _, _ = d.Request(context.Background(), "q", body, 300*time.Millisecond, "lab2") }()
	eventually(t, func() bool { n, _, _ := f.snapshot(); return n == 1 })
	f.mu.Lock()
	f.push(map[string]any{"requestId": "someone-else", "response": map[string]any{"content": "x"}}, "rh-a", "1")
	f.push(map[string]any{"requestId": "someone-else", "response": map[string]any{"content": "x"}}, "rh-b", "21")
	f.mu.Unlock()
	eventually(t, func() bool { _, _, rel := f.snapshot(); return len(rel) == 2 })
	_, del, rel := f.snapshot()
	if rel["rh-a"] != 0 || rel["rh-b"] != 60 || len(del) != 0 {
		t.Fatalf("released=%v deleted=%v", rel, del)
	}
}

func TestUnroutableBodyDeletedRestOfBatchStillRoutes(t *testing.T) {
	f := newFake(func(map[string]any) any { return nil })
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	res := make(chan string, 1)
	go func() {
		raw, _ := d.Request(context.Background(), "q", body, time.Second, "lab2")
		res <- string(raw)
	}()
	eventually(t, func() bool { n, _, _ := f.snapshot(); return n == 1 })
	var sent map[string]any
	_ = json.Unmarshal([]byte(*f.sent[0].MessageBody), &sent)
	f.pushRaw("not json "+strings.Repeat("x", 300), "rh-bad")
	f.pushRaw(`{"nope":1}`, "rh-noid")
	f.mu.Lock()
	f.push(map[string]any{"requestId": sent["requestId"], "response": map[string]any{"content": "ok"}}, "rh-ok", "1")
	f.mu.Unlock()
	if got := <-res; got != `{"content":"ok"}` {
		t.Fatalf("got %s", got)
	}
	_, del, _ := f.snapshot()
	if !contains(del, "rh-bad") || !contains(del, "rh-noid") || !contains(del, "rh-ok") {
		t.Fatalf("deleted=%v", del)
	}
}

func TestShutdownFailsPendingAndStopsLoop(t *testing.T) {
	f := newFake(func(map[string]any) any { return nil })
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	errc := make(chan error, 1)
	go func() { _, err := d.Request(context.Background(), "q", body, 10*time.Second, "lab2"); errc <- err }()
	eventually(t, func() bool { n, _, _ := f.snapshot(); return n == 1 })
	d.Shutdown()
	if err := <-errc; err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("err=%v", err)
	}
	d.Shutdown() // twice is fine
	select {
	case <-d.done:
	default:
		t.Fatal("receive loop still running after Shutdown")
	}
}

func TestConcurrentRequestsRouteToTheirOwnWaiters(t *testing.T) {
	f := newFake(func(b map[string]any) any {
		return map[string]any{"requestId": b["requestId"], "response": map[string]any{"content": b["n"]}}
	})
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mk := func(id string) any { return map[string]any{"requestId": id, "n": i} }
			raw, err := d.Request(context.Background(), "q", mk, 5*time.Second, "lab2")
			if want := fmt.Sprintf(`{"content":%d}`, i); err != nil || string(raw) != want {
				t.Errorf("i=%d raw=%s err=%v", i, raw, err)
			}
		}()
	}
	wg.Wait()
}

func TestRequestURLCachedAndFailedLookupRetried(t *testing.T) {
	f := newFake(echo("x"))
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	for range 3 {
		if _, err := d.Request(context.Background(), "q", body, time.Second, "l"); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	n := f.urls
	f.mu.Unlock()
	if n != 2 { // the response queue once, the request queue once
		t.Fatalf("GetQueueUrl calls = %d, want 2", n)
	}
}

func TestLoopBelongsToNoTrace(t *testing.T) {
	f := newFake(echo("x"))
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(logger.WithCorrelationID(context.Background(), "thread-A"), sc)
	if _, err := d.Request(ctx, "q", body, time.Second, "l"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.recvCtxs) == 0 {
		t.Fatal("no poll ran")
	}
	for _, c := range f.recvCtxs {
		if logger.CorrelationID(c) != "" || trace.SpanContextFromContext(c).IsValid() {
			t.Fatal("a poll inherited the starting caller's correlation/trace")
		}
	}
}

func TestFailedSendKeepsTombstone(t *testing.T) {
	f := newFake(func(map[string]any) any { return nil })
	f.sendErr = errors.New("boom")
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	if _, err := d.Request(context.Background(), "q", body, time.Second, "l"); err == nil {
		t.Fatal("want send error")
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(*f.sent[0].MessageBody), &sent)
	f.mu.Lock()
	f.push(map[string]any{"requestId": sent["requestId"], "response": map[string]any{"content": "x"}}, "rh-orphan", "1")
	f.mu.Unlock()
	eventually(t, func() bool { _, del, _ := f.snapshot(); return contains(del, "rh-orphan") })
	if _, _, rel := f.snapshot(); len(rel) != 0 {
		t.Fatalf("orphan reply released: %v", rel)
	}
}

func TestCancelledCallerStillSendsAndTombstones(t *testing.T) {
	f := newFake(func(map[string]any) any { return nil })
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := d.Request(ctx, "q", body, time.Second, "l")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if n, _, _ := f.snapshot(); n != 1 {
		t.Fatalf("sends=%d: the send must not be cut by the caller's ctx", n)
	}
}

func TestTimeoutClockStartsBeforeSend(t *testing.T) {
	f := newFake(func(map[string]any) any { return nil })
	f.sendWait = 100 * time.Millisecond
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	start := time.Now()
	_, _ = d.Request(context.Background(), "q", body, 60*time.Millisecond, "l")
	if el := time.Since(start); el > 140*time.Millisecond {
		t.Fatalf("took %v: the wait outran the deadline the body carries", el)
	}
}

func TestReplyBeatsTimerWhenBothReady(t *testing.T) {
	d := NewDispatcher(newFake(nil), "r.fifo", Options{})
	w := &waiter{label: "l", ch: make(chan reply, 1)}
	if err := d.register("id", w, time.Second); err != nil {
		t.Fatal(err)
	}
	d.deliver(&envelope{RequestID: "id", Response: json.RawMessage(`{"content":"ok"}`)}, w)
	timer := time.NewTimer(0)
	time.Sleep(5 * time.Millisecond) // the timer has fired too
	raw, err := d.wait(context.Background(), "id", w, timer, time.Second)
	if err != nil || string(raw) != `{"content":"ok"}` {
		t.Fatalf("raw=%s err=%v: an answered write was reported as timed out", raw, err)
	}
}
