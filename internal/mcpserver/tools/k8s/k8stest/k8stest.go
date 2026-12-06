// Package k8stest runs a tool package's testdata/cases.json against a mock apiserver and compares
// each result with <case>.expected.json, which the TypeScript handler printed (JSON.stringify of
// its result, secrets redacted) when the same case ran against the same routes.
package k8stest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Case is one tool call and the apiserver answers it gets. A route key is a path, optionally
// preceded by a method ("PATCH /apis/...") and followed by "?k=v&k=v" query parameters that must
// all be present; the most specific match wins.
// A route value is a fixture name (testdata/<name>.json, 200) or {status, type, body}.
type Case struct {
	Name   string                     `json:"name"`
	Tool   string                     `json:"tool"`
	Args   mcpserver.Args             `json:"args"`
	Routes map[string]json.RawMessage `json:"routes"`
	// Prom answers Prometheus: a key is a substring of the PromQL (the longest one wins), a value
	// a fixture name or {status, type, body}. A query nothing matches gets a 404.
	Prom map[string]json.RawMessage `json:"prom"`
}

type reply struct {
	Status int    `json:"status"`
	Type   string `json:"type"`
	Body   string `json:"body"`
}

// Config is the configuration the tests run with (K8S_LIST_LIMIT 100, UPSTREAM_TIMEOUT_SECONDS 30).
func Config() mcpserver.Config {
	return mcpserver.Config{K8sListLimit: 100, UpstreamTimeout: 30 * time.Second}
}

// withProm serves prom as the Prometheus of a Config.
func withProm(t *testing.T, prom map[string]json.RawMessage) mcpserver.Config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rp, err := matchProm(r.URL.Query().Get("query"), prom)
		if err != nil {
			t.Errorf("mock prometheus: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if rp == nil {
			rp = &reply{404, "application/json", `{"status":"error","errorType":"not_found","error":"no mock"}`}
		}
		w.Header().Set("Content-Type", rp.Type)
		w.WriteHeader(rp.Status)
		_, _ = w.Write([]byte(rp.Body))
	}))
	t.Cleanup(srv.Close)
	cfg := Config()
	cfg.Prometheus.URL = srv.URL
	return cfg
}

func matchProm(query string, prom map[string]json.RawMessage) (*reply, error) {
	best := ""
	for key := range prom {
		if strings.Contains(query, key) && len(key) > len(best) {
			best = key
		}
	}
	if best == "" {
		return nil, nil
	}
	return decodeReply(prom[best])
}

func decodeReply(rv json.RawMessage) (*reply, error) {
	var fixture string
	if json.Unmarshal(rv, &fixture) == nil {
		b, err := os.ReadFile(filepath.Join("testdata", fixture+".json"))
		return &reply{200, "application/json", string(b)}, err
	}
	rp := reply{Status: 200, Type: "application/json"}
	return &rp, json.Unmarshal(rv, &rp)
}

// Run executes every case in testdata/cases.json against the tools build returns.
func Run(t *testing.T, build func(*k8s.Clients, mcpserver.Config) []mcpserver.Tool) {
	t.Helper()
	for _, c := range Cases(t) {
		t.Run(c.Name, func(t *testing.T) {
			got, reqs := CallRec(t, build, c)
			want, err := os.ReadFile(filepath.Join("testdata", c.Name+".expected.json"))
			if err != nil {
				t.Fatal(err)
			}
			if w := strings.TrimSuffix(string(want), "\n"); got != w {
				t.Errorf("\n got: %s\nwant: %s", got, w)
			}
			if raw, err := os.ReadFile(filepath.Join("testdata", c.Name+".requests.json")); err == nil {
				CheckRequests(t, reqs, raw)
			}
		})
	}
}

// Call runs one case through mcpserver.Invoke and returns the text a transport would send.
func Call(t *testing.T, build func(*k8s.Clients, mcpserver.Config) []mcpserver.Tool, c Case) string {
	t.Helper()
	text, _ := CallRec(t, build, c)
	return text
}

// CallRec is Call that also returns every request the tool sent the mock apiserver, in order.
func CallRec(t *testing.T, build func(*k8s.Clients, mcpserver.Config) []mcpserver.Tool, c Case) (string, []Request) {
	t.Helper()
	clients, rec := serve(t, c.Routes)
	for _, tl := range build(clients, withProm(t, c.Prom)) {
		if tl.Name != c.Tool {
			continue
		}
		raw, err := json.Marshal(c.Args)
		if err != nil {
			t.Fatal(err)
		}
		return mcpserver.Invoke(context.Background(), tl, raw, 35*time.Second).Text, rec.all() // validation and redaction as served
	}
	t.Fatalf("no tool %s", c.Tool)
	return "", nil
}

// CallRaw runs a tool with raw JSON arguments against an apiserver that answers 404 to everything,
// for calls that must fail before any read.
func CallRaw(t *testing.T, build func(*k8s.Clients, mcpserver.Config) []mcpserver.Tool, tool, args string) string {
	t.Helper()
	clients, _ := serve(t, nil)
	for _, tl := range build(clients, Config()) {
		if tl.Name == tool {
			return mcpserver.Invoke(context.Background(), tl, json.RawMessage(args), 35*time.Second).Text
		}
	}
	t.Fatalf("no tool %s", tool)
	return ""
}

func serve(t *testing.T, routes map[string]json.RawMessage) (*k8s.Clients, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		if bad := rejectsJSONPatch(r, rec); bad {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"error decoding patch: json: cannot unmarshal object into Go value of type []handlers.jsonPatchOp","reason":"BadRequest","code":400}`))
			return
		}
		rp, err := match(r, routes)
		if err != nil {
			t.Errorf("mock apiserver: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if rp == nil {
			rp = &reply{404, "application/json", `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"no mock for ` + r.URL.Path + `","reason":"NotFound","code":404}`}
		}
		w.Header().Set("Content-Type", rp.Type)
		w.WriteHeader(rp.Status)
		_, _ = w.Write([]byte(rp.Body))
	}))
	t.Cleanup(srv.Close)
	c, err := k8s.FromREST(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c, rec
}

// match picks the route for r; a broken fixture is an error (t.Fatal may not run off the test goroutine).
func match(r *http.Request, routes map[string]json.RawMessage) (*reply, error) {
	best, bestN := "", -1
	for key := range routes {
		method, rest := "", key
		if m, p, ok := strings.Cut(key, " "); ok && !strings.HasPrefix(key, "/") {
			method, rest = m, p
		}
		path, query, _ := strings.Cut(rest, "?")
		want, _ := url.ParseQuery(query)
		if (method != "" && method != r.Method) || path != r.URL.Path || !subset(want, r.URL.Query()) {
			continue
		}
		n := 2 * len(want) // a method-specific route beats the same route without one
		if method != "" {
			n++
		}
		if n > bestN || (n == bestN && key < best) {
			best, bestN = key, n
		}
	}
	if bestN < 0 {
		return nil, nil
	}
	return decodeReply(routes[best])
}

func subset(want, got url.Values) bool {
	for k, vs := range want {
		if len(got[k]) == 0 || got[k][0] != vs[0] {
			return false
		}
	}
	return true
}

// Cases loads testdata/cases.json for a test that runs one case by name.
func Cases(t *testing.T) []Case {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []Case
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

// rejectsJSONPatch is the real apiserver's answer to a JSON Patch whose body is an object (a JSON
// Patch is an array of operations): 400, whatever the route says.
func rejectsJSONPatch(r *http.Request, rec *recorder) bool {
	if r.Method != http.MethodPatch || r.Header.Get("Content-Type") != "application/json-patch+json" {
		return false
	}
	all := rec.all()
	_, isObject := all[len(all)-1].Body.(map[string]any)
	return isObject
}
