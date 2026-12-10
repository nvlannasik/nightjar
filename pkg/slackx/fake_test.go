package slackx_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func TestFakeRecordsEveryCall(t *testing.T) {
	ctx, f := context.Background(), &slackx.Fake{}
	ts, err := f.Post(ctx, slackx.Message{Channel: "C1", ThreadTS: "1.0", Text: "hi", Blocks: []map[string]string{{"type": "divider"}}})
	if err != nil || ts == "" {
		t.Fatalf("post: %q %v", ts, err)
	}
	ts2, _ := f.Post(ctx, slackx.Message{Channel: "C1", Text: "again"})
	if ts2 == ts {
		t.Error("two posts share a ts")
	}
	_ = f.Update(ctx, slackx.Message{Channel: "C1", TS: ts, Text: "edited"})
	_ = f.React(ctx, "C1", ts, "eyes")
	_ = f.Upload(ctx, slackx.File{Channel: "C1", ThreadTS: "1.0", Filename: "a.txt", Content: []byte("x")})

	calls := f.Calls()
	if len(calls) != 5 {
		t.Fatalf("%d calls", len(calls))
	}
	if c := calls[0]; c.Method != "post" || c.Channel != "C1" || c.ThreadTS != "1.0" || c.Text != "hi" || c.Blocks != `[{"type":"divider"}]` || c.TS != ts {
		t.Errorf("post recorded as %+v", c)
	}
	if c := calls[2]; c.Method != "update" || c.TS != ts || c.Text != "edited" || c.Blocks != "" {
		t.Errorf("update recorded as %+v", c)
	}
	if c := calls[3]; c.Emoji != "eyes" || c.TS != ts {
		t.Errorf("react recorded as %+v", c)
	}
	if c := calls[4]; c.File == nil || c.File.Filename != "a.txt" || c.ThreadTS != "1.0" {
		t.Errorf("upload recorded as %+v", c)
	}
	if n := len(f.Of(slackx.MethodPost)); n != 2 {
		t.Errorf("Of(post) = %d", n)
	}
}

// The refusals the agent must survive: invalid_blocks on a post, then success on the retry.
func TestFakeFailsAWithSlacksCode(t *testing.T) {
	ctx, f := context.Background(), &slackx.Fake{}
	f.FailNext(slackx.MethodPost, "invalid_blocks", 1)
	_, err := f.Post(ctx, slackx.Message{Channel: "C1", Text: "card", Blocks: []int{1}})
	if !slackx.Is(err, "invalid_blocks") || slackx.Code(err) != "invalid_blocks" {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.Post(ctx, slackx.Message{Channel: "C1", Text: "card"}); err != nil {
		t.Fatalf("the retry was refused too: %v", err)
	}
	if calls := f.Calls(); len(calls) != 2 || calls[0].Err == nil || calls[0].Blocks != "[1]" || calls[1].Err != nil {
		t.Errorf("refusal not recorded: %+v", calls)
	}
	f.FailNext(slackx.MethodReact, "already_reacted", -1)
	for i := 0; i < 2; i++ {
		if err := f.React(ctx, "C1", "1.1", "x"); !slackx.Is(err, "already_reacted") {
			t.Errorf("react %d: %v", i, err)
		}
	}
	// FailIf decides per call, and a wrapped error still carries its code
	f.Reset()
	f.FailIf = func(c slackx.Call) error {
		if c.Blocks != "" {
			return slackx.Errorf("msg_too_long", "post %s", c.Channel)
		}
		return nil
	}
	if _, err := f.Post(ctx, slackx.Message{Channel: "C2", Text: "t", Blocks: []int{1}}); slackx.Code(err) != "msg_too_long" {
		t.Errorf("FailIf: %v", err)
	}
	if _, err := f.Post(ctx, slackx.Message{Channel: "C2", Text: "t"}); err != nil {
		t.Errorf("FailIf refused a plain post: %v", err)
	}
	if slackx.Code(errors.New("boom")) != "" {
		t.Error("a non-Slack error has no code")
	}
}
