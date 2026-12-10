package intake

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

var bearerRe = regexp.MustCompile(`(?i)^Bearer\s+(.+)$`)

// bearerToken is TS bearerToken: the token of an Authorization: Bearer header, or "" and false.
func bearerToken(h string) (string, bool) {
	m := bearerRe.FindStringSubmatch(jsstr.Trim(h))
	if m == nil {
		return "", false
	}
	return jsstr.Trim(m[1]), true
}

func (r *Router) authorized(req *http.Request) bool {
	if r.Token == "" {
		return true
	}
	got, ok := bearerToken(req.Header.Get("Authorization"))
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(r.Token))
	return ok && subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func writeJSON(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}

// Handler is POST /alert. Bearer-token gated unless ALERT_WEBHOOK_TOKEN is unset (a warning is
// logged once, as TS does). It acknowledges at once with 200: an investigation takes minutes, and
// holding the connection open makes Alertmanager time out and retry the whole batch. Routing runs in
// the background on a context that outlives the request.
func (r *Router) Handler() http.Handler {
	if r.Token == "" {
		slog.Warn("ALERT_WEBHOOK_TOKEN not set — /alert is UNAUTHENTICATED. Anyone who can reach this port can trigger " +
			"investigations and remediation proposals. Set it and configure Alertmanager http_config.authorization.credentials.")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.NotFound(w, req)
			return
		}
		if !r.authorized(req) {
			writeJSON(w, http.StatusUnauthorized, `{"ok":false,"error":"unauthorized"}`)
			return
		}
		var p Payload
		if err := json.NewDecoder(req.Body).Decode(&p); err != nil || p.Alerts == nil {
			writeJSON(w, http.StatusBadRequest, `{"ok":false,"error":"invalid alertmanager payload"}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"ok":true}`)
		ctx := context.WithoutCancel(req.Context())
		r.bg.Add(1)
		go func() {
			defer r.bg.Done()
			r.HandleAlert(ctx, p)
		}()
	})
}
