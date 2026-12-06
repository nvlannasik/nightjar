//go:build parity

// Package parity compares the Go MCP server with the TypeScript one on a live cluster.
// Run: TS_MCP_URL=… GO_MCP_URL=… MCP_AUTH_TOKEN=… go test -tags parity ./internal/mcpserver/parity -v
package parity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type call struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args"`
}

type result struct {
	IsError bool
	Text    string
}

func post(url, token string, tool string, args any) (result, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return result{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	payload := raw
	for _, line := range strings.Split(string(raw), "\n") {
		if d, ok := strings.CutPrefix(line, "data: "); ok {
			payload = []byte(d)
		}
	}
	var env struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct{ Message string } `json:"error"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return result{}, fmt.Errorf("status %d, unparsable reply: %w", resp.StatusCode, err)
	}
	if env.Error != nil {
		return result{}, fmt.Errorf("rpc error: %s", env.Error.Message)
	}
	if len(env.Result.Content) == 0 {
		return result{}, fmt.Errorf("no content")
	}
	return result{IsError: env.Result.IsError, Text: env.Result.Content[0].Text}, nil
}

// shape renders ordered key paths and value types; arrays collapse to the set of their element shapes.
func wholeShape(text string) (string, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	s, err := shape(dec)
	if err != nil {
		return "", err
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", fmt.Errorf("trailing data")
	}
	return s, nil
}

func shape(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	switch v := tok.(type) {
	case json.Delim:
		if v == '{' {
			var parts []string
			for dec.More() {
				k, _ := dec.Token()
				s, err := shape(dec)
				if err != nil {
					return "", err
				}
				parts = append(parts, fmt.Sprintf("%q:%s", k, s))
			}
			_, _ = dec.Token()
			return "{" + strings.Join(parts, ",") + "}", nil
		}
		var elems []string
		for dec.More() {
			s, err := shape(dec)
			if err != nil {
				return "", err
			}
			if !slices.Contains(elems, s) {
				elems = append(elems, s)
			}
		}
		_, _ = dec.Token()
		slices.Sort(elems)
		return "[" + strings.Join(elems, "|") + "]", nil
	case string:
		return "string", nil
	case float64:
		return "number", nil
	case bool:
		return "boolean", nil
	}
	return "null", nil
}

// textOnlyDeviations: both servers fail (isError), but TS fails with a bare TypeError because it
// returns res.data.data of Loki's flat /index/stats body (undefined), Go with a clear message.
var textOnlyDeviations = map[string]bool{"loki_get_stats": true}

func compare(tool string, a, b result) string {
	if textOnlyDeviations[tool] && a.IsError && b.IsError {
		return ""
	}
	if a.IsError && b.IsError {
		// a read tool failing on both servers means the arguments are wrong, not that parity holds
		return fmt.Sprintf("both servers error (bad arguments?): ts=%.150q go=%.150q", a.Text, b.Text)
	}
	if a.IsError != b.IsError {
		return fmt.Sprintf("isError ts=%v go=%v; ts=%.150q go=%.150q", a.IsError, b.IsError, a.Text, b.Text)
	}
	sa, ea := wholeShape(a.Text)
	sb, eb := wholeShape(b.Text)
	if ea != nil || eb != nil {
		if (ea == nil) != (eb == nil) {
			return fmt.Sprintf("json vs text: ts=%.150q go=%.150q", a.Text, b.Text)
		}
		la, _, _ := strings.Cut(a.Text, "\n")
		lb, _, _ := strings.Cut(b.Text, "\n")
		if la != lb {
			return fmt.Sprintf("first line ts=%.150q go=%.150q", la, lb)
		}
		return ""
	}
	if sa != sb {
		return fmt.Sprintf("shape\n  ts=%.1500s\n  go=%.1500s", sa, sb)
	}
	return ""
}

// walk finds the first string under a key named traceID/traceId.
func walk(v any) string {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range []string{"traceID", "traceId"} {
			if s, ok := x[k].(string); ok {
				return s
			}
		}
		for _, e := range x {
			if s := walk(e); s != "" {
				return s
			}
		}
	case []any:
		for _, e := range x {
			if s := walk(e); s != "" {
				return s
			}
		}
	}
	return ""
}

func TestLiveParity(t *testing.T) {
	tsURL, goURL, token := os.Getenv("TS_MCP_URL"), os.Getenv("GO_MCP_URL"), os.Getenv("MCP_AUTH_TOKEN")
	if tsURL == "" || goURL == "" {
		t.Skip("TS_MCP_URL and GO_MCP_URL are required")
	}
	raw, err := os.ReadFile("../testdata/parity_calls.json")
	if err != nil {
		t.Fatal(err)
	}
	var calls []call
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 56 {
		t.Fatalf("want 56 read-tool calls, have %d", len(calls))
	}
	traceID := ""
	if r, err := post(tsURL, token, "tracing_search", map[string]any{"service": "devops-mcp-server", "limit": 1}); err == nil {
		var v any
		_ = json.Unmarshal([]byte(r.Text), &v)
		traceID = walk(v)
	}
	if traceID == "" {
		t.Fatal("no traceId from tracing_search on the TS server")
	}
	pod := ""
	if r, err := post(tsURL, token, "k8s_list_pods", map[string]any{"namespace": "sample-apps"}); err == nil {
		var pods []struct{ Name, Status string }
		_ = json.Unmarshal([]byte(r.Text), &pods)
		for _, p := range pods {
			if strings.HasPrefix(p.Name, "orders-api-") && p.Status == "Running" {
				pod = p.Name
				break
			}
		}
	}
	if pod == "" {
		t.Fatal("no running orders-api pod in sample-apps")
	}
	now := time.Now().UTC()
	repl := strings.NewReplacer("{{now}}", now.Format(time.RFC3339), "{{now-5m}}", now.Add(-5*time.Minute).Format(time.RFC3339),
		"{{now-1h}}", now.Add(-time.Hour).Format(time.RFC3339), "{{traceId}}", traceID, "{{pod}}", pod)
	for _, c := range calls {
		t.Run(c.Tool, func(t *testing.T) {
			b, _ := json.Marshal(c.Args)
			var args map[string]any
			_ = json.Unmarshal([]byte(repl.Replace(string(b))), &args)
			var diff string
			for attempt := 0; attempt < 2; attempt++ { // the cluster moves between the two calls: retry once
				a, ea := post(tsURL, token, c.Tool, args)
				g, eg := post(goURL, token, c.Tool, args)
				if ea != nil || eg != nil {
					diff = fmt.Sprintf("transport ts=%v go=%v", ea, eg)
					continue
				}
				if diff = compare(c.Tool, a, g); diff == "" {
					return
				}
			}
			t.Error(diff)
		})
	}
}
