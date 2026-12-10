package intake

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const body = `{"commonLabels":{"alertname":"KubernetesPodCrashLooping","namespace":"kube-system"},"alerts":[{"status":"firing","labels":{"alertname":"KubernetesPodCrashLooping","namespace":"kube-system"},"startsAt":"2026-10-13T10:10:00Z"}]}`

func post(h http.Handler, auth, b string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/alert", strings.NewReader(b))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestWebhookAuthPayloadAndAck(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Token = "s3cret"
	h := r.Handler()
	for _, auth := range []string{"", "Bearer wrong", "Basic s3cret", "Bearer"} {
		if rec := post(h, auth, body); rec.Code != 401 || rec.Body.String() != `{"ok":false,"error":"unauthorized"}` {
			t.Fatalf("auth %q: %d %s", auth, rec.Code, rec.Body)
		}
	}
	for _, b := range []string{``, `{`, `{"alerts":null}`, `{"commonLabels":{}}`, `[]`} {
		if rec := post(h, "Bearer s3cret", b); rec.Code != 400 || rec.Body.String() != `{"ok":false,"error":"invalid alertmanager payload"}` {
			t.Fatalf("body %q: %d %s", b, rec.Code, rec.Body)
		}
	}
	if len(w.invs[0].all()) != 0 || len(w.poster.Calls()) != 0 {
		t.Fatal("a refused request must start nothing")
	}
	// TS bearerToken: case-insensitive scheme, any whitespace, trimmed.
	rec := post(h, "bearer   s3cret  ", body)
	if rec.Code != 200 || rec.Body.String() != `{"ok":true}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	r.Wait() // the routing ran after the ack
	if len(w.invs[0].all()) != 1 {
		t.Fatal("the group is investigated in the background")
	}
}

func TestWebhookWithoutTokenIsOpenAndOnlyPostRoutes(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	h := r.Handler()
	if rec := post(h, "", body); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	r.Wait()
	req := httptest.NewRequest(http.MethodGet, "/alert", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("GET = %d", rec.Code)
	}
}

func TestWebhookResolvedOnlyPayloadRunsTheResolveLoop(t *testing.T) {
	w := newWorld(t)
	w.store.addRow(crash, "111.1")
	r := w.router()
	rb := `{"commonLabels":{"alertname":"KubernetesPodCrashLooping","namespace":"kube-system","cluster":"dev"},"alerts":[{"status":"resolved","labels":{"alertname":"KubernetesPodCrashLooping"},"endsAt":"2026-11-30T03:00:00Z"}]}`
	post(r.Handler(), "", rb)
	r.Wait()
	if got := closedPosts(w); len(got) != 1 || got[0].ThreadTS != "111.1" {
		t.Fatalf("closed = %+v", got)
	}
}

// TS express.json() caps a body at 100 kB and answers 413.
func TestWebhookBodyIsCapped(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	h := r.Handler()
	big := `{"alerts":[],"commonAnnotations":{"x":"` + strings.Repeat("a", MaxBodyBytes) + `"}}`
	if rec := post(h, "", big); rec.Code != 413 || rec.Body.String() != `{"ok":false,"error":"payload too large"}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	under := `{"alerts":[],"commonAnnotations":{"x":"` + strings.Repeat("a", MaxBodyBytes-100) + `"}}`
	if rec := post(h, "", under); rec.Code != 200 {
		t.Fatalf("just under the cap: %d", rec.Code)
	}
	r.Wait()
	if len(w.invs[0].all()) != 0 {
		t.Fatal("nothing started")
	}
}
