// Package slackx is the seam between the agent and Slack: the Poster interface everything posts
// through, Slack's error codes as a Go error, and a recording Fake. The real socket-mode client is a
// later task's. Blocks travel as `any` (anything json-marshalable, in the order it was built) because
// pkg may not import internal/.
package slackx

import (
	"context"
	"errors"
	"fmt"
)

// Poster is the Slack Web API surface the agent uses.
type Poster interface {
	// Post sends a message (into ThreadTS when set) and returns its ts.
	Post(ctx context.Context, m Message) (ts string, err error)
	// Update replaces the text and blocks of an earlier message.
	Update(ctx context.Context, m Message) error
	// React adds an emoji reaction (name without colons) to a message.
	React(ctx context.Context, channel, ts, emoji string) error
	// Upload attaches a file to a channel or thread.
	Upload(ctx context.Context, f File) error
}

// Message is a post or an update. TS is the message to replace, for Update only. Text is always set:
// it is the notification and fallback text, and the whole message when Blocks is nil.
type Message struct {
	Channel  string
	ThreadTS string
	TS       string
	Text     string
	Blocks   any
}

// File is an upload.
type File struct {
	Channel        string
	ThreadTS       string
	Filename       string
	Title          string
	InitialComment string
	Content        []byte
}

// Error is a Slack API refusal: Code is Slack's error string (`invalid_blocks`, `msg_too_long`,
// `channel_not_found`, `ratelimited`, …).
type Error struct{ Code string }

func (e *Error) Error() string { return "slack: " + e.Code }

// Code is the Slack error code in err's chain, or "".
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Is reports whether err is the Slack error code.
func Is(err error, code string) bool { return Code(err) == code }

// Errorf wraps a Slack error with context, keeping Code readable.
func Errorf(code, format string, args ...any) error {
	return fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), &Error{Code: code})
}
