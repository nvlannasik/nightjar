package worker

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"

	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

// Ported from src/message.test.ts.
func TestParseLLMRequest(t *testing.T) {
	req, id, err := ParseLLMRequest(`{"requestId":"abc","messages":[],"tools":[],"systemPrompt":"hi"}`)
	if err != nil || id != "abc" || req.RequestID != "abc" || req.SystemPrompt != "hi" {
		t.Fatalf("well-formed: %+v %q %v", req, id, err)
	}
	for _, b := range []string{"{not json", "", `{"messages":[]}`, `{"requestId":""}`, `{"requestId":123}`, "42", "null", `"a string"`} {
		if _, id, err := ParseLLMRequest(b); err == nil || id != "" {
			t.Errorf("%q: want poison, got id=%q err=%v", b, id, err)
		}
	}
	// a bad payload with a requestId is NOT poison: the agent gets an error reply keyed by it
	if r, id, err := ParseLLMRequest(`{"requestId":"xyz"}`); err != nil || id != "xyz" || r.RequestID != "xyz" {
		t.Errorf("bare requestId: %+v %q %v", r, id, err)
	}
	if _, id, err := ParseLLMRequest(`{"requestId":"xyz","messages":"nope"}`); err == nil || id != "xyz" {
		t.Errorf("bad payload: id=%q err=%v", id, err)
	}
}

func TestPoisonGoesToDLQAndIsDeleted(t *testing.T) {
	for _, b := range []string{"{not json", `{"messages":[]}`} {
		f := newFake()
		f.enqueue(reqURL, msg(b, "rh1", 1))
		var called atomic.Bool
		cancel, done := start(t, f, llmFn(func(ctx context.Context, r sqsllm.Request) sqsllm.Response { called.Store(true); return okLLM(ctx, r) }), nil)
		waitFor(t, "poison deleted", func() bool { return len(f.deletes()) > 0 && has(f.callList(), "delete:") })
		cancel()
		<-done
		dlq := f.sentTo(dlqURL)
		if len(dlq) != 1 || *dlq[0].MessageBody != b {
			t.Fatalf("%q: dlq=%v", b, dlq)
		}
		g, d := aws.ToString(dlq[0].MessageGroupId), aws.ToString(dlq[0].MessageDeduplicationId)
		if g != d || !strings.HasPrefix(g, "malformed-") {
			t.Errorf("synthetic id: %q %q", g, d)
		}
		if len(f.sentTo(respURL)) != 0 || called.Load() {
			t.Errorf("poison must neither reach the LLM nor the response queue")
		}
		calls := f.callList()
		if !has(calls, "send:"+dlqURL) || calls[len(calls)-1] != "delete:"+reqURL+":rh1" {
			t.Errorf("order: %v", calls)
		}
	}
}

func TestRedriveAfterMaxReceives(t *testing.T) {
	for _, tc := range []struct {
		receives int
		redrive  bool
	}{{3, true}, {1, false}} {
		f := newFake()
		f.failSend = func(in *sqs.SendMessageInput) error {
			if *in.QueueUrl == respURL {
				return errors.New("sqs down")
			}
			return nil
		}
		f.enqueue(reqURL, msg(body("r1"), "rh1", tc.receives))
		cancel, done := start(t, f, llmFn(okLLM), nil)
		waitFor(t, "reply attempted", func() bool { return has(f.callList(), "send:"+respURL) })
		if tc.redrive {
			waitFor(t, "dlq + delete", func() bool { return has(f.callList(), "delete:") })
		}
		cancel()
		<-done
		dlq := f.sentTo(dlqURL)
		if tc.redrive {
			if len(dlq) != 1 || aws.ToString(dlq[0].MessageDeduplicationId) != "dlq-r1" || aws.ToString(dlq[0].MessageGroupId) != "r1" || len(f.deletes()) != 1 {
				t.Errorf("receives=%d: dlq=%v deleted=%v", tc.receives, dlq, f.deletes())
			}
		} else if len(dlq) != 0 || len(f.deletes()) != 0 {
			t.Errorf("receives=%d: must stay for redelivery: dlq=%v deleted=%v", tc.receives, dlq, f.deletes())
		}
	}
}

func TestLLMErrorIsDLQedRepliedThenDeleted(t *testing.T) {
	f := newFake()
	f.enqueue(reqURL, msg(body("r1"), "rh1", 1))
	cancel, done := start(t, f, llmFn(func(_ context.Context, r sqsllm.Request) sqsllm.Response {
		return sqsllm.Response{RequestID: r.RequestID, Error: "backend 500 <boom>"}
	}), nil)
	waitFor(t, "deleted", func() bool { return len(f.deletes()) == 1 })
	cancel()
	<-done
	var order []string
	for _, c := range f.callList() {
		if strings.HasPrefix(c, "send:") || strings.HasPrefix(c, "delete:") {
			order = append(order, c)
		}
	}
	want := []string{"send:" + dlqURL + ":r1/dlq-r1", "send:" + respURL + ":r1/r1", "delete:" + reqURL + ":rh1"}
	if strings.Join(order, "|") != strings.Join(want, "|") {
		t.Fatalf("order %v want %v", order, want)
	}
	if got := *f.sentTo(respURL)[0].MessageBody; got != `{"requestId":"r1","error":"backend 500 <boom>"}` {
		t.Errorf("reply: %s", got)
	}
}

func TestReplyFIFOParams(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	prevTP := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
		otel.SetTracerProvider(prevTP)
		_ = tp.Shutdown(context.Background())
	})
	f := newFake()
	m := msg(body("r1"), "rh1", 1)
	const tp0 = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	m.MessageAttributes = map[string]sqstypes.MessageAttributeValue{"traceparent": {DataType: aws.String("String"), StringValue: aws.String(tp0)}}
	f.enqueue(reqURL, m)
	cancel, done := start(t, f, llmFn(okLLM), nil)
	waitFor(t, "deleted", func() bool { return len(f.deletes()) == 1 })
	cancel()
	<-done
	r := f.sentTo(respURL)
	if len(r) != 1 || aws.ToString(r[0].MessageGroupId) != "r1" || aws.ToString(r[0].MessageDeduplicationId) != "r1" {
		t.Fatalf("reply: %+v", r)
	}
	if v, ok := r[0].MessageAttributes["traceparent"]; !ok || !strings.Contains(*v.StringValue, "4bf92f3577b34da6a3ce929d0e0e4736") {
		t.Errorf("traceparent: %+v", r[0].MessageAttributes)
	}
	calls := f.callList()
	if calls[len(calls)-1] != "delete:"+reqURL+":rh1" {
		t.Errorf("delete after publish: %v", calls)
	}
}

func TestGitOpsRoutedAndMalformedDropped(t *testing.T) {
	f := newFake()
	f.enqueue(gitURL,
		msg(`{"requestId":"g1","op":"history","helmRelease":{"name":"a","namespace":"b"},"since":"2026-01-01T00:00:00Z"}`, "g-ok", 1),
		msg(`{"not":"valid"}`, "g-bad", 1))
	var got atomic.Value
	cancel, done := start(t, f, nil, gitFn(func(_ context.Context, r sqsgitops.Request) sqsgitops.Reply {
		got.Store(r.RequestID)
		return sqsgitops.Reply{RequestID: r.RequestID, Error: "x<y"}
	}))
	waitFor(t, "both deleted", func() bool { return len(f.deletes()) == 2 })
	cancel()
	<-done
	if got.Load() != "g1" {
		t.Fatalf("handler saw %v", got.Load())
	}
	r := f.sentTo(respURL)
	if len(r) != 1 || *r[0].MessageBody != `{"requestId":"g1","error":"x<y"}` || aws.ToString(r[0].MessageGroupId) != "g1" {
		t.Errorf("reply: %+v", r)
	}
	if len(f.sentTo(dlqURL)) != 0 {
		t.Errorf("a malformed gitops message is dropped, not dead-lettered (TS)")
	}
	for _, c := range f.callList() {
		if strings.Contains(c, "llm-request") {
			t.Errorf("LLM-less run touched %s", c)
		}
	}
}

func TestRedrivePolicyEnsuredBestEffort(t *testing.T) {
	f := newFake()
	cancel, done := start(t, f, llmFn(okLLM), nil)
	waitFor(t, "polling", func() bool { return len(f.receives()) > 0 })
	cancel()
	<-done
	var redrive, vis bool
	for _, a := range f.attrs() {
		if *a.QueueUrl == reqURL && a.Attributes["RedrivePolicy"] == `{"deadLetterTargetArn":"arn:dlq","maxReceiveCount":3}` {
			redrive = true
		}
		if *a.QueueUrl == reqURL && a.Attributes["VisibilityTimeout"] == "300" {
			vis = true
		}
	}
	if !redrive || !vis {
		t.Errorf("redrive=%v visibility=%v attrs=%+v", redrive, vis, f.attrs())
	}
}

const gitBody = `{"requestId":"g1","op":"history","helmRelease":{"name":"a","namespace":"b"},"since":"2026-01-01T00:00:00Z"}`

func failResponses(f *fakeSQS) {
	f.failSend = func(in *sqs.SendMessageInput) error {
		if *in.QueueUrl == respURL {
			return errors.New("too big")
		}
		return nil
	}
}

func TestGitOpsReplyFailureNeverLoops(t *testing.T) {
	for _, tc := range []struct {
		receives int
		deleted  bool
	}{{99, true}, {1, false}} {
		f := newFake()
		failResponses(f)
		f.enqueue(gitURL, msg(gitBody, "g1", tc.receives))
		cancel, done := start(t, f, nil, gitFn(func(_ context.Context, r sqsgitops.Request) sqsgitops.Reply {
			return sqsgitops.Reply{RequestID: r.RequestID}
		}))
		waitFor(t, "reply attempted", func() bool { return has(f.callList(), "send:"+respURL) })
		if tc.deleted {
			waitFor(t, "deleted", func() bool { return len(f.deletes()) == 1 })
		}
		cancel()
		<-done
		if got := len(f.deletes()) == 1; got != tc.deleted {
			t.Errorf("receives=%d: deleted=%v want %v", tc.receives, got, tc.deleted)
		}
	}
}

func TestGitOpsPanicBecomesErrorReply(t *testing.T) {
	f := newFake()
	f.enqueue(gitURL, msg(gitBody, "g1", 1))
	cancel, done := start(t, f, nil, gitFn(func(context.Context, sqsgitops.Request) sqsgitops.Reply { panic("boom") }))
	waitFor(t, "deleted", func() bool { return len(f.deletes()) == 1 })
	cancel()
	<-done
	r := f.sentTo(respURL)
	if len(r) != 1 || !strings.Contains(*r[0].MessageBody, `"requestId":"g1"`) || !strings.Contains(*r[0].MessageBody, "boom") {
		t.Errorf("reply: %+v", r)
	}
}

func TestPanickingLLMStopsExtender(t *testing.T) {
	f := newFake()
	f.enqueue(reqURL, msg(body("r1"), "rh1", 1))
	ctx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	c := &consumer{cfg: testCfg(), sqs: f, extendEvery: 5 * time.Millisecond, backoff: time.Millisecond,
		llm: llmFn(func(context.Context, sqsllm.Request) sqsllm.Response {
			time.Sleep(30 * time.Millisecond)
			panic("boom")
		})}
	done := make(chan error, 1)
	go func() { done <- c.run(ctx) }()
	waitFor(t, "extensions", func() bool { return f.vis() >= 2 })
	time.Sleep(60 * time.Millisecond) // the panic has happened by now
	settled := f.vis()
	time.Sleep(60 * time.Millisecond)
	if f.vis() != settled {
		t.Errorf("extender leaked after a panic: %d -> %d", settled, f.vis())
	}
	cancelRun()
	<-done
}
