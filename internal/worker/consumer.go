// Package worker is the llm-worker's SQS side: it long-polls the LLM request queue and (when a
// GitOps handler is given) the GitOps queue, and answers on the shared FIFO response queue.
package worker

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel/codes"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
	"github.com/nvlannasik/nightjar/internal/gitops"
	"github.com/nvlannasik/nightjar/internal/worker/llm"
	nj "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// SQSConfig is the SQS_* part of the worker's environment (src/config.ts). The queue fields are names.
type SQSConfig struct {
	Region, RequestQueue, ResponseQueue, DLQ, GitOpsQueue                                   string
	GitOpsRepo, GitHubAPIURL                                                                string
	MaxConcurrency, MaxMessages, MaxReceiveCount, PollWaitSeconds, VisibilityTimeoutSeconds int
}

type llmHandler interface {
	Handle(ctx context.Context, req sqsllm.Request) sqsllm.Response
}

type gitopsHandler interface {
	Handle(ctx context.Context, req sqsgitops.Request) sqsgitops.Reply
}

type queueURLs struct{ request, response, dlq, gitops string }

type consumer struct {
	cfg         SQSConfig
	sqs         nj.SQSAPI
	llm         llmHandler    // nil: the LLM queue is not polled
	gh          gitopsHandler // nil: the GitOps queue is not polled
	urls        queueURLs
	extendEvery time.Duration // visibility renewal period
	backoff     time.Duration // wait after a failed receive
}

// Run resolves the queues, polls them until ctx ends, then waits for the in-flight messages to be
// answered. A nil llm or gitops means that queue is not polled.
func Run(ctx context.Context, cfg SQSConfig, client nj.SQSAPI, bridge *llm.Bridge, gh *gitops.Handler) error {
	c := &consumer{cfg: cfg, sqs: client, extendEvery: visibilityEvery, backoff: 5 * time.Second}
	if bridge != nil {
		c.llm = bridge
	}
	if gh != nil {
		c.gh = gh
	}
	return c.run(ctx)
}

func (c *consumer) run(ctx context.Context) error {
	if c.llm == nil && c.gh == nil {
		return errors.New("worker: neither the LLM bridge nor the GitOps handler is configured")
	}
	if err := c.resolve(ctx); err != nil {
		return err
	}
	log := logger.FromContext(ctx)
	var wg sync.WaitGroup
	loop := func(url, label, span string, handle func(context.Context, types.Message) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.poll(ctx, url, label, span, handle)
		}()
	}
	if c.llm != nil {
		loop(c.urls.request, c.cfg.RequestQueue, "llm request", c.processLLM)
	}
	if c.gh != nil {
		loop(c.urls.gitops, c.cfg.GitOpsQueue, "gitops request", c.processGitOps)
	}
	wg.Wait()
	log.Info("Worker stopped")
	return nil
}

// queue resolves one queue and, when visibility is given, sets it on the queue like resolveQueueUrl.
func (c *consumer) queue(ctx context.Context, name string, visibility bool) (string, error) {
	url, err := nj.ResolveQueueURL(ctx, c.sqs, name, "")
	if err != nil || !visibility || c.cfg.VisibilityTimeoutSeconds <= 0 {
		return url, err
	}
	_, err = c.sqs.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{QueueUrl: aws.String(url),
		Attributes: map[string]string{"VisibilityTimeout": strconv.Itoa(c.cfg.VisibilityTimeoutSeconds)}})
	if err != nil {
		return "", fmt.Errorf("set visibility timeout on %q: %w", name, err)
	}
	return url, nil
}

func (c *consumer) resolve(ctx context.Context) (err error) {
	log := logger.FromContext(ctx)
	log.Info("Resolving queue URLs...")
	if c.urls.response, err = c.queue(ctx, c.cfg.ResponseQueue, false); err != nil {
		return err
	}
	if c.llm != nil {
		if c.urls.request, err = c.queue(ctx, c.cfg.RequestQueue, true); err != nil {
			return err
		}
		if c.urls.dlq, err = c.queue(ctx, c.cfg.DLQ, false); err != nil {
			return err
		}
		log.Info("Request:  " + c.urls.request)
		log.Info("Response: " + c.urls.response)
		log.Info("DLQ:      " + c.urls.dlq)
		// Best-effort backstop: a missing Get/SetQueueAttributes permission must not crash-loop the worker.
		if err := c.ensureRedrivePolicy(ctx); err != nil {
			log.Warn("Could not set RedrivePolicy (continuing without it): " + err.Error())
		} else {
			log.Info(fmt.Sprintf("RedrivePolicy: request → DLQ after %d receives", c.cfg.MaxReceiveCount))
		}
	}
	if c.gh != nil {
		if c.urls.gitops, err = c.queue(ctx, c.cfg.GitOpsQueue, true); err != nil {
			return err
		}
		log.Info(fmt.Sprintf("GitOps PR-flow enabled — repo %s via %s", c.cfg.GitOpsRepo, c.cfg.GitHubAPIURL))
	}
	return nil
}

// poll long-polls one queue until ctx ends, then drains. In-flight handlers run on a context that
// outlives ctx, so a reply already owed is still sent during shutdown.
func (c *consumer) poll(ctx context.Context, url, label, span string, handle func(context.Context, types.Message) error) {
	log := logger.FromContext(ctx)
	log.Info(fmt.Sprintf("Polling %s (max concurrency %d)", label, c.cfg.MaxConcurrency))
	sem := make(chan struct{}, c.cfg.MaxConcurrency)
	var wg sync.WaitGroup
	for ctx.Err() == nil {
		free := c.cfg.MaxConcurrency - len(sem)
		if free <= 0 { // wait for any one slot, then re-check
			select {
			case sem <- struct{}{}:
				<-sem
			case <-ctx.Done():
			}
			continue
		}
		out, err := c.sqs.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl:            aws.String(url),
			MaxNumberOfMessages: int32(min(c.cfg.MaxMessages, free, 10)), // SQS hard cap is 10
			WaitTimeSeconds:     int32(c.cfg.PollWaitSeconds),
			// the sender's trace context rides as message attributes, never the body
			MessageAttributeNames:       []string{"traceparent", "tracestate"},
			MessageSystemAttributeNames: []types.MessageSystemAttributeName{types.MessageSystemAttributeNameApproximateReceiveCount},
		})
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			log.Error(fmt.Sprintf("[%s] poll error — retrying in %s: %v", label, c.backoff, err))
			select {
			case <-time.After(c.backoff):
			case <-ctx.Done():
			}
			continue
		}
		for _, m := range out.Messages {
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-sem; wg.Done() }()
				c.handle(context.WithoutCancel(ctx), label, span, m, handle)
			}()
		}
	}
	if n := len(sem); n > 0 {
		log.Info(fmt.Sprintf("Draining %d in-flight %s message(s) before shutdown...", n, label))
	}
	wg.Wait()
}

func (c *consumer) handle(ctx context.Context, label, span string, m types.Message, h func(context.Context, types.Message) error) {
	ctx, sp := telemetry.StartSQSConsumer(ctx, span, m.MessageAttributes)
	defer sp.End()
	defer func() {
		if r := recover(); r != nil {
			sp.SetStatus(codes.Error, "")
			logger.FromContext(ctx).Error(fmt.Sprintf("[%s] handler failed (message will redeliver): %v", label, r))
		}
	}()
	if err := h(ctx, m); err != nil {
		sp.SetStatus(codes.Error, "") // no text: an error can quote what it read
		logger.FromContext(ctx).Error(fmt.Sprintf("[%s] handler failed (message will redeliver): %v", label, err))
	}
}
