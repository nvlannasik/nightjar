// Package sqsmcp is the third SQS contract: the agent's MCP calls to a cluster that takes no
// inbound traffic. Mirrors devops-mcp-server/src/app/sqs-bridge.ts byte for byte.
package sqsmcp

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Ops a request may carry.
const (
	OpListTools = "list_tools"
	OpCallTool  = "call_tool"
)

// Request is one message on devops-mcp-<cluster>-request.fifo.
type Request struct {
	RequestID string         `json:"requestId"`
	Op        string         `json:"op"`
	Tool      string         `json:"tool,omitempty"`
	Args      map[string]any `json:"args,omitempty"`
	Deadline  float64        `json:"deadline"`
	TraceID   string         `json:"traceId,omitempty"`
}

// Reply is one message on devops-mcp-response.fifo. Response stays raw JSON (a ToolList or a
// ToolResult) so its key order survives a decode and re-encode.
type Reply struct {
	RequestID string          `json:"requestId"`
	Response  json.RawMessage `json:"response,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// ToolList is Reply.Response for list_tools.
type ToolList struct {
	Tools []ToolInfo `json:"tools"`
}

// ToolInfo describes one tool; InputSchema is kept verbatim.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ToolResult is Reply.Response for call_tool; the bridge always writes isError.
type ToolResult struct {
	Content string `json:"content"`
	IsError bool   `json:"isError"`
}

// Parse validates a request body with the exact error texts of parseBridgeRequest. The
// requestId is returned whenever it was readable, so the caller can answer the sender.
func Parse(body string) (Request, string, error) {
	var any0 any
	if json.Unmarshal([]byte(body), &any0) != nil {
		return Request{}, "", errors.New("body is not JSON")
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &raw) != nil {
		return Request{}, "", errors.New("no requestId")
	}
	var req Request
	if json.Unmarshal(raw["requestId"], &req.RequestID) != nil || req.RequestID == "" {
		return Request{}, "", errors.New("no requestId")
	}
	return req, req.RequestID, fill(&req, raw)
}

func fill(req *Request, raw map[string]json.RawMessage) error {
	op, isStr := str(raw["op"])
	if !isStr || (op != OpListTools && op != OpCallTool) {
		return fmt.Errorf("bad op: %s", opText(raw["op"], op, isStr))
	}
	req.Op = op
	if first(raw["deadline"]) == 'n' || json.Unmarshal(raw["deadline"], &req.Deadline) != nil {
		return errors.New("bad deadline")
	}
	if tool, ok := str(raw["tool"]); ok {
		req.Tool = tool
	}
	if op == OpCallTool && req.Tool == "" {
		return errors.New("call_tool needs a tool")
	}
	if a, present := raw["args"]; present && (first(a) != '{' || json.Unmarshal(a, &req.Args) != nil) {
		return errors.New("args must be an object")
	}
	if t, present := raw["traceId"]; present {
		s, ok := str(t)
		if !ok {
			return errors.New("bad traceId")
		}
		req.TraceID = s
	}
	return nil
}

// opText renders a bad op the way JS String() does for the cases that occur on the wire.
func opText(raw json.RawMessage, s string, isStr bool) string {
	switch {
	case isStr:
		return s
	case raw == nil:
		return "undefined"
	default:
		return string(raw)
	}
}

func str(raw json.RawMessage) (string, bool) {
	var s string
	if first(raw) != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func first(raw json.RawMessage) byte {
	if len(raw) == 0 {
		return 0
	}
	return raw[0]
}
