package aws

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

type fakeSQS struct {
	SQSAPI
	getErr  error
	created *sqs.CreateQueueInput
}

func (f *fakeSQS) GetQueueUrl(context.Context, *sqs.GetQueueUrlInput, ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	u := "https://sqs/existing"
	return &sqs.GetQueueUrlOutput{QueueUrl: &u}, nil
}

func (f *fakeSQS) CreateQueue(_ context.Context, in *sqs.CreateQueueInput, _ ...func(*sqs.Options)) (*sqs.CreateQueueOutput, error) {
	f.created = in
	u := "https://sqs/created"
	return &sqs.CreateQueueOutput{QueueUrl: &u}, nil
}

func TestResolveQueueURLCreatesMissingFIFO(t *testing.T) {
	f := &fakeSQS{getErr: &types.QueueDoesNotExist{}}
	url, err := ResolveQueueURL(context.Background(), f, "q.fifo")
	if err != nil || url != "https://sqs/created" {
		t.Fatalf("url=%q err=%v", url, err)
	}
	a := f.created.Attributes
	if a["FifoQueue"] != "true" || a["ContentBasedDeduplication"] != "false" {
		t.Fatalf("attributes: %v", a)
	}
}

func TestResolveQueueURLExisting(t *testing.T) {
	f := &fakeSQS{}
	url, err := ResolveQueueURL(context.Background(), f, "q.fifo")
	if err != nil || url != "https://sqs/existing" || f.created != nil {
		t.Fatalf("url=%q err=%v created=%v", url, err, f.created)
	}
}

func TestResolveQueueURLPassesOtherErrors(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeSQS{getErr: boom}
	if _, err := ResolveQueueURL(context.Background(), f, "q"); !errors.Is(err, boom) || f.created != nil {
		t.Fatalf("err=%v created=%v", err, f.created)
	}
}
