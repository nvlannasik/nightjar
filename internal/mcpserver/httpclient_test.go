package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPClientMapsFailuresLikeAxios(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			time.Sleep(300 * time.Millisecond)
		case "/bad":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"status":"error","error":"1:9: parse error"}`))
		}
	}))
	defer srv.Close()
	c := NewHTTPClient(nil, Upstream{URL: srv.URL + "/"}, 100*time.Millisecond)
	if _, err := c.Get(context.Background(), "/slow", nil); err == nil || err.Error() != "timeout of 100ms exceeded" {
		t.Errorf("timeout: %v", err)
	}
	_, err := c.Get(context.Background(), "/bad", nil)
	if got := WithUpstream("prometheus", "Prometheus query failed", err).Error(); got != "Prometheus query failed: 400 1:9: parse error" {
		t.Errorf("got %s", got)
	}
}
