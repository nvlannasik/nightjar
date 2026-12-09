package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

// Private is a model behind the llm-worker: the request goes out on its own queue, the reply comes back
// on the one response queue the shared Dispatcher polls (TS SQSLLMClient, one loop per client there).
type Private struct {
	d         *sqsrpc.Dispatcher
	queue     string
	timeout   time.Duration
	maxTokens int
}

func NewPrivate(d *sqsrpc.Dispatcher, requestQueue string, timeout time.Duration, maxTokens int) *Private {
	return &Private{d: d, queue: requestQueue, timeout: timeout, maxTokens: maxTokens}
}

func (p *Private) MaxTokens() int { return p.maxTokens }

// Model is "": a private-llm has no configured model, the worker decides.
func (*Private) Model() string { return "" }

func (p *Private) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (wire.Response, error) {
	log := logger.FromContext(ctx)
	trace := logger.CorrelationID(ctx)
	if msgs == nil {
		msgs = []wire.Message{} // the worker's parser wants arrays, never null
	}
	if tools == nil {
		tools = []wire.ToolDefinition{}
	}
	build := func(id string) any {
		log.Info("[sqs-llm] request", "requestId", id, "traceId", trace, "msgs", len(msgs), "tools", len(tools))
		return sqsllm.Request{RequestID: id, Messages: msgs, Tools: tools, SystemPrompt: system, TraceID: trace}
	}
	raw, err := p.d.Request(ctx, p.queue, build, p.timeout, "llm")
	if err != nil {
		return wire.Response{}, p.wordError(log, err)
	}
	var res wire.Response
	if err := json.Unmarshal(raw, &res); err != nil {
		return wire.Response{}, fmt.Errorf("LLM worker returned an unreadable response: %w", err)
	}
	if res.Content == nil {
		res.Content = []wire.ContentBlock{} // TS hands the loop an array
	}
	return res, nil
}

// wordError gives the dispatcher's typed errors the TS texts. Anything else (a cancelled ctx, a
// queue lookup) passes through as it is.
func (p *Private) wordError(log *slog.Logger, err error) error {
	var e *sqsrpc.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Kind {
	case sqsrpc.ErrRemote:
		log.Warn("[sqs-llm] worker error", "requestId", e.RequestID, "err", e.Msg)
		return fmt.Errorf("LLM worker error: %s", e.Msg)
	case sqsrpc.ErrEmptyEnvelope:
		log.Error("[sqs-llm] empty envelope (no response, no error)", "requestId", e.RequestID)
		return fmt.Errorf("LLM worker returned an empty envelope for requestId=%s", e.RequestID)
	case sqsrpc.ErrTimeout:
		return errors.New(p.timeoutText(e))
	case sqsrpc.ErrSend:
		log.Error("[sqs-llm] publish failed", "requestId", e.RequestID, "err", e.Cause) // the raw error, as TS rejects with
		return e.Cause
	case sqsrpc.ErrShutdown:
		return errors.New("SQS LLM client shutting down")
	}
	return err
}

func (*Private) timeoutText(e *sqsrpc.Error) string {
	return fmt.Sprintf("SQS LLM timeout after %dms for requestId=%s", e.Timeout.Milliseconds(), e.RequestID)
}

// Queue and Timeout expose the wiring so the registry's tests can pin it.
func (p *Private) Queue() string          { return p.queue }
func (p *Private) Timeout() time.Duration { return p.timeout }
