package loki

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

const service = "loki"

// Tools returns the six Loki tools.
func Tools(cfg mcpserver.Config, hc *http.Client) []mcpserver.Tool {
	c := NewClient(cfg, hc)
	return []mcpserver.Tool{
		mcpserver.Def("loki_query", c.queryLogs),
		mcpserver.Def("loki_query_range", c.queryLogsRange),
		mcpserver.Def("loki_get_labels", c.getLabels),
		mcpserver.Def("loki_get_label_values", c.getLabelValues),
		mcpserver.Def("loki_get_streams", c.getStreams),
		mcpserver.Def("loki_get_stats", c.getStats),
	}
}

// entry is one log line (utils/loki LogEntry); Labels stays the upstream's own object.
type entry struct {
	Timestamp string          `json:"timestamp"`
	Labels    json.RawMessage `json:"labels,omitempty"`
	Line      string          `json:"line"`
}

var leadingInt = regexp.MustCompile(`^\s*[+-]?\d+`)

// parseStreams is utils/loki parseStreams: one entry per value, timestamp from nanoseconds.
func parseStreams(data json.RawMessage) ([]entry, error) {
	var d struct {
		Result []struct {
			Stream json.RawMessage `json:"stream"`
			Values [][]string      `json:"values"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &d); err != nil || d.Result == nil {
		return nil, errors.New("unexpected response: no result field")
	}
	out := []entry{}
	for _, s := range d.Result {
		for _, v := range s.Values {
			if len(v) != 2 {
				return nil, errors.New("unexpected response: bad log value")
			}
			ns, _ := strconv.ParseFloat(leadingInt.FindString(v[0]), 64) // parseInt(ts)
			iso := mcpserver.ISOFromMillis(ns / 1e6)
			if iso == "" {
				return nil, errors.New("Invalid time value")
			}
			out = append(out, entry{Timestamp: iso, Labels: s.Stream, Line: v[1]})
		}
	}
	return out, nil
}

// explained: an empty answer gets one follow-up question to Loki — which namespaces hold ANY line
// in this window — so the caller learns whether the query or the pipeline came back empty. Only on
// empty, and a failed probe returns the plain `[]`, never an error (handlers.ts explained).
func (c *Client) explained(ctx context.Context, query string, entries []entry, start, end string) (any, error) {
	if len(entries) > 0 {
		return entries, nil
	}
	p := url.Values{}
	if start != "" {
		p.Set("start", start)
	}
	if end != "" {
		p.Set("end", end)
	}
	body, err := c.http.Get(ctx, "/loki/api/v1/label/namespace/values", p)
	if err != nil {
		return entries, nil
	}
	var res struct {
		Data []any `json:"data"`
	}
	_ = json.Unmarshal(body, &res)
	var namespaces []string
	for _, n := range res.Data {
		if s, ok := n.(string); ok {
			namespaces = append(namespaces, s)
		}
	}
	return explainEmptyLogs(query, namespaces), nil
}

// needQuery is z.string().min(1).
func needQuery(a mcpserver.Args) (string, error) {
	q := a.Str("query")
	if q == "" {
		return "", &mcpserver.ValidationError{Msg: "query: Too small: expected string to have >=1 characters"}
	}
	return q, nil
}

func direction(a mcpserver.Args) string {
	if d := a.Str("direction"); d != "" {
		return d
	}
	return "backward"
}

func (c *Client) queryLogs(ctx context.Context, a mcpserver.Args) (any, error) {
	q, err := needQuery(a)
	if err != nil {
		return nil, err
	}
	limit, err := mcpserver.PositiveInt(a, "limit", 100)
	if err != nil {
		return nil, err
	}
	p := url.Values{"query": {q}, "limit": {strconv.Itoa(limit)}, "direction": {direction(a)}}
	at := a.Str("time")
	if at != "" {
		p.Set("time", at)
	}
	data, err := c.data(ctx, "/loki/api/v1/query", p)
	var entries []entry
	if err == nil {
		entries, err = parseStreams(data)
	}
	if err != nil {
		return nil, mcpserver.WithUpstream(service, "Loki query failed", err)
	}
	// No start: an instant query has no window of its own, so the probe uses Loki's default one.
	return c.explained(ctx, q, entries, "", at)
}

func (c *Client) queryLogsRange(ctx context.Context, a mcpserver.Args) (any, error) {
	q, err := needQuery(a)
	if err != nil {
		return nil, err
	}
	limit, err := mcpserver.PositiveInt(a, "limit", 100)
	if err != nil {
		return nil, err
	}
	start, end := a.Str("start"), a.Str("end")
	p := url.Values{"query": {q}, "start": {start}, "end": {end}, "limit": {strconv.Itoa(limit)}, "direction": {direction(a)}}
	data, err := c.data(ctx, "/loki/api/v1/query_range", p)
	var entries []entry
	if err == nil {
		entries, err = parseStreams(data)
	}
	if err != nil {
		return nil, mcpserver.WithUpstream(service, "Loki range query failed", err)
	}
	return c.explained(ctx, q, entries, start, end)
}

// passData returns res.data.data as the upstream sent it.
func (c *Client) passData(ctx context.Context, label, path string, p url.Values) (any, error) {
	data, err := c.data(ctx, path, p)
	if err != nil {
		return nil, mcpserver.WithUpstream(service, label, err)
	}
	return data, nil
}

func (c *Client) getLabels(ctx context.Context, a mcpserver.Args) (any, error) {
	return c.passData(ctx, "Failed to get Loki labels", "/loki/api/v1/labels", window(url.Values{}, a))
}

func (c *Client) getLabelValues(ctx context.Context, a mcpserver.Args) (any, error) {
	label := a.Str("label")
	if label == "" {
		return nil, &mcpserver.ValidationError{Msg: "label: Too small: expected string to have >=1 characters"}
	}
	return c.passData(ctx, "Failed to get Loki label values for "+label, "/loki/api/v1/label/"+label+"/values", window(url.Values{}, a))
}

func (c *Client) getStreams(ctx context.Context, a mcpserver.Args) (any, error) {
	q, err := needQuery(a)
	if err != nil {
		return nil, err
	}
	limit, err := mcpserver.PositiveInt(a, "limit", 100)
	if err != nil {
		return nil, err
	}
	return c.passData(ctx, "Failed to get Loki streams", "/loki/api/v1/series",
		window(url.Values{"query": {q}, "limit": {strconv.Itoa(limit)}}, a))
}

func (c *Client) getStats(ctx context.Context, a mcpserver.Args) (any, error) {
	q, err := needQuery(a)
	if err != nil {
		return nil, err
	}
	return c.passData(ctx, "Failed to get Loki stats", "/loki/api/v1/index/stats", window(url.Values{"query": {q}}, a))
}
