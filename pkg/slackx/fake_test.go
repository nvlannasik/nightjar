package slackx_test

import (
	"context"
	"errors"
	"strings"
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

func TestFakeDeleteEphemeralAndReads(t *testing.T) {
	ctx, f := context.Background(), &slackx.Fake{}
	_ = f.Delete(ctx, "C1", "1.1")
	_ = f.Ephemeral(ctx, slackx.Message{Channel: "C1", User: "U1", ThreadTS: "1.0", Text: "no"})
	if c := f.Calls(); c[0].Method != "delete" || c[0].TS != "1.1" || c[1].Method != "ephemeral" || c[1].User != "U1" || c[1].ThreadTS != "1.0" {
		t.Errorf("recorded %+v", c)
	}
	f.SeedReplies("C1", "1.0", slackx.Reply{TS: "1.0", User: "U1", Text: "root"}, slackx.Reply{TS: "1.1", ThreadTS: "1.0", BotID: "B1"})
	f.SeedUser(slackx.User{ID: "U1", RealName: "Ann", Deleted: true})
	if r, err := f.Replies(ctx, "C1", "1.0"); err != nil || len(r) != 2 || r[1].BotID != "B1" {
		t.Errorf("replies %v %v", r, err)
	}
	if _, err := f.Replies(ctx, "C1", "9.9"); !slackx.Is(err, "thread_not_found") {
		t.Errorf("unseeded thread: %v", err)
	}
	if u, err := f.UserInfo(ctx, "U1"); err != nil || u.RealName != "Ann" || !u.Deleted {
		t.Errorf("user %v %v", u, err)
	}
	if _, err := f.UserInfo(ctx, "U2"); !slackx.Is(err, "user_not_found") {
		t.Errorf("unseeded user: %v", err)
	}
}

func TestFakeRefusesWhatSlackRefuses(t *testing.T) {
	ctx, f := context.Background(), &slackx.Fake{}
	sec := func(n int) []map[string]any {
		return []map[string]any{{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": strings.Repeat("x", n)}}}
	}
	hdr := func(n int) []map[string]any {
		return []map[string]any{{"type": "header", "text": map[string]any{"type": "plain_text", "text": strings.Repeat("😀", n)}}}
	}
	for _, c := range []struct {
		blocks any
		bad    bool
	}{{sec(3000), false}, {sec(3001), true}, {hdr(75), false}, {hdr(76), true}} { // an emoji is 2 units
		_, err := f.Post(ctx, slackx.Message{Channel: "C", Text: "t", Blocks: c.blocks})
		if slackx.Is(err, "invalid_blocks") != c.bad {
			t.Errorf("%v: err = %v", c.bad, err)
		}
	}
}

// FailIf may read the recorded calls: it runs outside the lock.
func TestFakeFailIfMayReadCalls(t *testing.T) {
	ctx, f := context.Background(), &slackx.Fake{}
	f.FailIf = func(slackx.Call) error {
		if len(f.Calls()) >= 1 {
			return &slackx.Error{Code: "ratelimited"}
		}
		return nil
	}
	if _, err := f.Post(ctx, slackx.Message{Channel: "C", Text: "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Post(ctx, slackx.Message{Channel: "C", Text: "2"}); !slackx.Is(err, "ratelimited") {
		t.Errorf("second post: %v", err)
	}
}
