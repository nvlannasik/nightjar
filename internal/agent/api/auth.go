package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/users"
	"github.com/nvlannasik/nightjar/pkg/passhash"
)

const (
	maxUsername   = 128
	maxPasswordIn = 1024 // bytes hashed per attempt
	sessionMaxAge = 7 * 24 * time.Hour
)

func cleanText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

func validUsername(s string) bool { return cleanText(s) && len(s) >= 1 && len(s) <= maxUsername }

func validPassword(s string) bool { return cleanText(s) && len(s) >= 1 && len(s) <= maxPasswordIn }

// bound cuts s to at most n bytes on a rune boundary, dropping invalid UTF-8 first (Postgres rejects it).
func bound(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func toUser(u users.User) gen.User {
	g := gen.User{Id: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: gen.Role(u.Role),
		Disabled: u.Disabled, CreatedAt: u.CreatedAt, LastLoginAt: u.LastLoginAt}
	if u.Email != "" {
		g.Email = &u.Email
	}
	return g
}

func setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

// hashErr maps a hashing failure: busy is 503 busy (never a sign-in failure), anything else 500.
func (s *Server) hashErr(ctx context.Context, err error) error {
	if errors.Is(err, passhash.ErrBusy) {
		return errBusy
	}
	s.d.Log.ErrorContext(ctx, "api: password hashing failed", "err", err)
	return errInternal
}

func (s *Server) unavailable(ctx context.Context, what string, err error) error {
	s.d.Log.ErrorContext(ctx, "api: "+what, "err", err)
	return errUnavailable
}

var errThrottledBriefly = &apiError{http.StatusTooManyRequests, "throttled", "another attempt for this user is running", 1}

// enter starts a password attempt for name from ip: one at a time per address and username (the backoff's
// own key), then the throttle's Wait. The returned release must run on every exit path. A refused attempt
// (error) holds nothing and must never Fail.
func (s *Server) enter(ctx context.Context, name, ip string) (release func(), err error) {
	key := users.BackoffKey(name, ip)
	if _, busy := s.inflight.LoadOrStore(key, struct{}{}); busy {
		return nil, errThrottledBriefly
	}
	// Any exit that returns no release (an error, or a panic in Wait) frees the slot.
	defer func() {
		if release == nil {
			s.inflight.Delete(key)
		}
	}()
	wait, err := s.d.Throttle.Wait(ctx, name, ip, s.d.Now())
	if err != nil {
		return nil, s.unavailable(ctx, "throttle wait", err)
	}
	if wait > 0 {
		return nil, &apiError{http.StatusTooManyRequests, "throttled", "too many attempts; wait and try again", max(1, int((wait+time.Second-1)/time.Second))}
	}
	return func() { s.inflight.Delete(key) }, nil
}

func (s *Server) fail(ctx context.Context, name, ip string) error {
	if err := s.d.Throttle.Fail(ctx, name, ip, s.d.Now()); err != nil {
		return s.unavailable(ctx, "throttle fail", err)
	}
	return errInvalidCreds
}

// audit logs one account event: who acted (0: nobody was signed in), on whom (0: no account matched), and
// from where. Ids only: a username that matched nothing may be a password typed into the wrong box.
func (s *Server) audit(ctx context.Context, event string, actor, target int64, more ...any) {
	s.d.Log.InfoContext(ctx, "[audit] "+event,
		append([]any{"actor_id", actor, "target_id", target, "address", clientIP(infoFrom(ctx).r)}, more...)...)
}

// Login signs a user in. Every failure that depends on the username or password answers the same 401.
func (s *Server) Login(ctx context.Context, req gen.LoginRequestObject) (gen.LoginResponseObject, error) {
	if req.Body == nil || !validUsername(req.Body.Username) || !validPassword(req.Body.Password) {
		return nil, errInvalidCreds
	}
	name, pw, info := req.Body.Username, req.Body.Password, infoFrom(ctx)
	ip := users.AddressKey(clientIP(info.r))
	release, err := s.enter(ctx, name, ip)
	if err != nil {
		return nil, err
	}
	defer release()
	u, found, err := s.d.Users.ByUsername(ctx, name)
	if err != nil {
		return nil, s.unavailable(ctx, "user lookup", err)
	}
	hash := s.dummy
	if found && !u.Disabled {
		hash = u.PasswordHash
	}
	ok, err := s.d.Verify(pw, hash)
	if err != nil {
		return nil, s.hashErr(ctx, err)
	}
	if !ok || !found || u.Disabled {
		s.audit(ctx, "sign-in failed", 0, u.ID)
		return nil, s.fail(ctx, name, ip)
	}
	if err := s.d.Throttle.Succeed(ctx, name, ip); err != nil {
		return nil, s.unavailable(ctx, "throttle succeed", err)
	}
	s.afterSignIn(ctx, u, pw)
	token, csrf, err := s.d.Sessions.Create(ctx, u.ID, bound(info.r.UserAgent(), 256), bound(ip, 64), s.d.Now())
	if err != nil {
		return nil, s.unavailable(ctx, "session create", err)
	}
	s.audit(ctx, "sign-in succeeded", u.ID, u.ID)
	setCookie(info.w, token, int(sessionMaxAge/time.Second))
	return gen.Login200JSONResponse{User: toUser(u), CsrfToken: csrf}, nil
}

// afterSignIn stamps the login and upgrades an old hash; neither failure stops the sign-in.
func (s *Server) afterSignIn(ctx context.Context, u users.User, pw string) {
	if err := s.d.Users.TouchLogin(ctx, u.ID); err != nil {
		s.d.Log.WarnContext(ctx, "api: touch login failed", "err", err)
	}
	if !passhash.NeedsRehash(u.PasswordHash) {
		return
	}
	h, err := s.d.Hash(pw)
	if err == nil {
		err = s.d.Users.SetPassword(ctx, u.ID, h)
	}
	if err != nil {
		s.d.Log.WarnContext(ctx, "api: rehash failed", "err", err)
	}
}

// Logout deletes the session and clears the cookie.
func (s *Server) Logout(ctx context.Context, _ gen.LogoutRequestObject) (gen.LogoutResponseObject, error) {
	info := infoFrom(ctx)
	if err := s.d.Sessions.Delete(ctx, info.token); err != nil {
		return nil, s.unavailable(ctx, "session delete", err)
	}
	s.audit(ctx, "sign-out", info.user.ID, info.user.ID)
	setCookie(info.w, "", -1)
	return gen.Logout204Response{}, nil
}

// Me answers the signed-in user with the session's CSRF token.
func (s *Server) Me(ctx context.Context, _ gen.MeRequestObject) (gen.MeResponseObject, error) {
	info := infoFrom(ctx)
	return gen.Me200JSONResponse{User: toUser(info.user), CsrfToken: info.session.CSRF}, nil
}

// ChangeOwnPassword checks the current password, stores the new hash and ends the user's other sessions.
func (s *Server) ChangeOwnPassword(ctx context.Context, req gen.ChangeOwnPasswordRequestObject) (gen.ChangeOwnPasswordResponseObject, error) {
	info := infoFrom(ctx)
	if req.Body == nil || !validPassword(req.Body.CurrentPassword) {
		return nil, errInvalidCreds
	}
	ip := users.AddressKey(clientIP(info.r))
	release, err := s.enter(ctx, info.user.Username, ip)
	if err != nil {
		return nil, err
	}
	defer release()
	u, found, err := s.d.Users.ByID(ctx, info.user.ID)
	if err != nil {
		return nil, s.unavailable(ctx, "user lookup", err)
	}
	if !found {
		return nil, errUnauthenticated
	}
	ok, err := s.d.Verify(req.Body.CurrentPassword, u.PasswordHash)
	if err != nil {
		return nil, s.hashErr(ctx, err)
	}
	if !ok {
		return nil, s.fail(ctx, u.Username, ip)
	}
	if err := s.d.Throttle.Succeed(ctx, u.Username, ip); err != nil {
		return nil, s.unavailable(ctx, "throttle succeed", err)
	}
	n := req.Body.NewPassword
	if users.ValidPassword(n) != nil {
		return nil, errWeakPassword
	}
	h, err := s.d.Hash(n)
	if err != nil {
		return nil, s.hashErr(ctx, err)
	}
	if err := s.d.Users.SetPasswordAndRevoke(ctx, u.ID, h, info.token); err != nil {
		return nil, s.unavailable(ctx, "set password", err)
	}
	s.audit(ctx, "own password changed", u.ID, u.ID)
	return gen.ChangeOwnPassword204Response{}, nil
}
