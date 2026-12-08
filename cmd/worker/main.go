// Command worker is the Nightjar llm-worker: an SQS consumer inside the private network that
// bridges the agent to a private LLM and to GitHub (the GitOps PR flow). Outbound-only.
package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/nvlannasik/nightjar/internal/gitops"
	"github.com/nvlannasik/nightjar/internal/worker"
	"github.com/nvlannasik/nightjar/internal/worker/llm"
	nj "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// version is set at build time: -ldflags "-X main.version=...".
var version = "dev"

const (
	llmTimeout    = 600 * time.Second // the openai SDK's per-attempt default, as the TS worker had
	githubTimeout = 30 * time.Second
)

// serviceName is the Jaeger service; the TS image baked OTEL_SERVICE_NAME=llm-worker (an env value still wins).
const serviceName = "llm-worker"

func main() {
	level := logLevel(os.Getenv)
	logger.New(level)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := run(ctx, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "Worker fatal error:", err)
		os.Exit(1)
	}
}

// logLevel is logger.ts: LOG_LEVEL, else info only for NODE_ENV=prod, debug for anything else.
func logLevel(env func(string) string) string {
	if l := env("LOG_LEVEL"); l != "" {
		return l
	}
	if env("NODE_ENV") == "prod" {
		return "info"
	}
	return "debug"
}

func or(env func(string) string, k, d string) string {
	if v := env(k); v != "" {
		return v
	}
	return d
}

func intOr(env func(string) string, k string, d int) int {
	if n, err := strconv.Atoi(env(k)); err == nil {
		return n
	}
	return d
}

func sqsConfig(env func(string) string) worker.SQSConfig {
	return worker.SQSConfig{
		Region:                   or(env, "AWS_REGION", "ap-southeast-1"),
		RequestQueue:             or(env, "SQS_REQUEST_QUEUE_NAME", "llm-request.fifo"),
		ResponseQueue:            or(env, "SQS_RESPONSE_QUEUE_NAME", "llm-response.fifo"),
		DLQ:                      or(env, "SQS_REQUEST_DLQ_NAME", "llm-request-dlq.fifo"),
		GitOpsQueue:              or(env, "SQS_GITOPS_REQUEST_QUEUE_NAME", "gitops-request.fifo"),
		GitOpsRepo:               env("GITOPS_REPO"),
		GitHubAPIURL:             or(env, "GITHUB_API_URL", "https://api.github.com"),
		MaxConcurrency:           intOr(env, "SQS_MAX_CONCURRENCY", 10),
		MaxMessages:              intOr(env, "SQS_MAX_MESSAGES", 5),
		MaxReceiveCount:          intOr(env, "SQS_MAX_RECEIVE_COUNT", 3),
		PollWaitSeconds:          intOr(env, "SQS_POLL_WAIT_SECONDS", 10),
		VisibilityTimeoutSeconds: intOr(env, "SQS_VISIBILITY_TIMEOUT_SECONDS", 300),
	}
}

func authOptions(env func(string) string, cfg worker.SQSConfig) nj.SQSOptions {
	return nj.SQSOptions{
		AuthMode:        or(env, "AWS_AUTH_MODE", "iam-anywhere"),
		TrustAnchorARN:  env("AWS_TRUST_ANCHOR_ARN"),
		ProfileARN:      env("AWS_ROLESANYWHERE_PROFILE_ARN"),
		RoleARN:         env("AWS_ROLE_ARN"),
		CertPath:        or(env, "CERT_PATH", "/certs/tls.crt"),
		KeyPath:         or(env, "CERT_KEY_PATH", "/certs/tls.key"),
		PollWaitSeconds: cfg.PollWaitSeconds,
	}
}

// gitopsHandler is nil unless (GITHUB_TOKEN or GITHUB_APP_ID) and GITOPS_REPO are set (config.ts).
func gitopsHandler(env func(string) string) (*gitops.Handler, error) {
	if (env("GITHUB_TOKEN") == "" && env("GITHUB_APP_ID") == "") || env("GITOPS_REPO") == "" {
		return nil, nil
	}
	key := env("GITHUB_APP_PRIVATE_KEY")
	if f := env("GITHUB_APP_PRIVATE_KEY_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read GITHUB_APP_PRIVATE_KEY_FILE: %w", err)
		}
		key = string(b)
	}
	hc := &http.Client{Timeout: githubTimeout, Transport: telemetry.Transport(nil)}
	gh, err := gitops.NewGitHub(gitops.GitHubConfig{
		APIURL: or(env, "GITHUB_API_URL", "https://api.github.com"), Token: env("GITHUB_TOKEN"),
		AppID: env("GITHUB_APP_ID"), InstallationID: env("GITHUB_APP_INSTALLATION_ID"), PrivateKey: key,
		Repo: env("GITOPS_REPO"), Branch: or(env, "GITOPS_BRANCH", "main"), PathPrefix: env("GITOPS_PATH_PREFIX"),
	}, hc)
	if err != nil {
		return nil, err
	}
	return gitops.NewHandler(gh, env("GITOPS_PATH_PREFIX")), nil
}

// logCertExpiry mirrors the entrypoint's "cert expires" note; best effort.
func logCertExpiry(ctx context.Context, path string) {
	expires := "unknown"
	if b, err := os.ReadFile(path); err == nil {
		if blk, _ := pem.Decode(b); blk != nil {
			if c, err := x509.ParseCertificate(blk.Bytes); err == nil {
				expires = c.NotAfter.UTC().Format(time.RFC3339)
			}
		}
	}
	logger.FromContext(ctx).Info("AWS auth mode: iam-anywhere, cert expires: " + expires)
}

func run(ctx context.Context, env func(string) string) error {
	log := logger.FromContext(ctx)
	cfg := sqsConfig(env)
	// before touching SQS: a bad LLM_API_FORMAT must fail the pod at boot, not the first request
	lcfg, err := llm.ConfigFromEnv(env)
	if err != nil {
		return err
	}
	bridge, err := llm.NewBridge(lcfg, &http.Client{Timeout: llmTimeout, Transport: telemetry.Transport(nil)})
	if err != nil {
		return err
	}
	gh, err := gitopsHandler(env)
	if err != nil {
		return err
	}
	shutdown, err := telemetry.Init(ctx, serviceName)
	if err != nil {
		return err
	}
	defer func() { _ = shutdown(context.Background()) }()

	auth := authOptions(env, cfg)
	if auth.AuthMode == "iam-anywhere" {
		logCertExpiry(ctx, auth.CertPath)
	} else {
		log.Info("AWS auth mode: " + auth.AuthMode + " — skipping credential setup")
	}
	client, err := nj.NewSQSClient(ctx, cfg.Region, auth)
	if err != nil {
		return err
	}
	log.Info("llm-worker starting", "version", version)
	if err := worker.Run(ctx, cfg, client, bridge, gh); err != nil {
		return err
	}
	return nil
}
