package trace

import (
	"context"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

// These wrappers are the only recording sites for LLM turns and tool calls, so no call site records
// by hand. The thread a call is recorded under is the context's correlation id
// (logger.CorrelationID: the Slack thread id, `<thread>/sub-N` for a delegate); a call whose context
// has none is not recorded. Wrapping an already wrapped client returns it unchanged, so a run can
// never record a call twice.

type instrumentedLLM struct {
	next llm.Client
	rec  *Recorder
}

// InstrumentLLM records every Chat as an llm event (only a successful one, as TS) under a `chat` span.
func InstrumentLLM(next llm.Client, rec *Recorder) llm.Client {
	if w, ok := next.(*instrumentedLLM); ok {
		return w
	}
	return &instrumentedLLM{next: next, rec: rec}
}

func (i *instrumentedLLM) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (llm.Response, error) {
	start := time.Now()
	cctx, span := chatSpan(ctx)
	resp, err := i.next.Chat(cctx, msgs, tools, system)
	chatDone(span, resp, err)
	if th := logger.CorrelationID(ctx); th != "" && err == nil && i.rec.Enabled() {
		i.rec.LLM(th, resp, time.Since(start).Milliseconds())
	}
	return resp, err
}

type instrumentedMCP struct {
	mcpclient.Tools
	rec *Recorder
}

// InstrumentMCP records every CallTool (the RAW result, error included) under an `execute_tool`
// span. ListTools, Ping and the rest pass through untouched.
func InstrumentMCP(next mcpclient.Tools, rec *Recorder) mcpclient.Tools {
	if w, ok := next.(*instrumentedMCP); ok {
		return w
	}
	return &instrumentedMCP{Tools: next, rec: rec}
}

func (i *instrumentedMCP) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	start := time.Now()
	cctx, span := toolSpan(ctx, name)
	result, err := i.Tools.CallTool(cctx, name, args)
	toolDone(span, result, err)
	if th := logger.CorrelationID(ctx); th != "" && i.rec.Enabled() {
		i.rec.Tool(th, name, args, result, err, time.Since(start).Milliseconds())
	}
	return result, err
}
