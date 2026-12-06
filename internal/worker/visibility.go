package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/nvlannasik/nightjar/pkg/logger"
)

// The window each extension grants, and how often it is renewed (worker.ts: every 90 s, well
// before the 120 s window runs out).
const (
	visibilityExtensionSec = 120
	visibilityEvery        = 90 * time.Second
)

func (c *consumer) extendVisibility(ctx context.Context, queueURL, receipt, requestID string) {
	_, err := c.sqs.ChangeMessageVisibility(ctx, &sqs.ChangeMessageVisibilityInput{
		QueueUrl: aws.String(queueURL), ReceiptHandle: aws.String(receipt), VisibilityTimeout: visibilityExtensionSec,
	})
	log := logger.FromContext(ctx)
	if err != nil {
		log.Warn(fmt.Sprintf("Failed to extend visibility for requestId=%s: %v", requestID, err))
		return
	}
	log.Debug("Extended visibility for requestId=" + requestID)
}

// keepVisible extends the message now (the queue's own timeout may be short), then on every tick
// until the returned stop func is called; stop waits for the goroutine, so nothing extends after it.
func (c *consumer) keepVisible(ctx context.Context, queueURL, receipt, requestID string) (stop func()) {
	c.extendVisibility(ctx, queueURL, receipt, requestID)
	ectx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(c.extendEvery)
		defer t.Stop()
		for {
			select {
			case <-ectx.Done():
				return
			case <-t.C:
				c.extendVisibility(ectx, queueURL, receipt, requestID)
			}
		}
	}()
	return func() { cancel(); <-done }
}
