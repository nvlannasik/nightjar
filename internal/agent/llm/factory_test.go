package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm/backend"
	napi "github.com/nvlannasik/nightjar/pkg/aws"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

type recorder struct {
	mu     sync.Mutex
	bodies []string
}

func (r *recorder) add(b string) { r.mu.Lock(); r.bodies = append(r.bodies, b); r.mu.Unlock() }
func (r *recorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodies[len(r.bodies)-1]
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// openaiServer answers every chat call by echoing the last user text back with "ok:".
func openaiServer(rec *recorder) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.add(string(b))
		var req struct{ Messages []struct{ Content string } }
		_ = json.Unmarshal(b, &req)
		out := map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "ok:" + req.Messages[len(req.Messages)-1].Content}}}}
		_ = json.NewEncoder(w).Encode(out)
	}))
}

func ask(t *testing.T, c Client) Response {
	t.Helper()
	res, err := c.Chat(context.Background(), []wire.Message{{Role: "user", Content: wire.Content{Text: "pod 10.42.2.152 down"}}}, nil, "sys")
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func baseCfg(provider string, mask bool) config.Config {
	return config.Config{MaskIdentifiers: mask, LLM: config.LLM{Provider: provider, MaxTokens: 100, ClaudeAPIKey: "ant-key", ClaudeModel: "claude-x",
		RouterFailureThreshold: 2, RouterCooloff: time.Minute, RouterDescend: "credit"}}
}

func TestNewClientProviders(t *testing.T) {
	rec := &recorder{}
	srv := openaiServer(rec)
	defer srv.Close()
	for _, mask := range []bool{true, false} {
		// openai-compatible
		cfg := baseCfg("openai-compatible", mask)
		cfg.LLM.OpenAIBaseURL, cfg.LLM.OpenAIAPIKey, cfg.LLM.OpenAIModel = srv.URL, "k", "m"
		c, err := NewClient(cfg, BuildDeps{HTTP: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		res := ask(t, c)
		if res.Content[0].Text != "ok:pod 10.42.2.152 down" || res.Backend != "" {
			t.Errorf("mask=%v openai: %+v", mask, res)
		}
		if got := strings.Contains(rec.last(), "10.42.2.152"); got == mask {
			t.Errorf("mask=%v: body carried the IP in clear = %v", mask, got)
		}

		// claude, through a fake transport
		var sent string
		hc := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			sent = string(b)
			body := `{"content":[{"type":"text","text":"seen ` + extractIP(sent) + `"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		c, err = NewClient(baseCfg("claude", mask), BuildDeps{HTTP: hc})
		if err != nil {
			t.Fatal(err)
		}
		if res = ask(t, c); res.Content[0].Text != "seen 10.42.2.152" || strings.Contains(sent, "10.42.2.152") == mask {
			t.Errorf("mask=%v claude: %q sent=%s", mask, res.Content[0].Text, sent)
		}

		// private-llm: the request must go out on the configured queue
		q := &queueSpy{}
		cfg = baseCfg("private-llm", mask)
		cfg.LLM.SQS = config.LLMSQS{RequestQueue: "llm-request.fifo", Timeout: time.Second}
		d := sqsrpc.NewDispatcher(q, "llm-response.fifo", sqsrpc.Options{PollWaitSeconds: 1})
		defer d.Shutdown()
		c, err = NewClient(cfg, BuildDeps{Dispatcher: d})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Chat(context.Background(), nil, nil, "")
		if q.name != "llm-request.fifo" {
			t.Errorf("mask=%v private asked for queue %q", mask, q.name)
		}
	}
}

func extractIP(s string) string {
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '"' || r == ',' }) {
		if strings.HasPrefix(tok, "ip-") {
			return tok // the masked form: the "model" echoes what it saw
		}
		if strings.HasPrefix(tok, "10.42") {
			return tok
		}
	}
	return ""
}

func TestNewClientUnknownProvider(t *testing.T) {
	_, err := NewClient(baseCfg("bedrock", true), BuildDeps{})
	want := `LLM_PROVIDER="bedrock" is not a known provider (claude, openai-compatible, private-llm, router)`
	if err == nil || err.Error() != want {
		t.Fatalf("got %v", err)
	}
}

func TestNewClientRouter(t *testing.T) {
	rec := &recorder{}
	srv := openaiServer(rec)
	defer srv.Close()
	env := map[string]string{"LLM_BACKEND_1_NAME": "main", "LLM_BACKEND_1_KIND": "openai-compatible", "LLM_BACKEND_1_MODEL": "qwen", "LLM_BACKEND_1_BASE_URL": srv.URL, "LLM_BACKEND_1_KEY": "k", "LLM_ROUTE_HEAVY": "main"}
	c, err := NewClient(baseCfg("router", true), BuildDeps{HTTP: srv.Client(), Getenv: func(k string) string { return env[k] }})
	if err != nil {
		t.Fatal(err)
	}
	res := ask(t, c)
	if res.Backend != "main" || res.Model != "qwen" || res.Route != RouteHeavy || res.Content[0].Text != "ok:pod 10.42.2.152 down" {
		t.Errorf("router answer %+v", res)
	}
	if strings.Contains(rec.last(), "10.42.2.152") {
		t.Error("router path sent the IP in clear")
	}
	// a bad registry stops boot with the registry's own text
	if _, err := NewClient(baseCfg("router", true), BuildDeps{Getenv: func(string) string { return "" }}); err == nil || !strings.Contains(err.Error(), "requires at least LLM_BACKEND_1_NAME") {
		t.Errorf("got %v", err)
	}
}

// queueSpy is an SQS that remembers which queue was resolved and fails the send.
type queueSpy struct {
	napi.SQSAPI
	name string
}

func (q *queueSpy) GetQueueUrl(_ context.Context, in *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	q.name = *in.QueueName
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("https://sqs.eu-west-1.example/111122223333/" + *in.QueueName)}, nil
}

func (q *queueSpy) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	return nil, errors.New("operation error SQS: SendMessage, https response error: no route to " + *in.QueueUrl)
}

// TestScrubbedFailureText: a backend's key, base URL and queue URL never reach the router's error or
// the Slack line, and the typed causes still answer errors.As / errors.Is.
func TestScrubbedFailureText(t *testing.T) {
	const key = "sk-live-0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad key "+key+" for "+"http://"+r.Host+"/v1/chat/completions", http.StatusUnauthorized)
	}))
	defer srv.Close()
	d := sqsrpc.NewDispatcher(&queueSpy{}, "llm-response.fifo", sqsrpc.Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	specs := []Spec{
		{Name: "api", Kind: KindOpenAI, Model: "m", APIKey: key, BaseURL: srv.URL},
		{Name: "priv", Kind: KindPrivate, RequestQueue: "secret-worker-queue.fifo"},
	}
	bs := BuildBackends(specs, BuildDeps{HTTP: srv.Client(), Dispatcher: d, DefaultMaxTokens: 10, SQS: config.LLMSQS{Timeout: time.Second}})
	r := router(t, bs, []string{"api", "priv"}, nil, nil, NewHealth(0, 0, time.Now), "")
	_, err := r.Chat(context.Background(), nil, nil, "sys")
	if err == nil {
		t.Fatal("expected failure")
	}
	secrets := []string{key, srv.URL, strings.TrimPrefix(srv.URL, "http://"), "secret-worker-queue", "sqs.eu-west-1.example", "111122223333"}
	for _, got := range []string{err.Error(), UserFacingError(err, WorkAlert)} {
		for _, s := range secrets {
			if strings.Contains(got, s) {
				t.Errorf("%q leaks %q", got, s)
			}
		}
	}
	if !strings.Contains(err.Error(), "api: OpenAI API 401: bad key "+redacted) {
		t.Errorf("the HTTP failure kept no shape: %v", err)
	}
	var he *wire.HTTPError
	_, e1 := bs["api"].Chat(context.Background(), nil, nil, "sys")
	if !errors.As(e1, &he) || he.Status != 401 || strings.Contains(he.Body, key) {
		t.Errorf("errors.As(HTTPError) = %+v", he)
	}
}

func TestScrubKeepsCancelAndNeverReplacesEmpty(t *testing.T) {
	boom := errors.New("plain failure: none of this is secret")
	inner := fakeBackend{func() error { return boom }}
	for _, b := range []backend.Backend{scrub(inner, "", "", ""), scrub(inner, "none", "", "")} {
		if _, err := b.Chat(context.Background(), nil, nil, ""); err != boom {
			t.Errorf("empty or default secrets must change nothing: %v", err)
		}
	}
	cancelled := scrub(fakeBackend{func() error { return context.Canceled }}, "key-123", "http://h.example", "")
	if _, err := cancelled.Chat(context.Background(), nil, nil, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("Unwrap lost the cause: %v", err)
	}
}

type fakeBackend struct{ err func() error }

func (f fakeBackend) Chat(context.Context, []wire.Message, []wire.ToolDefinition, string) (wire.Response, error) {
	return wire.Response{}, f.err()
}
func (fakeBackend) MaxTokens() int { return 1 }
func (fakeBackend) Model() string  { return "" }

func (*queueSpy) ReceiveMessage(c context.Context, _ *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	select {
	case <-c.Done():
		return nil, c.Err()
	case <-time.After(5 * time.Millisecond):
	}
	return &sqs.ReceiveMessageOutput{}, nil
}

func TestNewClientPrivateWithoutDispatcherIsABootError(t *testing.T) {
	cfg := baseCfg("private-llm", true)
	cfg.LLM.SQS = config.LLMSQS{RequestQueue: "q.fifo", Timeout: time.Second}
	if _, err := NewClient(cfg, BuildDeps{}); err == nil || !strings.Contains(err.Error(), "Dispatcher is nil") {
		t.Fatalf("single: %v", err)
	}
	env := map[string]string{"LLM_BACKEND_1_NAME": "p", "LLM_BACKEND_1_KIND": "private-llm", "LLM_BACKEND_1_MODEL": "m", "LLM_ROUTE_HEAVY": "p"}
	_, err := NewClient(baseCfg("router", true), BuildDeps{Getenv: func(k string) string { return env[k] }})
	if err == nil || !strings.Contains(err.Error(), `backend "p"`) || !strings.Contains(err.Error(), "Dispatcher is nil") {
		t.Fatalf("router: %v", err)
	}
}

func TestNewClientSettingsComeFromCfgNotDeps(t *testing.T) {
	q := &queueSpy{}
	cfg := baseCfg("private-llm", false)
	cfg.LLM.SQS = config.LLMSQS{RequestQueue: "cfg.fifo", Timeout: time.Second}
	d := sqsrpc.NewDispatcher(q, "llm-response.fifo", sqsrpc.Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	// a partly filled deps.SQS (Timeout 0) must not win over cfg
	c, err := NewClient(cfg, BuildDeps{Dispatcher: d, SQS: config.LLMSQS{RequestQueue: "deps.fifo"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Chat(context.Background(), nil, nil, "")
	if q.name != "cfg.fifo" {
		t.Fatalf("queue %q, want cfg.fifo", q.name)
	}
}

func TestNewClientUnknownProviderInterpolatesRaw(t *testing.T) { // TS: `LLM_PROVIDER="${unknown}"`, no escaping
	_, err := NewClient(baseCfg(`bed\rock`, true), BuildDeps{})
	if err == nil || !strings.HasPrefix(err.Error(), `LLM_PROVIDER="bed\rock" is not`) {
		t.Fatalf("got %v", err)
	}
}

type rawErr struct{ secret string }

func (e *rawErr) Error() string { return "boom " + e.secret }

func TestScrubbedErrorDoesNotExposeInnerTypes(t *testing.T) {
	inner := &rawErr{secret: "sk-live"}
	err := &scrubbedError{err: inner, msg: "boom [redacted]", clean: func(s string) string { return s }}
	var re *rawErr
	if errors.As(err, &re) {
		t.Error("errors.As reached the raw inner error")
	}
	if !errors.Is(err, inner) {
		t.Error("errors.Is must still see the inner error")
	}
}
