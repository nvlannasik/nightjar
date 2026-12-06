package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// testdata/agentbuilder_expected.json is the output of the TypeScript functions (worker
// src/agent-builder.ts) run on the same fixtures by a throwaway tsx script against a local mock
// server; never edited by hand.
type abGolden struct {
	Prompts []struct {
		Name     string                `json:"name"`
		System   string                `json:"system"`
		Messages []wire.Message        `json:"messages"`
		Tools    []wire.ToolDefinition `json:"tools"`
		Expected string                `json:"expected"`
	} `json:"prompts"`
	Parse []struct {
		Name     string          `json:"name"`
		Text     string          `json:"text"`
		Expected json.RawMessage `json:"expected"`
	} `json:"parse"`
	Extract []struct {
		Name     string `json:"name"`
		Data     any    `json:"data"`
		Expected struct {
			Text  *string `json:"text"`
			Error *string `json:"error"`
		} `json:"expected"`
	} `json:"extract"`
	HTTP []struct {
		Name    string `json:"name"`
		TraceID string `json:"traceId"`
		Replies []struct {
			Status int `json:"status"`
			Body   any `json:"body"`
		} `json:"replies"`
		Requests []struct {
			Method      string `json:"method"`
			Path        string `json:"path"`
			XAPIKey     string `json:"xapikey"`
			ContentType string `json:"contentType"`
			Body        any    `json:"body"`
		} `json:"requests"`
		Result struct {
			Response *wire.Response `json:"response"`
			Error    *string        `json:"error"`
		} `json:"result"`
	} `json:"http"`
}

func loadGolden(t *testing.T) abGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/agentbuilder_expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var g abGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Ports the prompt cases of agent-builder.test.ts (optional marker, system first, no tools,
// tool_use round trip, several tool_use) plus escaping, empty turns and odd schemas.
func TestToAgentBuilderPromptMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Prompts {
		t.Run(c.Name, func(t *testing.T) {
			if got := ToAgentBuilderPrompt(c.System, c.Messages, c.Tools); got != c.Expected {
				t.Fatalf("prompt differs from TS\n got: %q\nwant: %q", got, c.Expected)
			}
		})
	}
}

func TestExtractTextMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Extract {
		t.Run(c.Name, func(t *testing.T) {
			got, err := ExtractText(c.Data)
			switch {
			case c.Expected.Error != nil:
				if err == nil || err.Error() != *c.Expected.Error {
					t.Fatalf("err = %v, want %q", err, *c.Expected.Error)
				}
			case err != nil || got != *c.Expected.Text:
				t.Fatalf("got %q, %v; want %q", got, err, *c.Expected.Text)
			}
		})
	}
}

// Covers fence stripping, tool-call repair (the real L1 reply), positional ids, args as a
// string, prose that mentions tool_calls, and null for an unrepairable request.
func TestParseReplyMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Parse {
		t.Run(c.Name, func(t *testing.T) {
			got, ok := ParseReply(c.Text)
			if string(c.Expected) == "null" {
				if ok {
					t.Fatalf("want unparseable, got %s", asJSON(t, got))
				}
				return
			}
			var want wire.Response
			if err := json.Unmarshal(c.Expected, &want); err != nil {
				t.Fatal(err)
			}
			if !ok || asJSON(t, got) != asJSON(t, want) {
				t.Fatalf("got %v %s\nwant %s", ok, asJSON(t, got), asJSON(t, want))
			}
		})
	}
}

func TestRepairKeepsPromQLBraces(t *testing.T) {
	var l1 string
	for _, c := range loadGolden(t).Parse {
		if c.Name == "l1_real_repaired" {
			l1 = c.Text
		}
	}
	res, ok := ParseReply(l1)
	if !ok || len(res.Content) != 7 || res.Content[6].Name != "loki_query_range" {
		t.Fatalf("not repaired into seven calls: %v %+v", ok, res)
	}
	q, _ := res.Content[5].Input["query"].(string)
	if !strings.Contains(q, "{namespace='payment'") {
		t.Fatalf("PromQL braces eaten: %q", q)
	}
}

func TestAgentBuilderCallMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).HTTP {
		t.Run(c.Name, func(t *testing.T) {
			var seen []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body any
				_ = json.NewDecoder(r.Body).Decode(&body)
				seen = append(seen, map[string]any{"method": r.Method, "path": r.URL.Path,
					"xapikey": r.Header.Get("x-api-key"), "contentType": r.Header.Get("Content-Type"), "body": body})
				rep := c.Replies[min(len(seen), len(c.Replies))-1]
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(rep.Status)
				b, _ := response.Marshal(rep.Body)
				_, _ = w.Write(b)
			}))
			defer srv.Close()
			g := loadGolden(t).Prompts[0]
			got, err := AgentBuilderCall(context.Background(), srv.Client(), srv.URL+"/api/v1/run/flow-1", "sekret-key", c.TraceID, g.System, g.Messages, g.Tools)

			if len(seen) != len(c.Requests) {
				t.Fatalf("%d requests, TS sent %d", len(seen), len(c.Requests))
			}
			for i, w := range c.Requests {
				want := map[string]any{"method": w.Method, "path": w.Path, "xapikey": w.XAPIKey, "contentType": w.ContentType, "body": w.Body}
				if !reflect.DeepEqual(seen[i], want) {
					t.Fatalf("request %d differs\n got: %v\nwant: %v", i, seen[i], want)
				}
			}
			if c.Result.Error != nil {
				if err == nil || err.Error() != *c.Result.Error {
					t.Fatalf("err = %v, want %q", err, *c.Result.Error)
				}
				return
			}
			if err != nil || asJSON(t, got) != asJSON(t, c.Result.Response) {
				t.Fatalf("got %s, %v\nwant %s", asJSON(t, got), err, asJSON(t, c.Result.Response))
			}
			if got.Usage != nil {
				t.Fatal("agent-builder reports no usage")
			}
		})
	}
}

func TestAgentBuilderErrorsNeverCarryURLOrKey(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL + "/api/v1/run/secret-flow"
	srv.Close() // connection refused
	_, err := AgentBuilderCall(context.Background(), http.DefaultClient, url, "sekret-key", "", "s", nil, nil)
	if err == nil || strings.Contains(err.Error(), "secret-flow") || strings.Contains(err.Error(), "sekret-key") ||
		strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error leaks the endpoint or key: %v", err)
	}
}
