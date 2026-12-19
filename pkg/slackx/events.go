package slackx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
)

// Mention is an app_mention event.
type Mention struct{ User, Channel, TS, ThreadTS, Text string }

// Reaction is a reaction_added event on a message (ItemType "message").
type Reaction struct{ User, Name, ItemType, Channel, TS string }

// Action is one button press (block_actions). Text is the message's first block's text, else its
// plain text; ThreadTS is the message's thread ("" when it is not in one).
type Action struct{ ID, Value, User, Channel, TS, ThreadTS, Text string }

// Handler receives the events of Run. Each call runs on its own goroutine, after the envelope was
// acknowledged; a panic in one is logged and costs that event only.
type Handler interface {
	Mention(ctx context.Context, m Mention)
	Reaction(ctx context.Context, r Reaction)
	Action(ctx context.Context, a Action)
}

// Run is the socket-mode event loop. It acknowledges every envelope the moment it arrives (Slack
// redelivers an unacknowledged one, and an investigation takes minutes), hands the event to h, and
// returns nil once ctx ends, after every handler call has returned and the connection is closed.
// Any other return is a connection that could not be (re)established.
func (c *Client) Run(ctx context.Context, h Handler) error {
	api := slack.New(c.o.BotToken, slack.OptionAppLevelToken(c.o.AppToken), slack.OptionAPIURL(c.o.APIURL), slack.OptionHTTPClient(c.o.HTTPClient))
	sm := socketmode.New(api)
	done := make(chan error, 1)
	go func() { done <- sm.RunContext(ctx) }()
	var wg sync.WaitGroup
	for {
		select {
		case evt := <-sm.Events:
			c.dispatch(ctx, sm, h, &wg, evt)
		case err := <-done:
			wg.Wait()
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
	}
}

func (c *Client) dispatch(ctx context.Context, sm *socketmode.Client, h Handler, wg *sync.WaitGroup, evt socketmode.Event) {
	switch evt.Type {
	case socketmode.EventTypeConnected:
		slog.InfoContext(ctx, "[slack] socket mode connected")
		c.readyOnce.Do(func() { close(c.ready) })
		return
	case socketmode.EventTypeConnectionError, socketmode.EventTypeInvalidAuth, socketmode.EventTypeIncomingError, socketmode.EventTypeErrorWriteFailed:
		slog.WarnContext(ctx, "[slack] socket mode problem", "event", string(evt.Type), "detail", problem(evt.Data))
		return
	case socketmode.EventTypeEventsAPI, socketmode.EventTypeInteractive:
	default:
		return
	}
	if evt.Request == nil {
		return
	}
	if err := sm.AckCtx(ctx, evt.Request.EnvelopeID, nil); err != nil {
		slog.WarnContext(ctx, "[slack] could not acknowledge an envelope", "err", err)
	}
	run := func(f func()) {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					slog.ErrorContext(ctx, "[slack] event handler panicked", "panic", r, "stack", string(debug.Stack()))
				}
			}()
			f()
		})
	}
	if evt.Type == socketmode.EventTypeInteractive {
		for _, a := range parseActions(evt.Request.Payload) {
			run(func() { h.Action(ctx, a) })
		}
		return
	}
	switch m, r, kind := parseEvent(evt.Request.Payload); kind {
	case "mention":
		run(func() { h.Mention(ctx, m) })
	case "reaction":
		run(func() { h.Reaction(ctx, r) })
	}
}

func parseEvent(payload []byte) (m Mention, r Reaction, kind string) {
	var p struct {
		Event struct {
			Type     string `json:"type"`
			User     string `json:"user"`
			Channel  string `json:"channel"`
			TS       string `json:"ts"`
			ThreadTS string `json:"thread_ts"`
			Text     string `json:"text"`
			Reaction string `json:"reaction"`
			Item     struct {
				Type    string `json:"type"`
				Channel string `json:"channel"`
				TS      string `json:"ts"`
			} `json:"item"`
		} `json:"event"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return m, r, ""
	}
	e := p.Event
	switch e.Type {
	case "app_mention":
		return Mention{User: e.User, Channel: e.Channel, TS: e.TS, ThreadTS: e.ThreadTS, Text: e.Text}, r, "mention"
	case "reaction_added":
		return m, Reaction{User: e.User, Name: e.Reaction, ItemType: e.Item.Type, Channel: e.Item.Channel, TS: e.Item.TS}, "reaction"
	}
	return m, r, ""
}

// parseActions reads a block_actions payload the way Bolt's body is read: the channel is the
// payload's, else its container's; the message ts likewise; the text the first block's, else the message's.
func parseActions(payload []byte) []Action {
	var p struct {
		Type string `json:"type"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
		Container struct {
			ChannelID string `json:"channel_id"`
			MessageTS string `json:"message_ts"`
		} `json:"container"`
		Message struct {
			TS       string `json:"ts"`
			ThreadTS string `json:"thread_ts"`
			Text     string `json:"text"`
			Blocks   []struct {
				Text *struct {
					Text *string `json:"text"`
				} `json:"text"`
			} `json:"blocks"`
		} `json:"message"`
		Actions []struct {
			ID    string `json:"action_id"`
			Value string `json:"value"`
		} `json:"actions"`
	}
	if json.Unmarshal(payload, &p) != nil || p.Type != "block_actions" {
		return nil
	}
	text := p.Message.Text
	if bs := p.Message.Blocks; len(bs) > 0 && bs[0].Text != nil && bs[0].Text.Text != nil {
		text = *bs[0].Text.Text
	}
	var out []Action
	for _, a := range p.Actions {
		out = append(out, Action{ID: a.ID, Value: a.Value, User: p.User.ID,
			Channel: firstNonEmpty(p.Channel.ID, p.Container.ChannelID), TS: firstNonEmpty(p.Message.TS, p.Container.MessageTS),
			ThreadTS: p.Message.ThreadTS, Text: text})
	}
	return out
}

// problem is what a socket-mode error event says, without the types of the library.
func problem(d any) string {
	if e, ok := d.(*slack.ConnectionErrorEvent); ok && e.ErrorObj != nil {
		return noURL(e.ErrorObj).Error()
	}
	return fmt.Sprint(d)
}
