package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func serve(a *Agent, method, path, auth, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	return rec
}

// TS: `{ok, mode, checks}` with one check per configured dependency, 200 when all are up and 503 when one
// is down, so the readiness probe stops routing to a pod that cannot investigate.
func TestHealthShapeAndStatus(t *testing.T) {
	srv := fakeMCP(t)
	a := build(t, env(t, srv.URL, nil), external(&slackx.Fake{}))

	rec := serve(a, http.MethodGet, "/health", "", "")
	if rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true,"mode":"socket","checks":{"mcp":"up"}}` {
		t.Errorf("healthy: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}

	srv.CloseClientConnections()
	srv.Close()
	rec = serve(a, http.MethodGet, "/health", "", "")
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"ok":false,"mode":"socket","checks":{"mcp":"down"}}` {
		t.Errorf("MCP down: %d %s", rec.Code, rec.Body)
	}
}

// POST /alert is the intake router's webhook: bearer-gated, the 100 kB cap, an immediate ack, and the
// group routed into the alert channel. /vm/* exists only with VM_AGENT_TOKENS, as in TS.
func TestAlertRouteIsTheIntakeWebhook(t *testing.T) {
	srv := fakeMCP(t)
	sl := &slackx.Fake{}
	a := build(t, env(t, srv.URL, nil), external(sl))

	for _, c := range []struct {
		name, method, auth, body string
		code                     int
		want                     string
	}{
		{"no token", http.MethodPost, "", `{"alerts":[]}`, http.StatusUnauthorized, `{"ok":false,"error":"unauthorized"}`},
		{"wrong token", http.MethodPost, "Bearer nope", `{"alerts":[]}`, http.StatusUnauthorized, `{"ok":false,"error":"unauthorized"}`},
		{"not a payload", http.MethodPost, "Bearer hook-secret", `{"status":"firing"}`, http.StatusBadRequest, `{"ok":false,"error":"invalid alertmanager payload"}`},
		{"too big", http.MethodPost, "Bearer hook-secret", `{"alerts":[],"x":"` + strings.Repeat("a", 100*1024) + `"}`, http.StatusRequestEntityTooLarge, `{"ok":false,"error":"payload too large"}`},
		{"GET", http.MethodGet, "Bearer hook-secret", "", http.StatusNotFound, ""},
	} {
		rec := serve(a, c.method, "/alert", c.auth, c.body)
		if rec.Code != c.code || (c.want != "" && rec.Body.String() != c.want) {
			t.Errorf("%s: %d %s, want %d %s", c.name, rec.Code, rec.Body, c.code, c.want)
		}
	}

	payload := `{"status":"firing","groupLabels":{"alertname":"PodCrashLooping"},"commonLabels":{"alertname":"PodCrashLooping","namespace":"apps"},` +
		`"alerts":[{"status":"firing","labels":{"alertname":"PodCrashLooping","namespace":"apps","pod":"web-1"},"annotations":{"summary":"web-1 restarts"}}]}`
	rec := serve(a, http.MethodPost, "/alert", "Bearer hook-secret", payload)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true}` {
		t.Fatalf("firing group: %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(sl.Of(slackx.MethodPost)) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	posts := sl.Of(slackx.MethodPost)
	if len(posts) == 0 || posts[0].Channel != "C-ALERTS" || !strings.Contains(posts[0].Text, "PodCrashLooping") {
		t.Fatalf("the routed group posted %+v, want its alert in C-ALERTS", posts)
	}
	a.router.Wait()

	if rec := serve(a, http.MethodPost, "/vm/heartbeat", "Bearer x", `{}`); rec.Code != http.StatusNotFound {
		t.Errorf("/vm/heartbeat without VM_AGENT_TOKENS = %d, want 404", rec.Code)
	}
	withVM := build(t, env(t, srv.URL, map[string]string{"VM_AGENT_TOKENS": "vm1=secret"}), external(&slackx.Fake{}))
	if rec := serve(withVM, http.MethodPost, "/vm/heartbeat", "Bearer wrong", `{}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("/vm/heartbeat with a wrong token = %d, want 401", rec.Code)
	}
}

// postVmResult's message, as TS builds it: String(v ?? default) for the fields, the journal's last 2500
// UTF-16 units fenced when it has any text.
func TestVMResultTextIsTS(t *testing.T) {
	long := strings.Repeat("x", 3000)
	for _, c := range []struct {
		status string
		result map[string]any
		want   string
	}{
		{"refused", map[string]any{}, "🚫 *VM `vm1` refused the restart* — the unit is not in its own allowlist. Nothing ran."},
		{"succeeded", map[string]any{"exitCode": float64(0), "active": "active", "journal": "  \n"},
			"✅ *VM `vm1` restarted the unit* — exit code `0`, now `active`."},
		{"failed", map[string]any{"journal": long},
			"❌ *VM `vm1` could not restart the unit* — exit code `?`, now `unknown`.\n```" + long[500:] + "```"},
	} {
		if got := vmResultText("vm1", c.status, c.result); got != c.want {
			t.Errorf("%s: %q", c.status, got)
		}
	}
}

// gateSlack is a socket that connects when the test says so.
type gateSlack struct {
	fakeSlack
	ready chan struct{}
}

func (g gateSlack) Ready() <-chan struct{} { return g.ready }

// TS awaited app.start() before it listened: a pod that never reached Slack was never Ready. Go listens
// first, so /health answers 503 until the socket first connected, and a later drop never takes it back.
func TestHealthWaitsForTheSlackSocket(t *testing.T) {
	srv := fakeMCP(t)
	g := gateSlack{fakeSlack{&slackx.Fake{}}, make(chan struct{})}
	ext := external(&slackx.Fake{})
	ext.Slack = g
	a := build(t, env(t, srv.URL, nil), ext)

	rec := serve(a, http.MethodGet, "/health", "", "")
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"ok":false,"mode":"socket","checks":{"mcp":"up","slack":"down"}}` {
		t.Errorf("before connect: %d %s", rec.Code, rec.Body)
	}
	close(g.ready)
	rec = serve(a, http.MethodGet, "/health", "", "")
	if rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true,"mode":"socket","checks":{"mcp":"up"}}` {
		t.Errorf("after connect: %d %s", rec.Code, rec.Body)
	}
}

func TestAPIWithoutDatabaseIs503(t *testing.T) {
	srv := fakeMCP(t)
	a := build(t, env(t, srv.URL, nil), external(&slackx.Fake{}))
	rec := serve(a, http.MethodGet, "/api/v1/auth/me", "", "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"no_database"`) {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
}
