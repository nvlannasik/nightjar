// Command mcp-server is the Nightjar MCP tool server (stdio, streamable HTTP, SQS bridge).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/transport"
	nj "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/config"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// version is set at build time: -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// The TS logger defaults to debug unless NODE_ENV is set to something other than "dev".
	def := "info"
	if config.String("NODE_ENV", "dev") == "dev" {
		def = "debug"
	}
	logger.New(config.String("LOG_LEVEL", def))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Failed to start MCP server:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg := mcpserver.LoadConfig()
	log := logger.FromContext(ctx)
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" && cfg.Transport != "http" && cfg.Transport != "sqs" {
		log.Error("Invalid transport configuration for cluster deployment", "inCluster", true, "transport", cfg.Transport, "required", "http or sqs")
		return fmt.Errorf("transport %q is not allowed in a cluster (need http or sqs)", cfg.Transport)
	}
	shutdown, err := telemetry.Init(ctx, "devops-mcp-server")
	if err != nil {
		return err
	}
	defer func() { _ = shutdown(context.Background()) }()

	reg := mcpserver.NewRegistry(cfg.EnableWriteTools, tools.All(cfg, tools.Deps{HTTP: &http.Client{}, K8s: kubeClients(cfg, log)})...)
	n := len(reg.List())
	log.Info(fmt.Sprintf("MCP Server initialized with %d tools", n), "toolCount", n, "version", version)
	warnWriteTools(cfg)

	// A bridge's observability URLs belong to the central server: probing them from a workload
	// cluster only produces false alarms.
	if cfg.Transport != "sqs" {
		transport.ProbeUpstreams(ctx, cfg)
	}
	switch cfg.Transport {
	case "http":
		return serveHTTP(ctx, reg, cfg)
	case "sqs":
		client, err := nj.NewSQS(ctx, cfg.SQS.Region)
		if err != nil {
			return err
		}
		return transport.RunBridge(ctx, cfg, client, reg)
	default:
		return transport.ServeStdio(ctx, reg, cfg.HandlerTimeout())
	}
}

// kubeClients builds the Kubernetes clients. client.ts built its client on the first tool call, so
// a missing kubeconfig never stopped the server: every Kubernetes tool failed on its own and the
// rest kept working. A failure here is logged once and every Kubernetes call then reports it.
func kubeClients(cfg mcpserver.Config, log *slog.Logger) *k8s.Clients {
	c, err := k8s.NewClients(cfg)
	if err != nil {
		log.Error("Kubernetes client unavailable: every Kubernetes tool will fail until the server restarts with a usable configuration",
			"authMode", cfg.K8sAuthMode, "error", err.Error())
		return k8s.Unavailable(err)
	}
	return c
}

func warnWriteTools(cfg mcpserver.Config) {
	if !cfg.EnableWriteTools {
		return
	}
	allowed := "(none — all blocked until ALLOWED_REMEDIATION_NAMESPACES is set)"
	if len(cfg.AllowedNamespaces) > 0 {
		allowed = strings.Join(cfg.AllowedNamespaces, ", ")
	}
	slog := logger.FromContext(context.Background()) // no request context at boot
	slog.Warn("WRITE TOOLS ENABLED — allowed namespaces: " + allowed)
	// A relaxed orphan floor announces itself, every boot, for as long as it stays relaxed.
	if floor := cfg.MinOrphanAgeDays; floor < 14 {
		age := "of any age, including ones created seconds ago"
		if floor != 0 {
			age = fmt.Sprintf("as young as %d day(s)", floor)
		}
		slog.Warn(fmt.Sprintf("ORPHAN AGE FLOOR LOWERED — MIN_ORPHAN_AGE_DAYS=%d (default 14). k8s_delete_orphan will accept objects %s. "+
			"Age is the only evidence of abandonment this server has; restore the default once the run that needed it is over.", floor, age))
	}
}

func serveHTTP(ctx context.Context, reg *mcpserver.Registry, cfg mcpserver.Config) error {
	srv := &http.Server{Addr: ":" + cfg.Port, Handler: transport.HTTPHandler(reg, cfg), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	logger.FromContext(ctx).Info("MCP Server started in HTTP mode", "transport", "http", "port", cfg.Port,
		"endpoint", "http://0.0.0.0:"+cfg.Port+"/mcp")
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	// Drain for as long as a slow tool call may run (the chart's default pod grace is 30 s, so
	// Kubernetes may kill us first). A drain that times out is still a normal shutdown.
	sctx, cancel := context.WithTimeout(context.Background(), cfg.HandlerTimeout())
	defer cancel()
	_ = srv.Shutdown(sctx)
	logger.FromContext(ctx).Info("MCP Server stopped")
	return nil
}
