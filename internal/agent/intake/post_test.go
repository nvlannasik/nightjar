package intake

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// answerOf is a replay answer, from the blocks golden TS produced.
func answerOf(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../slack/blocks/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Cases []struct{ Name, Answer string }
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Cases {
		if c.Name == name {
			return c.Answer
		}
	}
	t.Fatalf("no golden answer %q", name)
	return ""
}

func changesBlock() blocks.Block {
	return blocks.Block{{Key: "type", Val: "section"}, {Key: "block_id", Val: changes.RecentChangesBlock},
		{Key: "text", Val: blocks.Block{{Key: "type", Val: "mrkdwn"}, {Key: "text", Val: "*🕑 Recent changes*"}}}}
}

func cardWithTablesAndChanges(t *testing.T) (string, []blocks.Block) {
	t.Helper()
	rca := answerOf(t, "alert-error-rate-proposal")
	bs := blocks.RcaCard(rca, "footer", "")
	if !blocks.HasTables(bs) {
		t.Fatal("fixture card has no table")
	}
	return rca, append(bs, changesBlock())
}

func isChanges(b blocks.Block) bool { return b.BlockID() == changes.RecentChangesBlock }

// Review Focus 2: the card is retried once without tables (and without the recent-changes block),
// then sent as plain mrkdwn, and the RCA is never lost.
func TestInvalidBlocksRetriesWithoutTables(t *testing.T) {
	rca, card := cardWithTablesAndChanges(t)
	want, _ := blocks.WithoutTables(card)
	var kept []blocks.Block
	for _, b := range want {
		if !isChanges(b) {
			kept = append(kept, b)
		}
	}

	t.Run("refused once: the second attempt has neither tables nor the changes block", func(t *testing.T) {
		f := &slackx.Fake{}
		f.FailNext(slackx.MethodPost, "invalid_blocks", 1)
		if err := PostRca(ctx, f, "C1", "1.1", rca, card); err != nil {
			t.Fatal(err)
		}
		posts := f.Of(slackx.MethodPost)
		if len(posts) != 2 {
			t.Fatalf("posts = %d, want the refused card and one retry", len(posts))
		}
		if posts[0].Err == nil || posts[1].Err != nil {
			t.Fatalf("first refused, second accepted: %v / %v", posts[0].Err, posts[1].Err)
		}
		if strings.Contains(posts[1].Blocks, `"type":"table"`) || strings.Contains(posts[1].Blocks, changes.RecentChangesBlock) {
			t.Error("the retry still carries a table or the recent-changes block")
		}
		wantJSON, _ := blocks.JSON(kept)
		if posts[1].Blocks != wantJSON {
			t.Errorf("retry blocks differ from the card minus tables and changes:\n%s", posts[1].Blocks)
		}
		if posts[1].Text != rca || posts[1].ThreadTS != "1.1" || posts[1].Channel != "C1" {
			t.Errorf("retry text/thread = %q %q", posts[1].ThreadTS, posts[1].Text[:20])
		}
	})

	t.Run("refused twice: plain mrkdwn carries the whole RCA", func(t *testing.T) {
		f := &slackx.Fake{}
		f.FailNext(slackx.MethodPost, "invalid_blocks", 2)
		if err := PostRca(ctx, f, "C1", "1.1", rca, card); err != nil {
			t.Fatal(err)
		}
		posts := f.Of(slackx.MethodPost)
		if len(posts) < 3 {
			t.Fatalf("posts = %d, want card, retry, plain", len(posts))
		}
		var plain []string
		for _, c := range posts[2:] {
			if c.Blocks != "" || c.Err != nil || c.ThreadTS != "1.1" {
				t.Fatalf("a plain part carries blocks/err/other thread: %+v", c)
			}
			plain = append(plain, c.Text)
		}
		if got := strings.Join(plain, "\n"); strings.ReplaceAll(got, "\n", "") != strings.ReplaceAll(blocks.ToMrkdwn(rca), "\n", "") {
			t.Error("the plain parts do not add up to the RCA")
		}
	})

	t.Run("nothing to drop: straight to plain, no pointless retry", func(t *testing.T) {
		plainCard := blocks.RcaCard(answerOf(t, "new-format"), "", "")
		if blocks.HasTables(plainCard) {
			t.Fatal("fixture has tables")
		}
		f := &slackx.Fake{}
		f.FailNext(slackx.MethodPost, "invalid_blocks", 1)
		if err := PostRca(ctx, f, "C1", "1.1", "the rca", plainCard); err != nil {
			t.Fatal(err)
		}
		posts := f.Of(slackx.MethodPost)
		if len(posts) != 2 || posts[0].Blocks == "" || posts[1].Blocks != "" || posts[1].Text != "the rca" {
			t.Fatalf("want card then plain, got %d posts: %+v", len(posts), posts)
		}
	})

	t.Run("the changes block alone is enough to retry (the combined filter)", func(t *testing.T) {
		only := append(blocks.RcaCard(answerOf(t, "new-format"), "", ""), changesBlock())
		f := &slackx.Fake{}
		f.FailNext(slackx.MethodPost, "invalid_blocks", 1)
		if err := PostRca(ctx, f, "C1", "1.1", "x", only); err != nil {
			t.Fatal(err)
		}
		posts := f.Of(slackx.MethodPost)
		if len(posts) != 2 || posts[1].Blocks == "" || strings.Contains(posts[1].Blocks, changes.RecentChangesBlock) {
			t.Fatalf("want a retry without the changes block: %+v", posts)
		}
	})

	t.Run("a table Slack refuses naturally (an empty cell) costs the table, not the card", func(t *testing.T) {
		bad := append([]blocks.Block{}, blocks.RcaCard(answerOf(t, "new-format"), "", "")...)
		bad = append(bad, blocks.Block{{Key: "type", Val: "table"}, {Key: "rows", Val: [][]any{{map[string]any{"type": "raw_text", "text": ""}}}}})
		f := &slackx.Fake{}
		if err := PostRca(ctx, f, "C1", "1.1", "x", bad); err != nil {
			t.Fatal(err)
		}
		posts := f.Of(slackx.MethodPost)
		if len(posts) != 2 || posts[0].Err == nil || posts[1].Err != nil || posts[1].Blocks == "" {
			t.Fatalf("natural refusal then card without the table: %+v", posts)
		}
	})

	t.Run("plain post fails too: the error surfaces so the thread is told", func(t *testing.T) {
		f := &slackx.Fake{}
		f.FailNext(slackx.MethodPost, "invalid_blocks", 2)
		f.FailNext(slackx.MethodPost, "channel_not_found", 1)
		if err := PostRca(ctx, f, "C1", "1.1", rca, card); slackx.Code(err) != "channel_not_found" {
			t.Fatalf("err = %v", err)
		}
	})
}

// tour-post: refused blocks go again as the same facts in plain mrkdwn; neither form reaching Slack
// is reported so the caller keeps the model's reply whole.
func TestPostBlocksOrText(t *testing.T) {
	bs := []blocks.Block{blocks.Divider()}
	t.Run("blocks go out as blocks", func(t *testing.T) {
		f := &slackx.Fake{}
		if !PostBlocksOrText(ctx, f, "C1", "1.1", "tour text", bs) {
			t.Fatal("not sent")
		}
		if c := f.Calls(); len(c) != 1 || c[0].Blocks == "" || c[0].Text != "tour text" {
			t.Fatalf("calls = %+v", c)
		}
	})
	t.Run("refused blocks re-post as the same text", func(t *testing.T) {
		f := &slackx.Fake{}
		f.FailNext(slackx.MethodPost, "invalid_blocks", 1)
		if !PostBlocksOrText(ctx, f, "C1", "1.1", "tour text", bs) {
			t.Fatal("not sent")
		}
		if c := f.Of(slackx.MethodPost); len(c) != 2 || c[1].Blocks != "" || c[1].Text != "tour text" {
			t.Fatalf("calls = %+v", c)
		}
	})
	t.Run("neither form sent says so", func(t *testing.T) {
		f := &slackx.Fake{}
		f.FailNext(slackx.MethodPost, "invalid_blocks", 2)
		if PostBlocksOrText(ctx, f, "C1", "1.1", "tour text", bs) {
			t.Fatal("reported sent")
		}
	})
}
