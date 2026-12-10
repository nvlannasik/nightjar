// Package blocks builds the Slack messages the agent posts: Block Kit blocks, the RCA card, and the
// text helpers (mrkdwn conversion, splitting) every message goes through. Ports of
// utils/slack/{blocks,split}.ts. The output is byte-equal to TS, key order included.
package blocks

import (
	"bytes"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Field is one key of a Block, in the order it is written.
type Field struct {
	Key string
	Val any
}

// Block is an ordered JSON object. A Go map would sort its keys, and the payloads must equal what
// JSON.stringify writes for the TS literals, so every builder spells its keys in TS order.
type Block []Field

// MarshalJSON writes the fields in order, without HTML escaping.
func (b Block) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, f := range b {
		if i > 0 {
			out.WriteByte(',')
		}
		k, err := response.Marshal(f.Key)
		if err != nil {
			return nil, err
		}
		v, err := response.Marshal(f.Val)
		if err != nil {
			return nil, err
		}
		out.Write(k)
		out.WriteByte(':')
		out.Write(v)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// Type is the block's "type", or "".
func (b Block) Type() string {
	for _, f := range b {
		if f.Key == "type" {
			s, _ := f.Val.(string)
			return s
		}
	}
	return ""
}

// BlockID is the block's "block_id", or "".
func (b Block) BlockID() string {
	for _, f := range b {
		if f.Key == "block_id" {
			s, _ := f.Val.(string)
			return s
		}
	}
	return ""
}

// JSON is JSON.stringify of v: no HTML escaping, U+2028/9 raw.
func JSON(v any) (string, error) {
	j, err := response.Marshal(v)
	return jsstr.RawLineSeps(string(j)), err
}

// Divider is divider().
func Divider() Block { return Block{{"type", "divider"}} }

// Header is header(): a plain_text header with emoji on.
func Header(text string) Block {
	return Block{{"type", "header"}, {"text", Block{{"type", "plain_text"}, {"text", text}, {"emoji", true}}}}
}

// Context is a one-element mrkdwn context block, the run footer's carrier.
func Context(text string) Block {
	return Block{{"type", "context"}, {"elements", []Block{{{"type", "mrkdwn"}, {"text", text}}}}}
}

// sectionMax: Slack rejects a section over 3000 characters, the whole message with `invalid_blocks`
// (live 2026-09-23: a 4961-character section cost an entire RCA). So a long section is split, not
// truncated: dropping the tail of an evidence list silently is the same failure one step quieter.
const sectionMax = 2900

// Section is section(): one mrkdwn section per SplitForSlack part, fence-aware.
func Section(text string) []Block {
	parts := SplitForSlack(text, sectionMax)
	out := make([]Block, len(parts))
	for i, p := range parts {
		out[i] = Block{{"type", "section"}, {"text", Block{{"type", "mrkdwn"}, {"text", p}}}}
	}
	return out
}
