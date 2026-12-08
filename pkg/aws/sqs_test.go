package aws

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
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
	url, err := ResolveQueueURL(context.Background(), f, "q.fifo", "")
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
	url, err := ResolveQueueURL(context.Background(), f, "q.fifo", "")
	if err != nil || url != "https://sqs/existing" || f.created != nil {
		t.Fatalf("url=%q err=%v created=%v", url, err, f.created)
	}
}

func TestResolveQueueURLPassesOtherErrors(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeSQS{getErr: boom}
	if _, err := ResolveQueueURL(context.Background(), f, "q", ""); !errors.Is(err, boom) || f.created != nil {
		t.Fatalf("err=%v created=%v", err, f.created)
	}
}

func TestResolveQueueURLStandardQueueHasNoFifoAttrs(t *testing.T) {
	f := &fakeSQS{getErr: &types.QueueDoesNotExist{}}
	if _, err := ResolveQueueURL(context.Background(), f, "plain", ""); err != nil || len(f.created.Attributes) != 0 {
		t.Fatalf("err=%v attrs=%v", err, f.created.Attributes)
	}
}

func TestResolveQueueURLLogsOnlyWhenAsked(t *testing.T) {
	for label, want := range map[string]bool{"": false, "Bridge: queue %q not found — creating": true} {
		var buf bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		t.Cleanup(func() { slog.SetDefault(old) })
		f := &fakeSQS{getErr: &types.QueueDoesNotExist{}}
		if _, err := ResolveQueueURL(context.Background(), f, "q.fifo", label); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(buf.String(), `Bridge: queue \"q.fifo\" not found`); got != want {
			t.Fatalf("label %q: log=%q", label, buf.String())
		}
	}
}
