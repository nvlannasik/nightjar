package gitops

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// registry is a v2 registry behind a Bearer challenge, as Docker Hub answered on 2026-11-24: 401 with
// a challenge, an anonymous token, then the manifest status. It records every request it served.
type registry struct {
	*httptest.Server
	mu        sync.Mutex
	calls     []string
	status    int    // the manifest answer once the token is presented
	challenge string // "" = the default Bearer challenge pointing at /token
	tokenBody string
	hang      bool
}

func newRegistry(t *testing.T, status int) *registry {
	t.Helper()
	r := &registry{status: status, tokenBody: `{"token":"t0k"}`}
	r.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.calls = append(r.calls, req.Method+" "+req.URL.RequestURI())
		r.mu.Unlock()
		if r.hang {
			select {
			case <-req.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		if req.URL.Path == "/token" {
			if req.Header.Get("Authorization") != "" {
				t.Error("the token request must be anonymous")
			}
			_, _ = w.Write([]byte(r.tokenBody))
			return
		}
		if req.Header.Get("Authorization") != "Bearer t0k" {
			ch := r.challenge
			if ch == "" {
				ch = fmt.Sprintf(`Bearer realm="%s/token",service="registry.docker.io",scope="repository:nvlannasik/devops-ai-agent:pull"`, r.URL)
			}
			w.Header().Set("Www-Authenticate", ch)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(r.status)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *registry) image(rest string) string {
	return strings.TrimPrefix(r.URL, "https://") + "/" + rest
}

func TestImageExistsFollowsTheTokenChallengeOnce(t *testing.T) {
	for status, want := range map[int]ImageAnswer{
		200: {Verdict: ImageFound},
		404: {Verdict: ImageMissing},
		401: {Why: "the registry answered 401"}, // Hub: private and nonexistent look alike
		500: {Why: "the registry answered 500"},
	} {
		r := newRegistry(t, status)
		got := ImageExists(context.Background(), r.Client(), r.image("nvlannasik/devops-ai-agent:latest"))
		if got != want {
			t.Errorf("status %d: got %+v, want %+v", status, got, want)
		}
		if status != 200 {
			continue
		}
		wantCalls := []string{
			"HEAD /v2/nvlannasik/devops-ai-agent/manifests/latest",
			"GET /token?service=registry.docker.io&scope=repository%3Anvlannasik%2Fdevops-ai-agent%3Apull",
			"HEAD /v2/nvlannasik/devops-ai-agent/manifests/latest",
		}
		if !reflect.DeepEqual(r.calls, wantCalls) {
			t.Errorf("calls %q, want %q", r.calls, wantCalls)
		}
	}
}

func TestImageExistsNotAVerdict(t *testing.T) {
	r := newRegistry(t, 200)
	hc := r.Client()
	ctx := context.Background()
	r.challenge = `Basic realm="registry"`
	if got := ImageExists(ctx, hc, r.image("x:1")); got.Why != "the registry wants credentials" || got.Verdict != ImageUnknown {
		t.Errorf("basic challenge: %+v", got)
	}
	r.challenge, r.tokenBody = "", `{}`
	if got := ImageExists(ctx, hc, r.image("x:1")); got.Why != "no anonymous token" {
		t.Errorf("no token: %+v", got)
	}
	r.tokenBody = `{"access_token":"t0k"}`
	if got := ImageExists(ctx, hc, r.image("x:1")); got.Verdict != ImageFound {
		t.Errorf("access_token form: %+v", got)
	}
	r.challenge = fmt.Sprintf(`Bearer realm="%s/token",service="s"`, r.URL) // no scope: the repository's own
	r.calls = nil
	ImageExists(ctx, hc, r.image("o/x:1"))
	if !strings.Contains(strings.Join(r.calls, " "), "GET /token?service=s&scope=repository%3Ao%2Fx%3Apull") {
		t.Errorf("default scope: %q", r.calls)
	}
	if got := ImageExists(ctx, hc, "two words"); got.Why != "not an image reference" {
		t.Errorf("not a reference: %+v", got)
	}
}

func TestImageExistsNetworkErrorAndTimeoutAreNotAVerdict(t *testing.T) {
	r := newRegistry(t, 200)
	img, hc := r.image("x:1"), r.Client()
	r.hang = true
	start := time.Now()
	got := imageExists(context.Background(), hc, img, 50*time.Millisecond)
	if got.Verdict != ImageUnknown || got.Why != "The operation was aborted due to timeout" || time.Since(start) > 2*time.Second {
		t.Errorf("timeout: %+v after %v", got, time.Since(start))
	}
	r.Close()
	got = ImageExists(context.Background(), hc, img)
	if got.Verdict != ImageUnknown || got.Why == "" || len(got.Why) > 80 {
		t.Errorf("network error: %+v", got)
	}
	if c := ImageCheck(got, "x:1"); c.Status != "unknown" {
		t.Errorf("a network error is unknown, never ok: %+v", c)
	}
}

func TestRegistryCheck(t *testing.T) {
	r := newRegistry(t, 404)
	c := RegistryCheck(context.Background(), r.Client(), r.image("x:9"))
	if c.Name != "Image exists" || c.Status != "warn" || !strings.Contains(c.Detail, "does NOT exist in its registry (manifest 404)") {
		t.Errorf("%+v", c)
	}
}

func TestSearchEncodeIsURLSearchParams(t *testing.T) {
	if got := searchEncode("repository:a/b~c*d e"); got != "repository%3Aa%2Fb%7Ec*d+e" {
		t.Error(got)
	}
}
