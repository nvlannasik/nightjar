// Package prometheus ports devops-mcp-server/src/tools/prometheus.
package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Client is the shared Prometheus HTTP client (client.ts getClient): basic auth when
// PROMETHEUS_USERNAME is set, UPSTREAM_TIMEOUT_SECONDS per request. The capacity tools reuse it.
type Client struct{ http *mcpserver.HTTPClient }

// NewClient builds the client; a nil hc uses http.DefaultClient.
func NewClient(cfg mcpserver.Config, hc *http.Client) *Client {
	return &Client{http: mcpserver.NewHTTPClient(hc, cfg.Prometheus, cfg.UpstreamTimeout)}
}

// Get returns the whole JSON answer (axios' res.data), normalized: upstream key order kept.
func (c *Client) Get(ctx context.Context, path string, params url.Values) (json.RawMessage, error) {
	return c.http.Get(ctx, path, params)
}

// Query is GET /api/v1/query. at is the optional evaluation time; "" means now.
func (c *Client) Query(ctx context.Context, promql, at string) (json.RawMessage, error) {
	p := url.Values{"query": {promql}}
	if at != "" {
		p.Set("time", at)
	}
	return c.Get(ctx, "/api/v1/query", p)
}

// QueryRange is GET /api/v1/query_range.
func (c *Client) QueryRange(ctx context.Context, promql, start, end, step string) (json.RawMessage, error) {
	return c.Get(ctx, "/api/v1/query_range", url.Values{"query": {promql}, "start": {start}, "end": {end}, "step": {step}})
}

// Data is `res.data.data` of an answer from Get/Query/QueryRange.
func Data(body json.RawMessage) (json.RawMessage, error) {
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil || len(env.Data) == 0 {
		return nil, errors.New("unexpected response: no data field")
	}
	return env.Data, nil
}
