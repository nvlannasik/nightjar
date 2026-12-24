// Command agent is the Nightjar DevOps AI agent (TS devops-ai-agent): the Slack bot, the Alertmanager
// webhook and the investigation loop. app.Build wires it, Run serves it, and SIGTERM drains it through
// Shutdown within the pod's grace period.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/app"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	nj "github.com/nvlannasik/nightjar/pkg/aws"
	env "github.com/nvlannasik/nightjar/pkg/config"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/slackx"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// version is set at build time: -ldflags "-X main.version=...".
var version = "dev"

// serviceName is the Jaeger service; the TS image baked OTEL_SERVICE_NAME=devops-ai-agent (an env value still wins).
const serviceName = "devops-ai-agent"

func main() {
	if code, done := command(os.Args[1:], os.Stdout, os.Stderr); done {
		os.Exit(code)
	}
	logger.New(logLevel(os.Getenv))
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	os.Exit(run(sig))
}

// command runs what an argument asks for. No argument starts the agent (done is false); `users ...` and
// `summarize ...` are the commands; anything else, `-h` and the empty string too, is refused with one line
// and exit 2 before anything is opened: a typo must not boot an agent that then serves.
func command(args []string, out, errw io.Writer) (code int, done bool) {
	switch {
	case len(args) == 0:
		return 0, false
	case args[0] == "users":
		return runUsers(args[1:], out, errw), true
	case args[0] == "summarize":
		return runSummarize(args[1:], out, errw), true
	}
	fmt.Fprintf(errw, "agent: unknown argument %q (the agent takes none; the commands are: users, summarize)\n", args[0])
	return 2, true
}

// logLevel is logger.ts: LOG_LEVEL, else info only for NODE_ENV=prod, debug for anything else.
func logLevel(get func(string) string) string {
	if l := get("LOG_LEVEL"); l != "" {
		return l
	}
	if get("NODE_ENV") == "prod" {
		return "info"
	}
	return "debug"
}

// run is main without the exit. A boot refusal is 1; then serve decides.
func run(sig <-chan os.Signal) int {
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		return failed(err)
	}
	flush, err := telemetry.Init(ctx, serviceName)
	if err != nil {
		return failed(err)
	}
	defer func() {
		fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // inside the grace period's last 10 s
		defer cancel()
		_ = flush(fctx)
	}()
	slog.Info("devops-ai-agent starting", "version", version)
	a, err := app.Build(ctx, cfg, external(cfg))
	if err != nil {
		return failed(err)
	}
	return serve(a, sig)
}

func failed(err error) int {
	slog.Error("Failed to start: " + err.Error()) // TS index.ts's line
	return 1
}

// serve runs the agent until SIGTERM/SIGINT or a loop failing for good, then shuts it down. Run's ctx
// never ends: ending it would halt every loop at once, without the drain. Exit 0 only when nothing
// failed and the shutdown finished within its deadline.
func serve(a *app.Agent, sig <-chan os.Signal) int {
	ran := make(chan error, 1)
	go func() { ran <- a.Run(context.Background()) }()
	code := 0
	select {
	case s := <-sig:
		name := "SIGINT"
		if s == syscall.SIGTERM {
			name = "SIGTERM"
		}
		slog.Info(fmt.Sprintf("Received %s, shutting down...", name))
	case err := <-ran: // the port taken, the HTTP server or the Slack socket failing for good
		if err != nil {
			slog.Error("Agent stopped: " + err.Error())
			code = 1
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), app.ShutdownDeadline)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		code = 1
	}
	return code
}

// external is what Build does not make from config. The SQS client is built only when something needs
// it, and NewSQSClient reaches no network: credentials are fetched on the first signed request. The
// HTTP client has no client-wide Timeout, because every call already carries its own deadline: an LLM
// attempt 600 s (pkg/llm), an in-process GitOps operation SQS_GITOPS_TIMEOUT_SECONDS. The default
// transport bounds the dial (30 s) and the TLS handshake (10 s).
func external(cfg config.Config) app.External {
	return app.External{
		SQS: func(ctx context.Context) (nj.SQSAPI, error) {
			c, err := nj.NewSQSClient(ctx, cfg.LLM.SQS.Region, nj.SQSOptions{
				AuthMode: env.String("AWS_AUTH_MODE", "iam-anywhere"), TrustAnchorARN: os.Getenv("AWS_TRUST_ANCHOR_ARN"),
				ProfileARN: os.Getenv("AWS_ROLESANYWHERE_PROFILE_ARN"), RoleARN: os.Getenv("AWS_ROLE_ARN"),
				CertPath: env.String("CERT_PATH", "/certs/tls.crt"), KeyPath: env.String("CERT_KEY_PATH", "/certs/tls.key"),
				PollWaitSeconds: cfg.LLM.SQS.PollWaitSeconds,
			})
			if err != nil {
				return nil, err // never a typed nil in the interface
			}
			return c, nil
		},
		HTTP:  &http.Client{Transport: telemetry.Transport(telemetry.PingedTransport())},
		Slack: slackx.NewClient(slackx.Options{BotToken: cfg.Slack.BotToken, AppToken: cfg.Slack.AppToken}),
	}
}
