package app

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	napi "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// fakeMCP is a streamable-HTTP MCP server with two read tools; Close it to make the agent's pings fail.
func fakeMCP(t *testing.T) *httptest.Server {
	t.Helper()
	return fakeMCPAnswering(t, map[string]string{"k8s_list_pods": "[]", "alertmanager_get_alerts": "[]"})
}

// fakeMCPAnswering is fakeMCP with its own tools, each answering its text.
func fakeMCPAnswering(t *testing.T, tools map[string]string) *httptest.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	for name, text := range tools {
		s.AddTool(&mcp.Tool{Name: name, Description: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
			})
	}
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		// the production options (internal/mcpserver/transport): MCP 2026-07-28, where ping was removed
		&mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv
}

// closedPort is a localhost port nothing listens on: a dial is refused at once.
func closedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	_ = l.Close()
	return port
}

// env is the dev agent's environment with nothing optional: socket-mode Slack, the HTTP MCP server,
// an OpenAI-compatible backend nobody answers, no Postgres, no Valkey, GitOps off. Every variable the
// cases touch is set here, so the developer's own environment never leaks in.
func env(t *testing.T, mcpURL string, overrides map[string]string) config.Config {
	t.Helper()
	vars := map[string]string{
		"SLACK_BOT_TOKEN": "xoxb-test", "SLACK_APP_TOKEN": "xapp-test", "SLACK_ALERT_CHANNEL": "C-ALERTS",
		"SLACK_ALLOWED_USERS": "", "ALERT_WEBHOOK_TOKEN": "hook-secret",
		"MCP_TRANSPORT": "http", "MCP_HTTP_URL": mcpURL, "MCP_AUTH_TOKEN": "",
		"MCP_LOCAL_CLUSTER": "", "MCP_SQS_CLUSTERS": "", "MCP_HTTP_CLUSTERS": "",
		"LLM_PROVIDER": "openai-compatible", "OPENAI_COMPATIBLE_BASE_URL": "http://127.0.0.1:" + closedPort(t),
		"DB_HOST": "", "MEMORY_BACKEND": "inmemory", "GITOPS_REMEDIATION_ENABLED": "", "GITOPS_MODE": "worker",
		"GITOPS_REPO": "", "GITHUB_TOKEN": "", "GITHUB_APP_ID": "", "VM_AGENT_TOKENS": "",
		"LLM_MASK_IDENTIFIERS": "", "TRACE_ENABLED": "", "LLM_ROUTE_HEAVY": "", "LLM_ROUTE_LIGHT": "",
		"LLM_BACKEND_1_NAME": "", "LLM_BACKEND_1_KIND": "",
	}
	for k, v := range overrides {
		vars[k] = v
	}
	for k, v := range vars {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// fakeSlack is the Slack client: the recording Fake, and a socket loop that only waits for its ctx.
type fakeSlack struct{ *slackx.Fake }

func (fakeSlack) Run(ctx context.Context, _ slackx.Handler) error { <-ctx.Done(); return nil }

// connected is a socket that already connected: most tests are not about readiness.
var connected = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

func (fakeSlack) Ready() <-chan struct{} { return connected }

func external(sl *slackx.Fake) External {
	return External{HTTP: &http.Client{Timeout: 5 * time.Second}, Slack: fakeSlack{sl}, Getenv: os.Getenv}
}

// logs captures the default logger for one test.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.Write(p) }

func (l *logs) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.buf.String(), s)
}

func captureLogs(t *testing.T) *logs {
	t.Helper()
	l := &logs{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(l, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return l
}

// build is Build that fails the test; the agent's clients are closed at the end.
func build(t *testing.T, cfg config.Config, ext External) *Agent {
	t.Helper()
	a, err := Build(context.Background(), cfg, ext)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(a.closeClients)
	return a
}

// echoSQS answers every request at once on the response queue its request queue belongs to, and
// counts the response-queue lookups: one lookup per queue is one dispatcher per queue.
type echoSQS struct {
	mu        sync.Mutex
	lookups   map[string]int
	sent      []string
	responses map[string]chan types.Message // response queue name -> replies
	inFlight  map[string]types.Message      // receipt -> received, until deleted or released
}

func newEchoSQS() *echoSQS {
	return &echoSQS{lookups: map[string]int{}, inFlight: map[string]types.Message{}, responses: map[string]chan types.Message{
		"llm-response.fifo": make(chan types.Message, 16), "devops-mcp-response.fifo": make(chan types.Message, 16)}}
}

var _ napi.SQSAPI = (*echoSQS)(nil)

func queueName(url *string) string { return strings.TrimPrefix(aws.ToString(url), "https://sqs.test/") }

func (e *echoSQS) GetQueueUrl(_ context.Context, in *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	e.mu.Lock()
	e.lookups[aws.ToString(in.QueueName)]++
	e.mu.Unlock()
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("https://sqs.test/" + aws.ToString(in.QueueName))}, nil
}

func (e *echoSQS) lookupsOf(q string) int { e.mu.Lock(); defer e.mu.Unlock(); return e.lookups[q] }

func (e *echoSQS) sentTo() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.sent...)
}

// reply is what each request queue's consumer answers, and on which response queue.
func reply(queue string) (respQueue, response string) {
	switch queue {
	case "gitops-request.fifo":
		return "llm-response.fifo", `{"ok":true,"op":"history","commits":[]}`
	case "stg-request.fifo":
		return "devops-mcp-response.fifo", `{"tools":[]}`
	}
	return "llm-response.fifo", `{"content":[{"type":"text","text":"ok"}],"stopReason":"end_turn"}`
}

func (e *echoSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	q := queueName(in.QueueUrl)
	var body struct {
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal([]byte(aws.ToString(in.MessageBody)), &body)
	respQ, resp := reply(q)
	e.mu.Lock()
	e.sent = append(e.sent, q)
	e.mu.Unlock()
	e.responses[respQ] <- types.Message{Body: aws.String(`{"requestId":"` + body.RequestID + `","response":` + resp + `}`),
		ReceiptHandle: aws.String("r-" + body.RequestID)}
	return &sqs.SendMessageOutput{}, nil
}

func (e *echoSQS) ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	select {
	case m := <-e.responses[queueName(in.QueueUrl)]:
		e.mu.Lock()
		e.inFlight[aws.ToString(m.ReceiptHandle)] = m
		e.mu.Unlock()
		return &sqs.ReceiveMessageOutput{Messages: []types.Message{m}}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(50 * time.Millisecond):
		return &sqs.ReceiveMessageOutput{}, nil
	}
}

func (e *echoSQS) CreateQueue(context.Context, *sqs.CreateQueueInput, ...func(*sqs.Options)) (*sqs.CreateQueueOutput, error) {
	return &sqs.CreateQueueOutput{}, nil
}

func (e *echoSQS) DeleteMessage(context.Context, *sqs.DeleteMessageInput, ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	return &sqs.DeleteMessageOutput{}, nil
}

// ChangeMessageVisibility is a dispatcher releasing another one's reply: it is visible again at once.
func (e *echoSQS) ChangeMessageVisibility(_ context.Context, in *sqs.ChangeMessageVisibilityInput, _ ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error) {
	e.mu.Lock()
	m, ok := e.inFlight[aws.ToString(in.ReceiptHandle)]
	delete(e.inFlight, aws.ToString(in.ReceiptHandle))
	e.mu.Unlock()
	if ok {
		e.responses[queueName(in.QueueUrl)] <- m
	}
	return &sqs.ChangeMessageVisibilityOutput{}, nil
}

func (e *echoSQS) GetQueueAttributes(context.Context, *sqs.GetQueueAttributesInput, ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error) {
	return &sqs.GetQueueAttributesOutput{}, nil
}

func (e *echoSQS) SetQueueAttributes(context.Context, *sqs.SetQueueAttributesInput, ...func(*sqs.Options)) (*sqs.SetQueueAttributesOutput, error) {
	return &sqs.SetQueueAttributesOutput{}, nil
}
