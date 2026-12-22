package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/users"
)

const (
	cookieName = "__Host-nj_session"
	apiPrefix  = "/api/v1"

	// Internet traffic must not starve the agent that shares this process (R21).
	maxInFlight = 16
	maxBody     = 16 << 10
)

var requestBudget = 10 * time.Second // a var so a test can shorten it

// reqInfo rides the request context: the handlers need the response writer (Set-Cookie), the request
// (address, user agent) and the session's token, none of which the strict interface passes them.
type reqInfo struct {
	w       http.ResponseWriter
	r       *http.Request
	token   string
	user    users.User
	session users.Session
	signed  bool
}

type infoKey struct{}

func infoFrom(ctx context.Context) *reqInfo {
	i, _ := ctx.Value(infoKey{}).(*reqInfo)
	return i
}

// userFrom is the signed-in user of the request.
func userFrom(ctx context.Context) (users.User, bool) {
	if i := infoFrom(ctx); i != nil && i.signed {
		return i.user, true
	}
	return users.User{}, false
}

var warnNoIP sync.Once

// clientIP is X-Real-IP (nginx sets it from CF-Connecting-IP) when it parses as an address, else "".
func clientIP(r *http.Request) string {
	if a, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
		return a.String()
	}
	warnNoIP.Do(func() { slog.Warn("[api] no X-Real-IP; per-address sign-in limit is off") })
	return ""
}

// gate runs around the whole generated handler: the in-flight and body caps, budget, 404/405 in the Error
// shape, session lookup, 401 for a non-public operation without a user, and CSRF for writes.
func (s *Server) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			writeAPIError(w, r, errBusy)
			return
		}
		if err := readBody(w, r); err != nil {
			writeAPIError(w, r, err)
			return
		}
		ctx := r.Context()
		if r.Method != http.MethodGet { // a write finishes though its client hung up: a wrong password must be counted
			ctx = context.WithoutCancel(ctx)
		}
		ctx, cancel := context.WithTimeout(ctx, requestBudget)
		defer cancel()
		op, allow := resolve(r.Method, strings.TrimPrefix(r.URL.Path, apiPrefix))
		if op == "" {
			writeNoRoute(w, allow)
			return
		}
		info := &reqInfo{w: w, r: r}
		ctx = context.WithValue(ctx, infoKey{}, info)
		if err := s.authorize(ctx, info, op); err != nil {
			writeAPIError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// readBody reads the whole body before anything else runs, so an oversized one touches no store and a
// stalled one gives its slot back when the read deadline passes.
func readBody(w http.ResponseWriter, r *http.Request) error {
	if r.ContentLength == 0 {
		return nil
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(requestBudget)) // unsupported only by test recorders
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return errTooLarge
	}
	if err != nil {
		return errUnreadBody
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return nil
}

func writeNoRoute(w http.ResponseWriter, allow []string) {
	if len(allow) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		return
	}
	w.Header().Set("Allow", strings.Join(allow, ", "))
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

// authorize fills info from the session cookie, then refuses what the operation does not allow yet.
func (s *Server) authorize(ctx context.Context, info *reqInfo, op string) error {
	if c, err := info.r.Cookie(cookieName); err == nil && c.Value != "" && len(c.Value) <= 256 {
		info.token = c.Value
		if err := s.lookup(ctx, info); err != nil {
			return errUnavailable
		}
	}
	write := info.r.Method != http.MethodGet
	if minRole[op] == public { // login: no token, but a foreign Origin must not set a session cookie
		if write && !originOK(info.r) {
			return errCSRF
		}
		return nil
	}
	if !info.signed {
		return errUnauthenticated
	}
	if write && !(originOK(info.r) && tokenOK(info.r, info.session.CSRF)) {
		return errCSRF
	}
	return nil
}

func (s *Server) lookup(ctx context.Context, info *reqInfo) error {
	se, u, ok, err := s.d.Sessions.Lookup(ctx, info.token, s.d.Now())
	if err != nil {
		s.d.Log.ErrorContext(ctx, "api: session lookup failed", "err", err)
		return err
	}
	info.session, info.user, info.signed = se, u, ok
	return nil
}

// originOK: an Origin header, when sent, must name this host. Only the host is compared, never the scheme:
// TLS ends at Cloudflare, so nginx sees http for every request. A missing Origin is allowed.
func originOK(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// tokenOK wants X-CSRF-Token equal to the session's token.
func tokenOK(r *http.Request, want string) bool {
	got := r.Header.Get("X-CSRF-Token")
	return got != "" && want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
