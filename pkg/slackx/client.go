package slackx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/pkg/response"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// Defaults of the real client.
const (
	DefaultAPIURL  = "https://slack.com/api/"
	DefaultTimeout = 15 * time.Second
	// RepliesPages x repliesPageSize is the most messages Replies reads of one thread: a 1000-message
	// cap per call is Slack's, and a thread past 500 is missing its tail rather than silently empty.
	RepliesPages    = 5
	repliesPageSize = 100
	maxRateRetries  = 2
	maxRetryWait    = 10 * time.Second
)

// Options configures a Client. BotToken is required; AppToken is needed only by Run.
type Options struct {
	BotToken, AppToken string
	APIURL             string        // DefaultAPIURL; tests point it at an httptest server
	HTTPClient         *http.Client  // one whose Timeout is Timeout: slack-go's apps.connections.open gets a deadline too
	Timeout            time.Duration // one Slack API call, DefaultTimeout: a stuck call must not hold a turn's stop()
}

// Client is the real Poster and Reader over Slack's Web API, and (Run) the socket-mode event loop.
type Client struct {
	o Options
	// sleep is the wait before a rate-limited call is tried again (a real timer; tests count it instead).
	sleep func(ctx context.Context, d time.Duration) error
	// ready closes at the first socket connection and never reopens: a later disconnect (slack-go
	// reconnects on its own) must not take a readiness probe back down.
	ready     chan struct{}
	readyOnce sync.Once
}

// Ready is closed once the socket first connected.
func (c *Client) Ready() <-chan struct{} { return c.ready }

// Connected reports whether the socket has connected at least once (sticky).
func (c *Client) Connected() bool {
	select {
	case <-c.ready:
		return true
	default:
		return false
	}
}

// NewClient returns a Client. It never dials.
func NewClient(o Options) *Client {
	if o.APIURL == "" {
		o.APIURL = DefaultAPIURL
	}
	if o.APIURL[len(o.APIURL)-1] != '/' {
		o.APIURL += "/"
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: o.Timeout, Transport: telemetry.PingedTransport()}
	}
	return &Client{o: o, sleep: sleepCtx, ready: make(chan struct{})}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var (
	_ Poster = (*Client)(nil)
	_ Reader = (*Client)(nil)
)

// call is one Web API method with a JSON body; every call has its own deadline. A 429 waits for
// Retry-After (bounded) and tries again; a Slack refusal is an *Error carrying its code.
func (c *Client) call(ctx context.Context, method string, body any, out any) error {
	b, err := response.Marshal(body)
	if err != nil {
		return err
	}
	return c.send(ctx, method, "application/json; charset=utf-8", b, out)
}

// callForm is a method that takes application/x-www-form-urlencoded: Slack ignores JSON arguments on any
// method whose reference page does not list application/json, and answers as if none were sent.
func (c *Client) callForm(ctx context.Context, method string, v url.Values, out any) error {
	return c.send(ctx, method, "application/x-www-form-urlencoded", []byte(v.Encode()), out)
}

func (c *Client) send(ctx context.Context, method, ctype string, b []byte, out any) error {
	for attempt := 0; ; attempt++ {
		wait, err := c.once(ctx, method, ctype, b, out)
		if wait == 0 || attempt >= maxRateRetries {
			return err
		}
		if err := c.sleep(ctx, min(wait, maxRetryWait)); err != nil {
			return err
		}
	}
}

// once sends one request; wait > 0 asks the caller to retry after it (HTTP 429).
func (c *Client) once(ctx context.Context, method, ctype string, body []byte, out any) (wait time.Duration, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.o.APIURL+method, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("slack %s: %w", method, noURL(err))
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Authorization", "Bearer "+c.o.BotToken)
	resp, err := c.o.HTTPClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("slack %s: %w", method, noURL(err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return 0, fmt.Errorf("slack %s: %w", method, err)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		n, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return time.Duration(max(n, 1)) * time.Second, &Error{Code: "ratelimited"}
	}
	var env struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return 0, fmt.Errorf("slack %s: HTTP %d: %w", method, resp.StatusCode, err)
	}
	if !env.OK {
		return 0, &Error{Code: env.Error}
	}
	if out != nil {
		return 0, json.Unmarshal(raw, out)
	}
	return 0, nil
}

type messageBody struct {
	Channel     string `json:"channel"`
	TS          string `json:"ts,omitempty"`
	ThreadTS    string `json:"thread_ts,omitempty"`
	User        string `json:"user,omitempty"`
	Text        string `json:"text"`
	Blocks      any    `json:"blocks,omitempty"`
	UnfurlLinks *bool  `json:"unfurl_links,omitempty"`
	UnfurlMedia *bool  `json:"unfurl_media,omitempty"`
}

func bodyOf(m Message, withTS bool) messageBody {
	b := messageBody{Channel: m.Channel, ThreadTS: m.ThreadTS, User: m.User, Text: m.Text, Blocks: m.Blocks}
	if withTS {
		b.TS, b.ThreadTS = m.TS, ""
	}
	if m.NoUnfurl {
		off := false
		b.UnfurlLinks = &off
	}
	if m.NoUnfurlMedia {
		off := false
		b.UnfurlMedia = &off
	}
	return b
}

// Post is chat.postMessage.
func (c *Client) Post(ctx context.Context, m Message) (string, error) {
	var out struct {
		TS string `json:"ts"`
	}
	err := c.call(ctx, "chat.postMessage", bodyOf(m, false), &out)
	return out.TS, err
}

// Update is chat.update.
func (c *Client) Update(ctx context.Context, m Message) error {
	return c.call(ctx, "chat.update", bodyOf(m, true), nil)
}

// Ephemeral is chat.postEphemeral.
func (c *Client) Ephemeral(ctx context.Context, m Message) error {
	return c.call(ctx, "chat.postEphemeral", bodyOf(m, false), nil)
}

// Delete is chat.delete.
func (c *Client) Delete(ctx context.Context, channel, ts string) error {
	return c.callForm(ctx, "chat.delete", url.Values{"channel": {channel}, "ts": {ts}}, nil)
}

// React is reactions.add; an emoji already on the message is not a failure.
func (c *Client) React(ctx context.Context, channel, ts, emoji string) error {
	err := c.callForm(ctx, "reactions.add", url.Values{"channel": {channel}, "timestamp": {ts}, "name": {emoji}}, nil)
	if Is(err, "already_reacted") {
		return nil
	}
	return err
}

// Replies is conversations.replies, every page up to RepliesPages.
func (c *Client) Replies(ctx context.Context, channel, threadTS string) ([]Reply, error) {
	var all []Reply
	cursor := ""
	for page := 0; page < RepliesPages; page++ {
		got, next, err := c.repliesPage(ctx, channel, threadTS, repliesPageSize, cursor)
		if err != nil {
			return nil, err
		}
		all = append(all, got...)
		if cursor = next; cursor == "" {
			break
		}
	}
	return all, nil
}

// Message is conversations.replies with limit 1, one call (TS commands.ts read a ✅'s target so).
func (c *Client) Message(ctx context.Context, channel, ts string) (Reply, error) {
	got, _, err := c.repliesPage(ctx, channel, ts, 1, "")
	if err != nil || len(got) == 0 {
		return Reply{}, err
	}
	return got[0], nil
}

func (c *Client) repliesPage(ctx context.Context, channel, ts string, limit int, cursor string) ([]Reply, string, error) {
	req := url.Values{"channel": {channel}, "ts": {ts}, "limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		req.Set("cursor", cursor)
	}
	var out struct {
		Messages []struct {
			TS       string `json:"ts"`
			ThreadTS string `json:"thread_ts"`
			User     string `json:"user"`
			BotID    string `json:"bot_id"`
			Text     string `json:"text"`
		} `json:"messages"`
		Meta struct {
			Next string `json:"next_cursor"`
		} `json:"response_metadata"`
	}
	if err := c.callForm(ctx, "conversations.replies", req, &out); err != nil {
		return nil, "", err
	}
	got := make([]Reply, 0, len(out.Messages))
	for _, m := range out.Messages {
		got = append(got, Reply{TS: m.TS, ThreadTS: m.ThreadTS, User: m.User, BotID: m.BotID, Text: m.Text})
	}
	return got, out.Meta.Next, nil
}

// UserInfo is users.info.
func (c *Client) UserInfo(ctx context.Context, userID string) (User, error) {
	var out struct {
		User struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			RealName string `json:"real_name"`
			Deleted  bool   `json:"deleted"`
			Profile  struct {
				RealName    string `json:"real_name"`
				DisplayName string `json:"display_name"`
				Title       string `json:"title"`
			} `json:"profile"`
		} `json:"user"`
	}
	if err := c.callForm(ctx, "users.info", url.Values{"user": {userID}}, &out); err != nil {
		return User{}, err
	}
	u := out.User
	return User{ID: u.ID, Name: u.Name, RealName: firstNonEmpty(u.Profile.RealName, u.RealName), DisplayName: u.Profile.DisplayName,
		Title: u.Profile.Title, Deleted: u.Deleted}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Upload is the external upload flow: a URL, the bytes, then the share into the channel or thread.
func (c *Client) Upload(ctx context.Context, f File) error {
	var up struct {
		URL string `json:"upload_url"`
		ID  string `json:"file_id"`
	}
	form := url.Values{"filename": {f.Filename}, "length": {strconv.Itoa(len(f.Content))}}
	if err := c.callForm(ctx, "files.getUploadURLExternal", form, &up); err != nil {
		return err
	}
	if err := c.put(ctx, up.URL, f.Content); err != nil {
		return err
	}
	files, _ := json.Marshal([]map[string]string{{"id": up.ID, "title": firstNonEmpty(f.Title, f.Filename)}})
	done := url.Values{"files": {string(files)}, "channel_id": {f.Channel}}
	if f.ThreadTS != "" {
		done.Set("thread_ts", f.ThreadTS)
	}
	if f.InitialComment != "" {
		done.Set("initial_comment", f.InitialComment)
	}
	return c.callForm(ctx, "files.completeUploadExternal", done, nil)
}

func (c *Client) put(ctx context.Context, u string, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("slack upload: %w", noURL(err))
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.o.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("slack upload: %w", noURL(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return errors.New("slack upload: HTTP " + resp.Status)
	}
	return nil
}

// noURL drops the URL a *url.Error carries: the pre-signed upload URL is a short-lived credential and
// must not reach an error string or a log. The cause (timeout, refused, canceled) stays.
func noURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
