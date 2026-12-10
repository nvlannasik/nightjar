package slackx

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Method names recorded on a Call.
const (
	MethodPost   = "post"
	MethodUpdate = "update"
	MethodReact  = "react"
	MethodUpload = "upload"
	MethodDelete = "delete"
	MethodEphem  = "ephemeral"
)

// Slack refuses a whole message, with invalid_blocks, for a section text over 3000 characters or a
// header over 150 (the class that costs a card). The Fake refuses them too, in UTF-16 units.
const (
	maxSectionText = 3000
	maxHeaderText  = 150
)

// Call is one recorded request. A refused call is recorded too, with Err set.
type Call struct {
	Method   string
	Channel  string
	ThreadTS string
	TS       string // the message acted on: Update's target, React's message, Post's new ts
	Text     string
	Blocks   string // the blocks as JSON.stringify would write them; "" when there are none
	Emoji    string
	User     string // Ephemeral: the viewer
	File     *File
	Err      error
}

// Fake is a Poster that records every call and can be told to refuse one with a Slack error code.
// Safe for concurrent use; the zero value works.
type Fake struct {
	mu    sync.Mutex
	calls []Call
	n     int
	fails []fail
	// FailIf, when set, is asked first and may refuse any call: return nil to let it through. It runs
	// outside the Fake's lock, so it may call Calls() and Of().
	FailIf  func(Call) error
	replies map[string][]Reply
	users   map[string]User
}

// SeedReplies sets what Replies returns for a thread.
func (f *Fake) SeedReplies(channel, threadTS string, r ...Reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replies == nil {
		f.replies = map[string][]Reply{}
	}
	f.replies[channel+"/"+threadTS] = r
}

// SeedUser sets what UserInfo returns for u.ID.
func (f *Fake) SeedUser(u User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.users == nil {
		f.users = map[string]User{}
	}
	f.users[u.ID] = u
}

// Replies answers from SeedReplies; an unseeded thread is Slack's thread_not_found.
func (f *Fake) Replies(_ context.Context, channel, threadTS string) ([]Reply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.replies[channel+"/"+threadTS]
	if !ok {
		return nil, &Error{Code: "thread_not_found"}
	}
	return append([]Reply(nil), r...), nil
}

// UserInfo answers from SeedUser; an unseeded id is Slack's user_not_found.
func (f *Fake) UserInfo(_ context.Context, id string) (User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[id]
	if !ok {
		return User{}, &Error{Code: "user_not_found"}
	}
	return u, nil
}

type fail struct {
	method, code string
	left         int // < 0: every call
}

// FailNext refuses the next n calls of method with Slack's error code (n < 0: all of them, until
// Reset). Refusals are consumed in the order they were queued.
func (f *Fake) FailNext(method, code string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fails = append(f.fails, fail{method, code, n})
}

// Reset forgets the recorded calls and the queued refusals.
func (f *Fake) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.fails, f.n = nil, nil, 0
}

// Calls is a copy of the recorded calls, oldest first.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// Of is the recorded calls of one method.
func (f *Fake) Of(method string) []Call {
	var out []Call
	for _, c := range f.Calls() {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *Fake) record(c Call, newTS bool) (Call, error) {
	if newTS {
		f.mu.Lock()
		f.n++
		c.TS = fmt.Sprintf("1700000000.%06d", f.n)
		f.mu.Unlock()
	}
	if c.Err = invalidBlocks(c.Blocks); c.Err == nil && f.FailIf != nil {
		c.Err = f.FailIf(c) // outside the lock: the callback may read Calls()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.Err == nil {
		for i := range f.fails {
			if x := &f.fails[i]; x.method == c.Method && x.left != 0 {
				if x.left > 0 {
					x.left--
				}
				c.Err = &Error{Code: x.code}
				break
			}
		}
	}
	f.calls = append(f.calls, c)
	return c, c.Err
}

// invalidBlocks is the refusal Slack gives for a block over its limits, or nil.
func invalidBlocks(blocksJSON string) error {
	if blocksJSON == "" {
		return nil
	}
	var bs []struct {
		Type string `json:"type"`
		Text *struct {
			Text string `json:"text"`
		} `json:"text"`
	}
	if json.Unmarshal([]byte(blocksJSON), &bs) != nil {
		return nil
	}
	for _, b := range bs {
		if b.Text == nil {
			continue
		}
		n := jsstr.Len16(b.Text.Text)
		if b.Type == "section" && n > maxSectionText || b.Type == "header" && n > maxHeaderText {
			return &Error{Code: "invalid_blocks"}
		}
	}
	return nil
}

func blocksJSON(b any) (string, error) {
	if b == nil {
		return "", nil
	}
	j, err := response.Marshal(b)
	return jsstr.RawLineSeps(string(j)), err
}

func (f *Fake) message(method string, m Message, newTS bool) (string, error) {
	bj, err := blocksJSON(m.Blocks)
	if err != nil {
		return "", err
	}
	c, err := f.record(Call{Method: method, Channel: m.Channel, ThreadTS: m.ThreadTS, TS: m.TS, User: m.User, Text: m.Text, Blocks: bj}, newTS)
	if err != nil {
		return "", err
	}
	return c.TS, nil
}

// Post records the message and returns a fresh ts.
func (f *Fake) Post(_ context.Context, m Message) (string, error) {
	return f.message(MethodPost, m, true)
}

// Update records the edit.
func (f *Fake) Update(_ context.Context, m Message) error {
	_, err := f.message(MethodUpdate, m, false)
	return err
}

// React records the reaction.
func (f *Fake) React(_ context.Context, channel, ts, emoji string) error {
	_, err := f.record(Call{Method: MethodReact, Channel: channel, TS: ts, Emoji: emoji}, false)
	return err
}

// Upload records the file.
func (f *Fake) Upload(_ context.Context, file File) error {
	_, err := f.record(Call{Method: MethodUpload, Channel: file.Channel, ThreadTS: file.ThreadTS, Text: file.InitialComment, File: &file}, false)
	return err
}

// Delete records the removal.
func (f *Fake) Delete(_ context.Context, channel, ts string) error {
	_, err := f.record(Call{Method: MethodDelete, Channel: channel, TS: ts}, false)
	return err
}

// Ephemeral records the viewer-only message.
func (f *Fake) Ephemeral(_ context.Context, m Message) error {
	_, err := f.message(MethodEphem, m, false)
	return err
}

var (
	_ Poster = (*Fake)(nil)
	_ Reader = (*Fake)(nil)
)
