package worker

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/google/uuid"
)

// deadLetterRaw forwards a poison message under a synthetic id (there is no requestId to use for
// the FIFO group/dedup), so it can be inspected but is never retried against the LLM.
func (c *consumer) deadLetterRaw(ctx context.Context, body string) error {
	id := "malformed-" + uuid.NewString()
	return c.send(ctx, c.urls.dlq, body, id, id, nil)
}

// deadLetterCopy parks a request that failed. The dedup id keeps a redelivered copy from landing twice.
func (c *consumer) deadLetterCopy(ctx context.Context, body, requestID string) error {
	return c.send(ctx, c.urls.dlq, body, requestID, "dlq-"+requestID, nil)
}

func (c *consumer) send(ctx context.Context, url, body, group, dedup string, attrs map[string]types.MessageAttributeValue) error {
	in := &sqs.SendMessageInput{QueueUrl: aws.String(url), MessageBody: aws.String(body),
		MessageGroupId: aws.String(group), MessageDeduplicationId: aws.String(dedup)}
	if len(attrs) > 0 {
		in.MessageAttributes = attrs
	}
	_, err := c.sqs.SendMessage(ctx, in)
	return err
}

func (c *consumer) remove(ctx context.Context, url, receipt string) error {
	_, err := c.sqs.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: aws.String(url), ReceiptHandle: aws.String(receipt)})
	return err
}

// ensureRedrivePolicy points the request queue's RedrivePolicy at the DLQ, so SQS itself moves a
// message aside after maxReceiveCount deliveries (the backstop for a message received but never
// deleted). Idempotent. The caller treats a failure as non-fatal.
func (c *consumer) ensureRedrivePolicy(ctx context.Context) error {
	out, err := c.sqs.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl: aws.String(c.urls.dlq), AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameQueueArn},
	})
	if err != nil {
		return err
	}
	arn := out.Attributes[string(types.QueueAttributeNameQueueArn)]
	if arn == "" {
		return nil // cannot set the policy without the DLQ ARN
	}
	pol, err := json.Marshal(struct {
		Arn string `json:"deadLetterTargetArn"`
		Max int    `json:"maxReceiveCount"`
	}{arn, c.cfg.MaxReceiveCount})
	if err != nil {
		return err
	}
	_, err = c.sqs.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{
		QueueUrl: aws.String(c.urls.request), Attributes: map[string]string{"RedrivePolicy": string(pol)},
	})
	return err
}

// receiveCount is ApproximateReceiveCount, 0 when SQS did not say.
func receiveCount(m types.Message) int {
	var n int
	_, _ = fmt.Sscan(m.Attributes[string(types.MessageSystemAttributeNameApproximateReceiveCount)], &n)
	return n
}
