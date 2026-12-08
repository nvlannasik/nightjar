package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel/codes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	nj "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// PollDeps is what the receive loop needs; every rule per message lives in HandleMessage.
type PollDeps struct {
	Client            nj.SQSAPI
	RequestURL        string
	Concurrency       int
	PollWaitSeconds   int
	VisibilitySeconds int
	Backoff           time.Duration // wait after a failed receive
	Heartbeat         func()
	Handle            func(ctx context.Context, body, receiptHandle string) error
}

// pollRequests long-polls until ctx ends, then drains the in-flight handlers (which keep running
// on an uncancelled context: a write already deleted from the queue must finish).
func pollRequests(ctx context.Context, d PollDeps) {
	log := logger.FromContext(ctx)
	sem := make(chan struct{}, d.Concurrency)
	var wg sync.WaitGroup
	for ctx.Err() == nil {
		d.Heartbeat()
		free := d.Concurrency - len(sem)
		if free <= 0 { // wait for any one slot, then re-check
			select {
			case sem <- struct{}{}:
				<-sem
			case <-ctx.Done():
			}
			continue
		}
		out, err := d.Client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl:            &d.RequestURL,
			MaxNumberOfMessages: int32(min(free, 10)), // SQS hard cap is 10
			WaitTimeSeconds:     int32(d.PollWaitSeconds),
			// longer than any tool may run, so a slow read is never redelivered mid-run
			VisibilityTimeout: int32(d.VisibilitySeconds),
			// the sender's trace context rides as message attributes, never the body
			MessageAttributeNames: []string{"traceparent", "tracestate"},
		})
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			log.Error("Bridge: poll error — retrying in 5s: " + err.Error())
			select {
			case <-time.After(d.Backoff):
			case <-ctx.Done():
			}
			continue
		}
		for _, m := range out.Messages {
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-sem; wg.Done() }()
				d.handle(ctx, m)
			}()
		}
	}
	if n := len(sem); n > 0 {
		log.Info(fmt.Sprintf("Bridge: draining %d in-flight request(s)", n))
	}
	wg.Wait()
}

func (d PollDeps) handle(ctx context.Context, m types.Message) {
	hctx, span := telemetry.StartSQSConsumer(context.WithoutCancel(ctx), "bridge request", m.MessageAttributes)
	defer span.End()
	defer func() {
		if r := recover(); r != nil {
			logger.FromContext(ctx).Error(fmt.Sprintf("Bridge: handler failed — %v", r))
		}
	}()
	if err := d.Handle(hctx, aws.ToString(m.Body), aws.ToString(m.ReceiptHandle)); err != nil {
		span.SetStatus(codes.Error, "") // codes.Error, without the text
		logger.FromContext(ctx).Error("Bridge: handler failed — " + err.Error())
	}
}

const bridgeCreateLog = "Bridge: queue %q not found — creating"

// RunBridge is TRANSPORT=sqs: it returns when ctx ends and the in-flight requests have drained.
func RunBridge(ctx context.Context, cfg mcpserver.Config, client nj.SQSAPI, reg *mcpserver.Registry) error {
	c := cfg.SQS
	if c.RequestQueue == "" {
		return errors.New("TRANSPORT=sqs needs MCP_SQS_REQUEST_QUEUE")
	}
	reqURL, err := nj.ResolveQueueURL(ctx, client, c.RequestQueue, bridgeCreateLog)
	if err != nil {
		return err
	}
	respURL, err := nj.ResolveQueueURL(ctx, client, c.ResponseQueue, bridgeCreateLog)
	if err != nil {
		return err
	}
	writes := len(reg.WriteNames())
	logger.FromContext(ctx).Info("MCP Server started in SQS bridge mode", "transport", "sqs",
		"requestQueue", c.RequestQueue, "responseQueue", c.ResponseQueue, "tools", len(reg.List()), "writeTools", writes)
	timeout := cfg.HandlerTimeout()
	pollRequests(ctx, PollDeps{
		Client: client, RequestURL: reqURL, Concurrency: c.Concurrency, PollWaitSeconds: c.PollWaitSeconds,
		VisibilitySeconds: int(math.Ceil(timeout.Seconds())) + 30, Backoff: 5 * time.Second,
		Heartbeat: func() {
			_ = os.WriteFile(c.HeartbeatFile, []byte(strconv.FormatInt(time.Now().UnixMilli(), 10)), 0o644)
		},
		Handle: func(ctx context.Context, body, receipt string) error {
			return HandleMessage(ctx, body, BridgeDeps{
				Registry: reg, Now: time.Now,
				Invoke: func(ctx context.Context, t mcpserver.Tool, raw json.RawMessage) mcpserver.Outcome {
					return mcpserver.Invoke(ctx, t, raw, timeout)
				},
				Reply: func(ctx context.Context, requestID, out string) error {
					_, err := client.SendMessage(ctx, &sqs.SendMessageInput{QueueUrl: &respURL, MessageBody: &out,
						MessageGroupId: &requestID, MessageDeduplicationId: &requestID})
					return err
				},
				Remove: func(ctx context.Context) error {
					_, err := client.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: &reqURL, ReceiptHandle: &receipt})
					return err
				},
			})
		},
	})
	return nil
}
