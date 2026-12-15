package gitops

import (
	"context"
	"strings"
	"testing"
)

// M20: a network error names its cause, not the manifest URL that used to fill the 80 characters.
func TestImageExistsNetworkErrorNamesTheCause(t *testing.T) {
	r := newRegistry(t, 200)
	img, hc := r.image("nvlannasik/devops-ai-agent:latest"), r.Client()
	r.Close()
	got := ImageExists(context.Background(), hc, img)
	if got.Verdict != ImageUnknown || got.Why == "" || strings.Contains(got.Why, "https://") || strings.HasPrefix(got.Why, "Head ") {
		t.Errorf("network error: %+v", got)
	}
}

// M20: a challenge whose token realm is not https is not followed: no request leaves for it.
func TestImageExistsFollowsOnlyAnHTTPSRealm(t *testing.T) {
	r := newRegistry(t, 200)
	for _, realm := range []string{"http://" + strings.TrimPrefix(r.URL, "https://") + "/token", "file:///etc/passwd", "/token"} {
		r.challenge, r.calls = `Bearer realm="`+realm+`",service="s"`, nil
		got := ImageExists(context.Background(), r.Client(), r.image("x:1"))
		if got.Verdict != ImageUnknown || got.Why != "the token realm is not https" || len(r.calls) != 1 {
			t.Errorf("realm %q: %+v, calls %q", realm, got, r.calls)
		}
	}
}
