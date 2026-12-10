package intake

import (
	"context"
	"log/slog"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// UngroundedShown is how many unbacked names the grounding warning lists before "+N more".
const UngroundedShown = 5

// PostRca posts an RCA as a Block Kit card and never loses it to the card (TS postRca).
//
// Live 2026-09-23: a 4961-character section (Slack's limit is 3000) was answered with invalid_blocks
// for the WHOLE message and seven LLM calls' worth of RCA reached nobody. A card is a rendering of
// the answer, and the answer is what matters. On a refusal the card goes once more without its newest,
// least settled blocks (the tables and the recent-changes timeline: a defect confined to one block is
// paid for by every other block in the message), only when there is one to drop; what is still
// refused, or had nothing to drop, goes as plain mrkdwn. Only a failed plain post is an error.
func PostRca(ctx context.Context, p slackx.Poster, channel, threadTs, rca string, bs []blocks.Block) error {
	_, err := p.Post(ctx, slackx.Message{Channel: channel, ThreadTS: threadTs, Text: rca, Blocks: bs})
	if err == nil {
		return nil
	}
	if lean, dropped := withoutNewest(bs); dropped {
		_, second := p.Post(ctx, slackx.Message{Channel: channel, ThreadTS: threadTs, Text: rca, Blocks: lean})
		if second == nil {
			slog.WarnContext(ctx, "[slack] RCA card rejected WITH tables/timeline block, posted without them", "thread", threadTs, "err", err)
			return nil
		}
		slog.ErrorContext(ctx, "[slack] RCA card rejected without tables too", "thread", threadTs, "err", second)
	}
	slog.ErrorContext(ctx, "[slack] RCA card rejected, posting as plain text", "thread", threadTs, "err", err)
	return postParts(ctx, p, channel, threadTs, rca)
}

// withoutNewest drops every table block and the recent-changes block; dropped says whether there was
// anything to drop (when not, a second post would repeat the first).
func withoutNewest(bs []blocks.Block) (out []blocks.Block, dropped bool) {
	out, dropped = blocks.WithoutTables(bs)
	kept := out[:0:0]
	for _, b := range out {
		if b.BlockID() == changes.RecentChangesBlock {
			dropped = true
			continue
		}
		kept = append(kept, b)
	}
	return kept, dropped
}

// postParts posts text as plain mrkdwn, split under Slack's limit; the first failure stops it.
func postParts(ctx context.Context, p slackx.Poster, channel, threadTs, text string) error {
	for _, part := range blocks.SplitForSlack(text, blocks.SlackMaxChars) {
		if _, err := p.Post(ctx, slackx.Message{Channel: channel, ThreadTS: threadTs, Text: part}); err != nil {
			return err
		}
	}
	return nil
}

// PostBlocksOrText is the tour and flow tables' post (TS postTourTables / postFlowTables): the blocks,
// and when Slack refuses them the same facts as plain mrkdwn, so a table never costs the facts. sent
// is false when neither form reached Slack, so the caller keeps the model's reply whole.
func PostBlocksOrText(ctx context.Context, p slackx.Poster, channel, threadTs, text string, bs []blocks.Block) (sent bool) {
	_, err := p.Post(ctx, slackx.Message{Channel: channel, ThreadTS: threadTs, Text: text, Blocks: bs})
	if err == nil {
		return true
	}
	slog.WarnContext(ctx, "[slack] tables refused, posting them as text", "thread", threadTs, "err", err)
	if _, err = p.Post(ctx, slackx.Message{Channel: channel, ThreadTS: threadTs, Text: text}); err != nil {
		slog.WarnContext(ctx, "[slack] tables text post failed", "thread", threadTs, "err", err)
		return false
	}
	return true
}

// ungroundedText is the grounding warning: a message of its own, never an edit of the answer, which is
// parsed by shape downstream.
func ungroundedText(names []string) string {
	shown := make([]string, 0, UngroundedShown)
	for _, n := range names[:min(len(names), UngroundedShown)] {
		shown = append(shown, "`"+n+"`")
	}
	more := ""
	if rest := len(names) - UngroundedShown; rest > 0 {
		more = " (+" + itoa(rest) + " more)"
	}
	return "⚠️ *Not backed by evidence:* " + strings.Join(shown, ", ") + more + " — named above, " +
		"but returned by no tool call in this thread. Verify before acting on them."
}
