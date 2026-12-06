package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// flaky answers the given statuses in order, then 200; it records hits, user agents and Retry-After handling.
func flaky(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32, *[]string) {
	t.Helper()
	var n atomic.Int32
	var uas []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		uas = append(uas, r.UserAgent())
		_, _ = io.ReadAll(r.Body)
		if i < len(statuses) {
			if statuses[i] == 429 {
				w.Header().Set("Retry-After-Ms", "7")
			}
			w.WriteHeader(statuses[i])
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}],"content":[{"type":"text","text":"ok"}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &n, &uas
}

func recordSleeps(t *testing.T) *[]time.Duration {
	t.Helper()
	var got []time.Duration
	old := sleep
	sleep = func(_ context.Context, d time.Duration) error { got = append(got, d); return nil }
	t.Cleanup(func() { sleep = old })
	return &got
}

func TestOpenAIRetriesTransientStatuses(t *testing.T) {
	sleeps := recordSleeps(t)
	srv, n, _ := flaky(t, 503, 429)
	got, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil)
	if err != nil || got.Content[0].Text != "ok" || n.Load() != 3 {
		t.Fatalf("err %v hits %d", err, n.Load())
	}
	if len(*sleeps) != 2 || (*sleeps)[0] < 375*time.Millisecond || (*sleeps)[0] > 500*time.Millisecond || (*sleeps)[1] != 7*time.Millisecond {
		t.Errorf("backoff %v: want ~0.5s then Retry-After-ms 7ms", *sleeps)
	}
}

func TestOpenAIGivesUpAfterTwoRetries(t *testing.T) {
	recordSleeps(t)
	srv, n, _ := flaky(t, 500, 500, 500, 500)
	if _, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil); err == nil || !strings.Contains(err.Error(), "500") || n.Load() != 3 {
		t.Errorf("err %v hits %d", err, n.Load())
	}
}

func TestOpenAIDoesNotRetry400(t *testing.T) {
	srv, n, _ := flaky(t, 400)
	if _, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil); err == nil || n.Load() != 1 {
		t.Errorf("err %v hits %d", err, n.Load())
	}
}

func TestAnthropicDoesNotRetry(t *testing.T) {
	srv, n, _ := flaky(t, 503)
	if _, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil); err == nil || n.Load() != 1 {
		t.Errorf("err %v hits %d", err, n.Load())
	}
}

func TestRetryAfterSeconds(t *testing.T) {
	h := http.Header{"Retry-After": []string{"2"}}
	if d := backoff(0, h); d != 2*time.Second {
		t.Errorf("got %v", d)
	}
	if d := backoff(5, http.Header{}); d > 8*time.Second || d < 6*time.Second {
		t.Errorf("capped backoff %v", d)
	}
}

func TestTransportErrorHasNoHost(t *testing.T) {
	recordSleeps(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	_, err := OpenAIChat(context.Background(), nil, url, "k", Options{Model: "m"}, "s", nil, nil)
	host := strings.TrimPrefix(url, "http://")
	if err == nil || strings.Contains(err.Error(), host) || strings.Contains(err.Error(), "http://") || strings.Contains(err.Error(), "chat/completions") {
		t.Errorf("err = %v", err)
	}
}

func TestEveryRequestHasUserAgent(t *testing.T) {
	srv, _, uas := flaky(t)
	ctx := context.Background()
	_, _ = OpenAIChat(ctx, srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil)
	_, _ = AnthropicMessages(ctx, srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil)
	if len(*uas) != 2 || (*uas)[0] != "nightjar" || (*uas)[1] != "nightjar" {
		t.Errorf("user agents %v", *uas)
	}
}

// Known, accepted divergence: Go sorts map keys, TS keeps insertion order. Same JSON value.
func TestUnsortedInputKeysAreTheSameJSONValue(t *testing.T) {
	in := map[string]any{"zeta": 1, "alpha": map[string]any{"y": 2, "b": 3}}
	out := ToOpenAIMessages("", []Message{{Role: "assistant", Content: Content{Blocks: []ContentBlock{{Type: "tool_use", ID: "c", Name: "t", Input: in}}}}})
	sameJSON(t, []byte(out[1].ToolCalls[0].Function.Arguments), []byte(`{"zeta":1,"alpha":{"y":2,"b":3}}`))
	srv, _, _ := capture(t, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"t","arguments":"{\"zeta\":1,\"alpha\":{\"y\":2,\"b\":3}}"}}]}}]}`)
	got, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := response.Marshal(got.Content[0].Input)
	sameJSON(t, b, []byte(`{"zeta":1,"alpha":{"y":2,"b":3}}`))
}
