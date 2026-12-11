package intake

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// MaxBodyBytes is express.json()'s default limit (100 kB). Past it TS answers 413.
const MaxBodyBytes = 100 * 1024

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
	return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.NotFound(rw, req)
			return
		}
		if !r.authorized(req) {
			writeJSON(rw, http.StatusUnauthorized, `{"ok":false,"error":"unauthorized"}`)
			return
		}
		var p Payload
		err := json.NewDecoder(http.MaxBytesReader(rw, req.Body, MaxBodyBytes)).Decode(&p)
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(rw, http.StatusRequestEntityTooLarge, `{"ok":false,"error":"payload too large"}`)
			return
		}
		if err != nil || p.Alerts == nil {
			writeJSON(rw, http.StatusBadRequest, `{"ok":false,"error":"invalid alertmanager payload"}`)
			return
		}
		writeJSON(rw, http.StatusOK, `{"ok":true}`)
		// Routing is not a turn: it outlives the request and also the drain, or its cleanup (the
		// dedup claim released after a failed post) fails on a cancelled ctx and leaves the claim
		// held for 12 h. Only the turns it starts take the drain ctx (TurnCtx).
		ctx := context.WithoutCancel(req.Context())
		r.routing.Add(1)
		go func() {
			defer r.routing.Done()
			_ = slack.Guard(ctx, "alert routing", func() error { r.HandleAlert(ctx, p); return nil }) // never the pod
		}()
	})
}
