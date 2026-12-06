package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
	"github.com/nvlannasik/nightjar/internal/gitops"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// ParseLLMRequest validates one request body (message.ts). The returned id is the requestId when
// one could be read. An error with an empty id is a poison message: it can never be processed, so
// the caller dead-letters and deletes it. An error WITH an id is a bad payload the agent should be
// told about by an error reply, as callLLM's failure is in the TS worker.
func ParseLLMRequest(body string) (sqsllm.Request, string, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil || m == nil {
		return sqsllm.Request{}, "", errors.New("request is not a JSON object")
	}
	id, _ := m["requestId"].(string)
	if id == "" {
		return sqsllm.Request{}, "", errors.New("request has no requestId")
	}
	var req sqsllm.Request
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		return sqsllm.Request{RequestID: id}, id, fmt.Errorf("invalid request: %w", err)
	}
	return req, id, nil
}

func traceSuffix(id string) string {
	if id == "" {
		return ""
	}
	return " trace=" + id
}

func (c *consumer) reply(ctx context.Context, url, requestID string, enc func() ([]byte, error)) error {
	b, err := enc()
	if err != nil {
		return fmt.Errorf("encode reply %s: %w", requestID, err)
	}
	return c.send(ctx, url, string(b), requestID, requestID, telemetry.InjectSQS(ctx))
}

// processLLM handles one message of the request queue. A returned error leaves the message on the
// queue (it redelivers); every outcome that must not redeliver deletes it here.
func (c *consumer) processLLM(ctx context.Context, m types.Message) error {
	body, receipt := aws.ToString(m.Body), aws.ToString(m.ReceiptHandle)
	log := logger.FromContext(ctx)
	req, id, perr := ParseLLMRequest(body)
	if id == "" {
		log.Error("Malformed message (unparseable or missing requestId) — routing to DLQ and dropping")
		if err := c.deadLetterRaw(ctx, body); err != nil {
			return err
		}
		return c.remove(ctx, c.urls.request, receipt)
	}
	tr := traceSuffix(req.TraceID)
	log.Info(fmt.Sprintf("Processing requestId=%s%s msgs=%d tools=%d", id, tr, len(req.Messages), len(req.Tools)))

	reply := sqsllm.Response{RequestID: id, Error: ""}
	if perr != nil {
		reply.Error = perr.Error()
	} else {
		reply = c.callLLM(ctx, req, receipt, tr)
	}
	if reply.Error != "" {
		if err := c.deadLetterCopy(ctx, body, id); err != nil {
			return err
		}
		log.Warn(fmt.Sprintf("Sent requestId=%s to DLQ", id))
	}
	// Publish BEFORE deleting, sequentially: a failed publish paired with a successful delete
	// would lose the request with no reply. A delete failure only costs a redelivery.
	if err := c.reply(ctx, c.urls.response, id, reply.Encode); err != nil {
		return c.failedToReply(ctx, m, body, id, err)
	}
	status := "ok"
	if reply.Error != "" {
		status = "error"
	}
	log.Info(fmt.Sprintf("Replied requestId=%s%s (%s)", id, tr, status))
	return c.remove(ctx, c.urls.request, receipt)
}

// failedToReply: the reply could not be published. Until maxReceiveCount deliveries the message
// stays for another try; past it, it is parked in the DLQ and deleted, never redelivered forever.
func (c *consumer) failedToReply(ctx context.Context, m types.Message, body, id string, cause error) error {
	if receiveCount(m) < c.cfg.MaxReceiveCount {
		return cause
	}
	logger.FromContext(ctx).Error(fmt.Sprintf("requestId=%s failed %d times (%v) — routing to DLQ and dropping", id, receiveCount(m), cause))
	if err := c.deadLetterCopy(ctx, body, id); err != nil {
		return err
	}
	return c.remove(ctx, c.urls.request, aws.ToString(m.ReceiptHandle))
}

func (c *consumer) callLLM(ctx context.Context, req sqsllm.Request, receipt, tr string) sqsllm.Response {
	log := logger.FromContext(ctx)
	stop := c.keepVisible(ctx, c.urls.request, receipt, req.RequestID)
	defer stop() // also on a panicking handler: a leaked extender would keep the message invisible
	started := time.Now()
	reply := c.llm.Handle(ctx, req)
	stop()
	ms := time.Since(started).Milliseconds()
	if reply.Error != "" || reply.Response == nil {
		log.Error(fmt.Sprintf("LLM error requestId=%s%s after %dms: %s", req.RequestID, tr, ms, reply.Error))
		if reply.Error == "" {
			reply.Error = "llm returned no response"
		}
		return reply
	}
	r := reply.Response
	kinds := make([]string, 0, len(r.Content))
	toolUse := false
	for _, b := range r.Content {
		kinds = append(kinds, b.Type)
		toolUse = toolUse || b.Type == "tool_use"
	}
	blocks := strings.Join(kinds, ",")
	if blocks == "" {
		blocks = "empty"
	}
	in, out := "?", "?"
	if r.Usage != nil {
		in, out = strconv.Itoa(r.Usage.InputTokens), strconv.Itoa(r.Usage.OutputTokens)
	}
	log.Info(fmt.Sprintf("Done requestId=%s%s %dms stop=%s content=[%s] in=%s out=%s", req.RequestID, tr, ms, r.StopReason, blocks, in, out))
	// no tool_use while tools were offered is usually a backend without its tool-call parser
	if len(req.Tools) > 0 && !toolUse && r.StopReason == "end_turn" {
		log.Debug(fmt.Sprintf("requestId=%s%s answered without calling any of the %d offered tools", req.RequestID, tr, len(req.Tools)))
	}
	return reply
}

func gitopsAction(req sqsgitops.Request) string {
	if req.Op == sqsgitops.OpLocate {
		return fmt.Sprintf("targets=%d", len(req.Targets))
	}
	what := req.Action
	switch req.Op {
	case sqsgitops.OpHistory:
		what = "since=" + req.Since
	case sqsgitops.OpRevertPR:
		what = "sha=" + req.SHA
	}
	if req.HelmRelease == nil {
		return what
	}
	return what + " " + req.HelmRelease.Namespace + "/" + req.HelmRelease.Name
}

// processGitOps handles one message of the gitops queue: parse, run the op, publish on the shared
// response queue, delete. Fast (no long LLM call), so no visibility extender. A malformed message
// is dropped, as in the TS worker.
func (c *consumer) processGitOps(ctx context.Context, m types.Message) error {
	receipt := aws.ToString(m.ReceiptHandle)
	log := logger.FromContext(ctx)
	req, _, err := gitops.ParseRequest(aws.ToString(m.Body))
	if err != nil {
		log.Error("Malformed gitops message (unparseable / missing fields) — dropping", "reason", err.Error())
		return c.remove(ctx, c.urls.gitops, receipt)
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("gitops.op", req.Op))
	log.Info(fmt.Sprintf("GitOps %s requestId=%s (%s)", req.Op, req.RequestID, gitopsAction(req)))
	reply := c.runGitOps(ctx, req)
	if reply.Error != "" {
		log.Error(fmt.Sprintf("GitOps error requestId=%s: %s", req.RequestID, reply.Error))
	}
	if err := c.reply(ctx, c.urls.response, req.RequestID, reply.Encode); err != nil {
		// TS deleted alongside the send. Keep a retry only while the delivery count allows it.
		if receiveCount(m) < c.cfg.MaxReceiveCount {
			return err
		}
		log.Error(fmt.Sprintf("GitOps requestId=%s reply failed after %d receives (%v) — dropping", req.RequestID, receiveCount(m), err))
		return c.remove(ctx, c.urls.gitops, receipt)
	}
	status := "ok"
	if reply.Error != "" {
		status = "error"
	}
	log.Info(fmt.Sprintf("GitOps replied requestId=%s (%s)", req.RequestID, status))
	return c.remove(ctx, c.urls.gitops, receipt)
}

// runGitOps turns a panic in the handler into an error reply, as TS turned exceptions into one.
func (c *consumer) runGitOps(ctx context.Context, req sqsgitops.Request) (reply sqsgitops.Reply) {
	defer func() {
		if p := recover(); p != nil {
			reply = sqsgitops.Reply{RequestID: req.RequestID, Error: fmt.Sprint("gitops handler panic: ", p)}
		}
	}()
	return c.gh.Handle(ctx, req)
}
