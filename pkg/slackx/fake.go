package slackx

import (
	"context"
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
	// FailIf, when set, is asked first and may refuse any call: return nil to let it through.
	FailIf func(Call) error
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if newTS {
		f.n++
		c.TS = fmt.Sprintf("1700000000.%06d", f.n)
	}
	if f.FailIf != nil {
		c.Err = f.FailIf(c)
	}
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
	c, err := f.record(Call{Method: method, Channel: m.Channel, ThreadTS: m.ThreadTS, TS: m.TS, Text: m.Text, Blocks: bj}, newTS)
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

var _ Poster = (*Fake)(nil)
