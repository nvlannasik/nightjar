package slackx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/slack-go/slack/socketmode"
)

type recHandler struct {
	mu       sync.Mutex
	mentions []Mention
	reacts   []Reaction
	actions  []Action
	panicOn  string
	seen     chan struct{}
}

func (h *recHandler) note() { h.seen <- struct{}{} }

func (h *recHandler) Mention(_ context.Context, m Mention) {
	h.mu.Lock()
	h.mentions = append(h.mentions, m)
	h.mu.Unlock()
	h.note()
	if m.Text == h.panicOn {
		panic("boom")
	}
}

func (h *recHandler) Reaction(_ context.Context, r Reaction) {
	h.mu.Lock()
	h.reacts = append(h.reacts, r)
	h.mu.Unlock()
	h.note()
}

func (h *recHandler) Action(_ context.Context, a Action) {
	h.mu.Lock()
	h.actions = append(h.actions, a)
	h.mu.Unlock()
	h.note()
}

// socketServer is Slack's side: apps.connections.open hands out its own websocket, which says hello,
// sends the envelopes and records the ids that were acknowledged.
func socketServer(t *testing.T, envelopes []string) (api *slackAPI, acked func() []string) {
	t.Helper()
	api = newAPI(t)
	var mu sync.Mutex
	var ids []string
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteJSON(map[string]any{"type": "hello", "num_connections": 1, "connection_info": map[string]string{"app_id": "A1"}})
		for _, e := range envelopes {
			_ = c.WriteMessage(websocket.TextMessage, []byte(e))
		}
		for {
			var ack struct {
				EnvelopeID string `json:"envelope_id"`
			}
			if c.ReadJSON(&ack) != nil {
				return
			}
			mu.Lock()
			ids = append(ids, ack.EnvelopeID)
			mu.Unlock()
		}
	}))
	t.Cleanup(ws.Close)
	api.reply["apps.connections.open"] = func(int, string) (int, string) {
		return 200, `{"ok":true,"url":"ws` + strings.TrimPrefix(ws.URL, "http") + `"}`
	}
	return api, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ids...)
	}
}

func env(id, typ string, payload any) string {
	b, _ := json.Marshal(map[string]any{"type": typ, "envelope_id": id, "payload": payload, "accepts_response_payload": false})
	return string(b)
}

func TestRunAcksEveryEnvelopeDispatchesAndStopsClean(t *testing.T) {
	envs := []string{
		env("e1", "events_api", map[string]any{"event": map[string]any{"type": "app_mention", "user": "U1", "channel": "C1", "ts": "1.1", "thread_ts": "0.9", "text": "<@B> status"}}),
		env("e2", "events_api", map[string]any{"event": map[string]any{"type": "reaction_added", "user": "U2", "reaction": "white_check_mark", "item": map[string]any{"type": "message", "channel": "C1", "ts": "2.2"}}}),
		env("e3", "interactive", map[string]any{"type": "block_actions", "user": map[string]string{"id": "U3"},
			"container": map[string]string{"channel_id": "C9", "message_ts": "3.3"},
			"message":   map[string]any{"ts": "3.3", "thread_ts": "3.0", "text": "plain", "blocks": []any{map[string]any{"text": map[string]string{"text": "first block"}}}},
			"actions":   []any{map[string]string{"action_id": "rca_confirm", "value": "42"}}}),
		env("e4", "events_api", map[string]any{"event": map[string]any{"type": "app_mention", "user": "U1", "channel": "C1", "ts": "4.4", "text": "panic"}}),
		env("e5", "events_api", map[string]any{"event": map[string]any{"type": "channel_rename"}}), // acked, ignored
	}
	api, acked := socketServer(t, envs)
	h := &recHandler{panicOn: "panic", seen: make(chan struct{}, 8)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- api.client(0).Run(ctx, h) }()
	for range 4 {
		select {
		case <-h.seen:
		case <-time.After(10 * time.Second):
			t.Fatal("events did not arrive")
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(acked()) < 5 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run on a cancelled ctx returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
	if got := strings.Join(acked(), ","); !strings.Contains(got, "e1") || len(acked()) != 5 {
		t.Errorf("acked %v: every envelope, the ignored one too", acked())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// Each event runs on its own goroutine: the two mentions arrive in either order.
	status := Mention{User: "U1", Channel: "C1", TS: "1.1", ThreadTS: "0.9", Text: "<@B> status"}
	if len(h.mentions) != 2 || (h.mentions[0] != status && h.mentions[1] != status) {
		t.Errorf("mentions %+v", h.mentions)
	}
	if len(h.reacts) != 1 || h.reacts[0] != (Reaction{User: "U2", Name: "white_check_mark", ItemType: "message", Channel: "C1", TS: "2.2"}) {
		t.Errorf("reactions %+v", h.reacts)
	}
	if len(h.actions) != 1 || h.actions[0] != (Action{ID: "rca_confirm", Value: "42", User: "U3", Channel: "C9", TS: "3.3", ThreadTS: "3.0", Text: "first block"}) {
		t.Errorf("actions %+v", h.actions)
	}
	// Run left no socket-mode goroutine behind.
	for i := 0; i < 200; i++ {
		buf := make([]byte, 1<<20)
		if !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "slack-go/slack/socketmode") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("a socket-mode goroutine outlived Run")
}

func TestRunReturnsAnErrorWhenSlackRefusesTheToken(t *testing.T) {
	api := newAPI(t)
	api.reply["apps.connections.open"] = func(int, string) (int, string) { return 200, `{"ok":false,"error":"invalid_auth"}` }
	err := api.client(0).Run(context.Background(), &recHandler{seen: make(chan struct{}, 1)})
	if err == nil || !strings.Contains(err.Error(), "invalid_auth") {
		t.Fatalf("err %v", err)
	}
}

// The first "connected" event makes the client Ready and logs it; nothing later undoes it (slack-go
// reconnects on its own, and a readiness probe must not flap).
func TestConnectedIsSticky(t *testing.T) {
	c := NewClient(Options{BotToken: "x"})
	if c.Connected() {
		t.Fatal("connected before any event")
	}
	ctx := context.Background()
	c.dispatch(ctx, nil, nil, nil, socketmode.Event{Type: socketmode.EventTypeConnected})
	c.dispatch(ctx, nil, nil, nil, socketmode.Event{Type: socketmode.EventTypeConnected}) // a reconnect: no double close
	c.dispatch(ctx, nil, nil, nil, socketmode.Event{Type: socketmode.EventTypeConnectionError})
	c.dispatch(ctx, nil, nil, nil, socketmode.Event{Type: socketmode.EventTypeDisconnect})
	select {
	case <-c.Ready():
	default:
		t.Fatal("Ready not closed after connected")
	}
	if !c.Connected() {
		t.Fatal("a later disconnect reset Connected")
	}
}
