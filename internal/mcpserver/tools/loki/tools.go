package loki

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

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

// entry is one log line (utils/loki LogEntry); Labels stays the upstream's own object and Line
// whatever the upstream sent (a string for a log stream).
type entry struct {
	Timestamp string          `json:"timestamp"`
	Labels    json.RawMessage `json:"labels,omitempty"`
	Line      json.RawMessage `json:"line,omitempty"`
}

var (
	leadingInt = regexp.MustCompile(`^\s*[+-]?\d+`)
	errBadTime = errors.New("Invalid time value")
)

// parseInt is JavaScript's parseInt(String(v)) for a JSON string or number element.
func parseInt(raw json.RawMessage) (float64, error) {
	s := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		_ = json.Unmarshal(raw, &s)
	} else if f, err := strconv.ParseFloat(s, 64); err == nil && math.Abs(f) < 1e21 {
		s = strconv.FormatFloat(f, 'f', -1, 64)
	}
	lead := leadingInt.FindString(s)
	if lead == "" {
		return 0, errBadTime
	}
	f, _ := strconv.ParseFloat(strings.TrimSpace(lead), 64) // out of range is +-Inf, refused as an invalid time
	return f, nil
}

// parseStreams is utils/loki parseStreams: one entry per value, timestamp from nanoseconds. A
// result without `values` (a LogQL metric query's vector) fails as it does in TypeScript; the
// first element of a value, a matrix's number included, goes through parseInt as there.
func parseStreams(data json.RawMessage) ([]entry, error) {
	var d struct {
		Result []struct {
			Stream json.RawMessage   `json:"stream"`
			Values []json.RawMessage `json:"values"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &d); err != nil || d.Result == nil {
		return nil, errors.New("unexpected response: no result field")
	}
	out := []entry{}
	for _, s := range d.Result {
		if s.Values == nil {
			return nil, errors.New("Cannot read properties of undefined (reading 'map')")
		}
		for _, raw := range s.Values {
			var v []json.RawMessage
			if json.Unmarshal(raw, &v) != nil {
				return nil, errors.New("unexpected response: bad log value")
			}
			e, err := newEntry(s.Stream, v)
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
	}
	return out, nil
}

func newEntry(stream json.RawMessage, v []json.RawMessage) (entry, error) {
	if len(v) == 0 {
		return entry{}, errBadTime
	}
	ns, err := parseInt(v[0])
	if err != nil {
		return entry{}, err
	}
	iso := ""
	if math.Abs(ns/1e6) <= 8.64e15 {
		iso = mcpserver.ISOFromMillis(ns / 1e6)
	}
	if iso == "" {
		return entry{}, errBadTime
	}
	e := entry{Timestamp: iso, Labels: stream}
	if len(v) > 1 {
		e.Line = v[1]
	}
	return e, nil
}

// explained: an answer without log lines gets one follow-up question to Loki — which namespaces hold ANY line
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
	var (
		entries []entry
	)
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
	var (
		entries []entry
	)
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
	// Unlike the other tools, /index/stats answers a flat body with no `data` wrapper.
	body, err := c.http.Get(ctx, "/loki/api/v1/index/stats", window(url.Values{"query": {q}}, a))
	if err == nil && !json.Valid(body) {
		err = errors.New("unexpected response: not JSON")
	}
	if err != nil {
		return nil, mcpserver.WithUpstream(service, "Failed to get Loki stats", err)
	}
	return json.RawMessage(body), nil
}
