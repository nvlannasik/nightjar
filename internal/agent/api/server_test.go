package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPIMountedAndUnauthenticatedIs401(t *testing.T) {
	h := New(Deps{}).Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error.Code != "unauthenticated" {
		t.Fatalf("body %s (%v)", rec.Body, err)
	}
}

func TestLoginIsPublicAndNotImplemented(t *testing.T) {
	h := New(Deps{}).Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"a","password":"b"}`)))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
}
