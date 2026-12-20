package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/nvlannasik/nightjar/internal/agent/slack"
	vmhttp "github.com/nvlannasik/nightjar/internal/agent/vm/http"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Handler serves POST /alert (the intake router's webhook: auth, the 100 kB cap, the immediate ack),
// GET /health and, only when VM_AGENT_TOKENS is set, the vm-agent API under /vm/ (TS mounts vmRoutes only
// then, so /vm/* is a 404 without tokens). Built once in Build; the /alert token warning is logged there.
func (a *Agent) Handler() http.Handler { return a.server.Handler }

func (a *Agent) newHandler() http.Handler {
	mux := http.NewServeMux()
	if len(a.cfg.VM.Tokens) > 0 {
		mux.Handle("/vm/", vmhttp.Routes(a.vmStore, a.cfg.VM.Tokens, a.postVMResult))
	}
	if a.api != nil {
		mux.Handle("/api/v1/", a.api.Handler())
	} else {
		mux.HandleFunc("/api/v1/", noDatabase)
	}
	mux.Handle("/alert", a.router.Handler())
	mux.HandleFunc("/health", a.health)
	return mux
}

// postVMResult is TS postVmResult: a VM's report on an approved restart, posted into the card's thread.
// vmhttp runs it in a bare goroutine after the 204, so it recovers its own panic (slack.Guard) and logs
// a failure with TS's warn line. It is not tracked by the shutdown, as TS never awaited it either.
func (a *Agent) postVMResult(ctx context.Context, host string, id int64, remediationID *int64, result map[string]any) {
	err := slack.Guard(ctx, "vm result", func() error { return a.vmResult(ctx, host, id, remediationID, result) })
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("[vm] posting the result of action %d failed: %s", id, err))
	}
}

func (a *Agent) vmResult(ctx context.Context, host string, id int64, remediationID *int64, result map[string]any) error {
	rem := "none"
	if remediationID != nil {
		rem = fmt.Sprint(*remediationID)
	}
	status := jsstr.String(result["status"])
	slog.InfoContext(ctx, fmt.Sprintf("[vm] %s action %d (remediation %s): %s", host, id, rem, status))
	if remediationID == nil {
		return nil
	}
	channel, thread, ok, err := a.remStore.CardOf(ctx, *remediationID)
	if err != nil || !ok {
		return err
	}
	_, err = a.ext.Slack.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: vmResultText(host, status, result)})
	return err
}

// vmResultText is the TS message, byte for byte: the head, then the journal's last 2500 units fenced.
func vmResultText(host, status string, result map[string]any) string {
	var head string
	switch {
	case status == "refused":
		head = "🚫 *VM `" + host + "` refused the restart* — the unit is not in its own allowlist. Nothing ran."
	case status == "succeeded":
		head = "✅ *VM `" + host + "` restarted the unit* — exit code `" + or(result["exitCode"], "?") + "`, now `" + or(result["active"], "unknown") + "`."
	default:
		head = "❌ *VM `" + host + "` could not restart the unit* — exit code `" + or(result["exitCode"], "?") + "`, now `" + or(result["active"], "unknown") + "`."
	}
	if j, isText := result["journal"].(string); isText && jsstr.Trim(j) != "" {
		head += "\n```" + jsstr.Tail16(j, 2500) + "```"
	}
	return head
}

// or is JS `String(v ?? def)`.
func or(v any, def string) string {
	if v == nil {
		return def
	}
	return jsstr.String(v)
}

// serveErr is a listener's end that is not the server's own close.
func serveErr(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// noDatabase answers /api/v1/ when there is no Postgres: accounts and sessions live there.
func noDatabase(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"error":{"code":"no_database","message":"the dashboard API needs Postgres (DB_HOST)"}}`))
}
