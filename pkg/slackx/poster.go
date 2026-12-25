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
	// Delete removes a message (chat.delete).
	Delete(ctx context.Context, channel, ts string) error
	// Ephemeral shows a message only to Message.User (chat.postEphemeral); ThreadTS only for a thread
	// that already has replies, or Slack never shows it.
	Ephemeral(ctx context.Context, m Message) error
}

// Reader is the read side (conversations.replies, users.info), kept apart so a component that only
// posts does not need it.
type Reader interface {
	// Replies is the thread rooted at threadTS, root first, every page up to the client's ceiling.
	// With a message ts that is not a root it returns that message (TS reads Replies[0].ThreadTS).
	Replies(ctx context.Context, channel, threadTS string) ([]Reply, error)
	// Message is the one message at ts, in one call: a reply comes back alone, its ThreadTS naming its
	// thread; the zero Reply when Slack returned none.
	Message(ctx context.Context, channel, ts string) (Reply, error)
	// UserInfo is users.info; the caller picks the display name (real name, display name, name).
	UserInfo(ctx context.Context, userID string) (User, error)
}

// Reply is a message as the agent reads it: the fields buildTranscript, humanStatements and the
// reaction handler use.
type Reply struct {
	TS, ThreadTS, User, BotID, Text string
}

// User is the users.info fields the dashboard's people page reads.
type User struct {
	ID, Name, RealName, DisplayName, Title string
	Deleted                                bool
}

// Message is a post or an update. TS is the message to replace, for Update only. Text is always set:
// it is the notification and fallback text, and the whole message when Blocks is nil.
type Message struct {
	Channel  string
	ThreadTS string
	TS       string
	User     string // Ephemeral only: who sees it
	Text     string
	Blocks   any
	NoUnfurl bool // unfurl_links off, as the digest posts (TS app/digest.ts)
	// NoUnfurlMedia is unfurl_media off too: with NoUnfurl, a message whose text is not ours unfurls nothing.
	NoUnfurlMedia bool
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
