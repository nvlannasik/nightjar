// Package loki ports devops-mcp-server/src/tools/loki and utils/loki.
package loki

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Client is the shared Loki HTTP client (client.ts getClient).
type Client struct{ http *mcpserver.HTTPClient }

// NewClient builds the client; a nil hc uses http.DefaultClient.
func NewClient(cfg mcpserver.Config, hc *http.Client) *Client {
	return &Client{http: mcpserver.NewHTTPClient(hc, cfg.Loki, cfg.UpstreamTimeout)}
}

// data is `res.data.data` of a Loki answer.
func (c *Client) data(ctx context.Context, path string, p url.Values) (json.RawMessage, error) {
	body, err := c.http.Get(ctx, path, p)
	if err != nil {
		return nil, err
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil || len(env.Data) == 0 {
		return nil, errors.New("unexpected response: no data field")
	}
	return env.Data, nil
}

// window adds start/end when set (JavaScript truthiness: the empty string is absent).
func window(p url.Values, a mcpserver.Args) url.Values {
	for _, k := range []string{"start", "end"} {
		if v := a.Str(k); v != "" {
			p.Set(k, v)
		}
	}
	return p
}
