package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/logger"
)

func ok(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func do(h http.Handler, auth string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestBearerAuthRejectsMissingAndWrong(t *testing.T) {
	h := BearerAuth("secret")(http.HandlerFunc(ok))
	for _, a := range []string{"", "Bearer x", "Bearer ", "Basic secret", "bearer secret"} {
		w := do(h, a)
		if w.Code != 401 || w.Body.String() != `{"error":"unauthorized"}` {
			t.Fatalf("%q: %d %s", a, w.Code, w.Body)
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("content-type %q", ct)
		}
	}
}

func TestBearerAuthAcceptsExact(t *testing.T) {
	if w := do(BearerAuth("secret")(http.HandlerFunc(ok)), "Bearer secret"); w.Code != 204 {
		t.Fatalf("code %d", w.Code)
	}
}

func TestBearerAuthComparesHashes(t *testing.T) {
	long := strings.Repeat("a", 64)
	for _, tc := range [][2]string{{"x", long}, {long, "x"}} {
		if w := do(BearerAuth(tc[0])(http.HandlerFunc(ok)), "Bearer "+tc[1]); w.Code != 401 {
			t.Fatalf("code %d", w.Code)
		}
	}
}

func TestRecoverTurnsPanicInto500(t *testing.T) {
	w := do(Recover(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })), "")
	if w.Code != 500 || w.Body.String() != `{"error":"Internal server error"}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// headers already written: no second status, no body appended
	w = do(Recover(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		panic("late")
	})), "")
	if w.Code != 202 || w.Body.Len() != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestRequestIDReachesHandlerContext(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	h := RequestID(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		logger.FromContext(r.Context()).Info("probe")
	}))
	do(h, "")
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if id, _ := rec["correlationId"].(string); len(id) != 36 {
		t.Fatalf("correlationId %v", rec["correlationId"])
	}
}

func TestLoggingLogsHTTPLine(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	if w := do(RequestID(Logging(http.HandlerFunc(ok))), ""); w.Code != 204 {
		t.Fatalf("code %d", w.Code)
	}
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["msg"] != "http" || rec["method"] != "POST" || rec["path"] != "/mcp" || rec["status"] != float64(204) || rec["correlationId"] == nil {
		t.Fatalf("%v", rec)
	}
	if _, ok := rec["durationMs"]; !ok {
		t.Fatalf("%v", rec)
	}
}

// bareWriter implements only ResponseWriter + Flusher (unlike httptest.ResponseRecorder).
type bareWriter struct {
	h       http.Header
	codes   []int
	body    bytes.Buffer
	flushes int
}

func (b *bareWriter) Header() http.Header         { return b.h }
func (b *bareWriter) WriteHeader(c int)           { b.codes = append(b.codes, c) }
func (b *bareWriter) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bareWriter) Flush()                      { b.flushes++ }

func TestWrappersKeepFlusher(t *testing.T) {
	bw := &bareWriter{h: http.Header{}}
	var isFlusher bool
	h := Logging(Recover(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f, okF := w.(http.Flusher)
		isFlusher = okF
		if okF {
			f.Flush()
		}
	})))
	h.ServeHTTP(bw, httptest.NewRequest(http.MethodGet, "/", nil))
	if !isFlusher || bw.flushes != 1 {
		t.Fatalf("flusher=%v flushes=%d", isFlusher, bw.flushes)
	}
}

func TestRecoverAfterFlushWritesNothing(t *testing.T) {
	bw := &bareWriter{h: http.Header{}}
	Recover(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush() // implicit 200, no explicit WriteHeader
		panic("mid-stream")
	})).ServeHTTP(bw, httptest.NewRequest(http.MethodGet, "/", nil))
	if len(bw.codes) != 0 || bw.body.Len() != 0 {
		t.Fatalf("codes=%v body=%q", bw.codes, bw.body.String())
	}
}
