package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsmcp"
	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// ClockSkew is how far past its deadline a request may still run.
const ClockSkew = 2 * time.Second

// MaxResponseBytes: SQS allows 256 KB; the margin is for SQS's own accounting.
const MaxResponseBytes = 240 * 1024

// BridgeDeps are the per-message collaborators; tests replace every one.
type BridgeDeps struct {
	Registry *mcpserver.Registry
	Invoke   func(ctx context.Context, t mcpserver.Tool, raw json.RawMessage) mcpserver.Outcome
	Reply    func(ctx context.Context, requestID, body string) error
	Remove   func(ctx context.Context) error
	Now      func() time.Time
}

func marshal(v any) string {
	b, err := response.Marshal(v)
	if err != nil { // only plain strings and RawMessages go in
		panic(err)
	}
	return string(b)
}

func resultBody(requestID, content string, isError bool) string {
	inner := json.RawMessage(marshal(sqsmcp.ToolResult{Content: content, IsError: isError}))
	return marshal(sqsmcp.Reply{RequestID: requestID, Response: inner})
}

// FitResponse is the reply body, cut to fit SQS. It measures the SERIALIZED body, never content:
// JSON escaping turns one control character into six bytes. The cut never splits a rune.
// truncatedFrom is the original content size, 0 when nothing was cut.
func FitResponse(requestID, content string, isError bool) (body string, truncatedFrom int) {
	whole := resultBody(requestID, content, isError)
	if len(whole) <= MaxResponseBytes {
		return whole, 0
	}
	total := len(content)
	keep := len(content)
	for {
		keep = keep * 8 / 10
		for keep > 0 && !utf8.RuneStart(content[keep]) {
			keep--
		}
		cut := content[:keep]
		marked := fmt.Sprintf("%s\n[truncated by the bridge: %d of %d bytes]", cut, len(cut), total)
		if b := resultBody(requestID, marked, isError); len(b) <= MaxResponseBytes {
			return b, total
		}
	}
}

// answer replies with an error and removes the message.
func answer(ctx context.Context, d BridgeDeps, requestID, msg string) error {
	if err := d.Reply(ctx, requestID, marshal(sqsmcp.Reply{RequestID: requestID, Error: msg})); err != nil {
		return err
	}
	return d.Remove(ctx)
}

// HandleMessage applies the per-message rules (spec 2026-10-15 §2) to one request body.
func HandleMessage(ctx context.Context, body string, d BridgeDeps) error {
	log := logger.FromContext(ctx)
	req, id, err := sqsmcp.Parse(body)
	if err != nil {
		log.Warn("Bridge: unusable request — "+err.Error(), "requestId", id)
		if id != "" {
			return answer(ctx, d, id, err.Error())
		}
		return d.Remove(ctx)
	}
	// A request the agent stopped waiting for is never executed; this also bounds a poison read.
	if float64(d.Now().UnixMilli()) > req.Deadline+float64(ClockSkew.Milliseconds()) {
		log.Warn(fmt.Sprintf("Bridge: expired request %s (%s %s)", id, req.Op, req.Tool), "requestId", id)
		return answer(ctx, d, id, "expired")
	}
	if req.Op == sqsmcp.OpListTools {
		return listTools(ctx, d, id)
	}
	tool, ok := d.Registry.Find(req.Tool)
	if !ok {
		return answer(ctx, d, id, "unknown tool: "+req.Tool)
	}
	return callTool(ctx, d, req, tool)
}

func listTools(ctx context.Context, d BridgeDeps, id string) error {
	list := sqsmcp.ToolList{Tools: []sqsmcp.ToolInfo{}}
	for _, t := range d.Registry.List() {
		list.Tools = append(list.Tools, sqsmcp.ToolInfo{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	if err := d.Reply(ctx, id, marshal(sqsmcp.Reply{RequestID: id, Response: json.RawMessage(marshal(list))})); err != nil {
		return err
	}
	return d.Remove(ctx)
}

func callTool(ctx context.Context, d BridgeDeps, req sqsmcp.Request, tool mcpserver.Tool) error {
	// At-most-once for writes: deleted BEFORE running, so a crash loses the call rather than
	// repeating it. A read is deleted after its reply, so a crash re-runs it — harmless.
	if tool.Write {
		if err := d.Remove(ctx); err != nil {
			return err
		}
	}
	cid := req.TraceID
	if cid == "" {
		cid = req.RequestID
	}
	raw, _ := json.Marshal(map[string]any{})
	if req.Args != nil {
		raw, _ = json.Marshal(req.Args)
	}
	out := d.Invoke(logger.WithCorrelationID(ctx, cid), tool, raw)
	body, cutFrom := FitResponse(req.RequestID, out.Text, out.IsError)
	if cutFrom > 0 {
		logger.FromContext(ctx).Warn(fmt.Sprintf("Bridge: %s result truncated to fit SQS (%d bytes)", tool.Name, cutFrom), "requestId", req.RequestID)
	}
	if err := d.Reply(ctx, req.RequestID, body); err != nil {
		return err
	}
	if tool.Write {
		return nil
	}
	return d.Remove(ctx)
}
