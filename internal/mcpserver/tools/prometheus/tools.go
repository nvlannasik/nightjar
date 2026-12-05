package prometheus

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

const service = "prometheus"

// now is a seam for tests.
var now = time.Now

// Tools returns the six Prometheus tools.
func Tools(cfg mcpserver.Config, hc *http.Client) []mcpserver.Tool {
	c := NewClient(cfg, hc)
	return []mcpserver.Tool{
		mcpserver.Def("prometheus_query", c.query),
		mcpserver.Def("prometheus_query_range", c.queryRange),
		mcpserver.Def("prometheus_get_targets", c.getTargets),
		mcpserver.Def("prometheus_get_rules", c.getRules),
		mcpserver.Def("prometheus_get_metadata", c.getMetadata),
		mcpserver.Def("prometheus_list_metric_names", c.listMetricNames),
	}
}

// explained: an empty vector gets the metric names it references checked against what Prometheus
// holds (handlers.ts explainedVector). A failed probe returns the plain result, never an error.
func (c *Client) explained(ctx context.Context, query string, data json.RawMessage) (json.RawMessage, error) {
	var d struct {
		Result []json.RawMessage `json:"result"`
	}
	if json.Unmarshal(data, &d) != nil || d.Result == nil || len(d.Result) > 0 {
		return data, nil
	}
	body, err := c.Get(ctx, "/api/v1/label/__name__/values", nil)
	if err != nil {
		return data, nil
	}
	var names struct {
		Data []any `json:"data"`
	}
	_ = json.Unmarshal(body, &names)
	var known []string
	for _, n := range names.Data {
		if s, ok := n.(string); ok {
			known = append(known, s)
		}
	}
	note := explainEmptyVector(query, known)
	if note == nil {
		return data, nil
	}
	return mcpserver.Passthrough(data, note)
}

func (c *Client) query(ctx context.Context, a mcpserver.Args) (any, error) {
	q, at := a.Str("query"), a.Str("time")
	// Evaluated at now rather than refused: a future `time` is always a miscomputed "now".
	var future string
	if at != "" {
		future = futureTimeNote(at, float64(now().UnixMilli()))
		if future != "" {
			at = ""
		}
	}
	out, err := c.queryData(ctx, q, at, future)
	return out, mcpserver.WithUpstream(service, "Prometheus query failed", err)
}

func (c *Client) queryData(ctx context.Context, q, at, future string) (json.RawMessage, error) {
	body, err := c.Query(ctx, q, at)
	if err != nil {
		return nil, err
	}
	data, err := Data(body)
	if err != nil {
		return nil, err
	}
	if data, err = c.explained(ctx, q, data); err != nil || future == "" {
		return data, err
	}
	return mcpserver.Passthrough(data, struct {
		TimeIgnored string `json:"timeIgnored"`
	}{future})
}

func (c *Client) queryRange(ctx context.Context, a mcpserver.Args) (any, error) {
	out, err := c.rangeData(ctx, a)
	return out, mcpserver.WithUpstream(service, "Prometheus range query failed", err)
}

func (c *Client) rangeData(ctx context.Context, a mcpserver.Args) (json.RawMessage, error) {
	q := a.Str("query")
	body, err := c.QueryRange(ctx, q, a.Str("start"), a.Str("end"), a.Str("step"))
	if err != nil {
		return nil, err
	}
	data, err := Data(body)
	if err != nil {
		return nil, err
	}
	return c.explained(ctx, q, data)
}

func (c *Client) listMetricNames(ctx context.Context, _ mcpserver.Args) (any, error) {
	return c.passData(ctx, "Failed to list Prometheus metric names", "/api/v1/label/__name__/values", nil)
}

func (c *Client) getMetadata(ctx context.Context, a mcpserver.Args) (any, error) {
	p := url.Values{}
	if m := a.Str("metric"); m != "" {
		p.Set("metric", m)
	}
	return c.passData(ctx, "Failed to get Prometheus metadata", "/api/v1/metadata", p)
}

// passData returns res.data.data as the upstream sent it.
func (c *Client) passData(ctx context.Context, label, path string, p url.Values) (any, error) {
	body, err := c.Get(ctx, path, p)
	if err == nil {
		var data json.RawMessage
		if data, err = Data(body); err == nil {
			return data, nil
		}
	}
	return nil, mcpserver.WithUpstream(service, label, err)
}

// falsy is JavaScript falsiness for a decoded JSON value.
func falsy(raw json.RawMessage) bool {
	s := string(bytes.TrimSpace(raw))
	return s == "" || s == "null" || s == `""` || s == "0" || s == "false"
}
