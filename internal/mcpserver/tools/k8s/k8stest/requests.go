package k8stest

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Request is one call a tool made to the mock apiserver. TypeScript's mock logged the same shape,
// so a write tool's requests are compared with what the TypeScript handler sent: method, path,
// query (sorted), and for a request with a body its content type (which picks the patch strategy)
// and the decoded body.
type Request struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Query       string `json:"query"`
	ContentType string `json:"contentType,omitempty"`
	Body        any    `json:"body,omitempty"`
}

type recorder struct {
	mu   sync.Mutex
	reqs []Request
}

func (r *recorder) add(h *http.Request) Request {
	q := h.URL.Query()
	var parts []string
	for k, vs := range q {
		for _, v := range vs {
			parts = append(parts, k+"="+v)
		}
	}
	sort.Strings(parts)
	req := Request{Method: h.Method, Path: h.URL.Path, Query: strings.Join(parts, "&")}
	if raw, _ := io.ReadAll(h.Body); len(raw) > 0 {
		req.ContentType = h.Header.Get("Content-Type")
		_ = json.Unmarshal(raw, &req.Body)
	}
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	return req
}

func (r *recorder) all() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Request{}, r.reqs...)
}

// CheckRequests compares the requests a tool sent with the JSON log the TypeScript handler left.
func CheckRequests(t *testing.T, got []Request, want []byte) {
	t.Helper()
	var w []Request
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 && len(w) == 0 {
		return
	}
	if !reflect.DeepEqual(got, w) {
		g, _ := json.Marshal(got)
		x, _ := json.Marshal(w)
		t.Errorf("requests differ\n got: %s\nwant: %s", g, x)
	}
}
