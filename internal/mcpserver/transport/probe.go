package transport

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// ProbeUpstreams is a non-fatal reachability check at startup. Any HTTP response (even 4xx) counts
// as reachable: it surfaces DNS/connect/timeout misconfig at deploy time, and never fails startup,
// so Prometheus being down does not take the k8s tools down with it.
func ProbeUpstreams(ctx context.Context, cfg mcpserver.Config) {
	type up struct{ name, url string }
	ups := []up{{"prometheus", cfg.Prometheus.URL}, {"alertmanager", cfg.Alertmanager.URL}, {"loki", cfg.Loki.URL}}
	if cfg.Tracing.URL != "" {
		ups = append(ups, up{"tracing(" + cfg.TracingBackend + ")", cfg.Tracing.URL})
	}
	var wg sync.WaitGroup
	for _, u := range ups {
		wg.Add(1)
		go func() {
			defer wg.Done()
			probeOne(ctx, u.name, u.url)
		}()
	}
	wg.Wait()
}

func probeOne(ctx context.Context, name, url string) {
	log := logger.FromContext(ctx)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	var resp *http.Response
	if err == nil {
		resp, err = http.DefaultClient.Do(req)
	}
	if err != nil {
		log.Warn("Upstream UNREACHABLE: "+name+" — its tools will fail until the URL/network is fixed",
			"upstream", name, "url", url, "error", err.Error())
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	log.Info("Upstream reachable: "+name, "upstream", name, "url", url)
}
