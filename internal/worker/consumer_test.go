package worker

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
)

func TestVisibilityExtendedWhileRunning(t *testing.T) {
	f := newFake()
	f.enqueue(reqURL, msg(body("r1"), "rh1", 1))
	release := make(chan struct{})
	ctx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	c := &consumer{cfg: testCfg(), sqs: f, extendEvery: 10 * time.Millisecond, backoff: time.Millisecond,
		llm: llmFn(func(ctx context.Context, r sqsllm.Request) sqsllm.Response { <-release; return okLLM(ctx, r) })}
	done := make(chan error, 1)
	go func() { done <- c.run(ctx) }()
	waitFor(t, "3 extensions while blocked", func() bool { return f.vis() >= 3 })
	close(release)
	waitFor(t, "deleted", func() bool { return len(f.deletes()) == 1 })
	settled := f.vis()
	time.Sleep(60 * time.Millisecond)
	if f.vis() != settled {
		t.Errorf("extender kept running after the reply: %d -> %d", settled, f.vis())
	}
	cancelRun()
	<-done
	if !has(f.callList(), fmt.Sprintf("vis:%s:%d", reqURL, 120)) {
		t.Errorf("extension is 120s: %v", f.callList())
	}
}

func TestConcurrencyCapAndDrain(t *testing.T) {
	f := newFake()
	cfg := testCfg()
	cfg.MaxConcurrency = 2
	for i := 0; i < 5; i++ {
		f.enqueue(reqURL, msg(body(fmt.Sprint("r", i)), fmt.Sprint("rh", i), 1))
	}
	var cur, peak atomic.Int32
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	c := &consumer{cfg: cfg, sqs: f, extendEvery: time.Hour, backoff: time.Millisecond,
		llm: llmFn(func(ctx context.Context, r sqsllm.Request) sqsllm.Response {
			n := cur.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			<-release
			cur.Add(-1)
			return okLLM(ctx, r)
		})}
	done := make(chan error, 1)
	go func() { done <- c.run(ctx) }()
	waitFor(t, "2 in flight", func() bool { return cur.Load() == 2 })
	time.Sleep(30 * time.Millisecond)
	if peak.Load() != 2 {
		t.Fatalf("peak %d, cap 2", peak.Load())
	}
	first := *f.receives()[0].QueueUrl
	max := f.receives()[0].MaxNumberOfMessages
	if first != reqURL || max != 2 {
		t.Errorf("first receive: %s max=%d, want min(5, free 2, 10)", first, max)
	}
	cancel() // shutdown with two in flight
	select {
	case <-done:
		t.Fatal("Run returned before its in-flight calls finished")
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	<-done
	// the two in flight were answered during the drain; nothing new was started
	if got := len(f.sentTo(respURL)); got != 2 || f.pending(reqURL) != 3 || peak.Load() != 2 {
		t.Errorf("replies after drain: %d pending=%d peak=%d", got, f.pending(reqURL), peak.Load())
	}
}

func TestReceiveRequestsTraceAttributesAndReceiveCount(t *testing.T) {
	f := newFake()
	cancel, done := start(t, f, llmFn(okLLM), nil)
	waitFor(t, "polling", func() bool { return len(f.receives()) > 0 })
	cancel()
	<-done
	in := f.receives()[0]
	if in.WaitTimeSeconds != 1 || len(in.MessageAttributeNames) != 2 ||
		len(in.MessageSystemAttributeNames) != 1 || in.MessageSystemAttributeNames[0] != types.MessageSystemAttributeNameApproximateReceiveCount {
		t.Errorf("receive input: %+v", in)
	}
}
