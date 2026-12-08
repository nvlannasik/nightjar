package gitops

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// jwtLifetime is under GitHub's 10 min ceiling (the TS used 9: iat is backdated 60 s, and a
// clock a little ahead of GitHub's would otherwise see exp past the ceiling and be refused).
const jwtLifetime = 9 * time.Minute

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// parseKey reads an RSA private key in PKCS#1 or PKCS#8 PEM. Errors never carry the key.
func parseKey(pemStr string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("GitHub App private key is not valid PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("GitHub App private key is neither PKCS#1 nor PKCS#8")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("GitHub App private key is not an RSA key")
	}
	return rk, nil
}

func signJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{"iat": now.Unix() - 60, "exp": now.Add(jwtLifetime).Unix(), "iss": appID})
	input := b64url(header) + "." + b64url(claims)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", errors.New("signing the GitHub App JWT failed")
	}
	return input + "." + b64url(sig), nil
}

// buildAppJWT builds the App's RS256 JWT (iss = app id, iat -60 s, exp +9 min).
func buildAppJWT(appID, privateKeyPEM string, now time.Time) (string, error) {
	key, err := parseKey(privateKeyPEM)
	if err != nil {
		return "", err
	}
	return signJWT(appID, key, now)
}

// appAuth exchanges the App JWT for an installation token and caches it until 1 min before expiry.
type appAuth struct {
	appID, installationID string
	key                   *rsa.PrivateKey
	baseURL               string // API base without a trailing slash
	hc                    *http.Client

	mu    sync.Mutex
	token string
	exp   time.Time
}

func (a *appAuth) setExpiry(t time.Time) { a.mu.Lock(); a.exp = t; a.mu.Unlock() }

func (a *appAuth) bearer(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && time.Until(a.exp) > time.Minute {
		return a.token, nil
	}
	tok, exp, err := a.exchange(ctx)
	if err != nil {
		return "", tokenError(err.Error())
	}
	a.token, a.exp = tok, exp
	return tok, nil
}

func (a *appAuth) exchange(ctx context.Context) (string, time.Time, error) {
	jwt, err := signJWT(a.appID, a.key, time.Now())
	if err != nil {
		return "", time.Time{}, err
	}
	url := fmt.Sprintf("%s/app/installations/%s/access_tokens", a.baseURL, a.installationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return "", time.Time{}, errors.New("GitHub App token exchange: bad URL")
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	res, err := a.hc.Do(req)
	if err != nil {
		slog.Debug("github app token exchange transport error", "error", err.Error())
		return "", time.Time{}, errors.New("GitHub App token exchange: connection error")
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode >= 300 {
		return "", time.Time{}, fmt.Errorf("GitHub App token exchange failed: %d %s", res.StatusCode, ghMessage(body))
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if json.Unmarshal(body, &out) != nil || out.Token == "" {
		return "", time.Time{}, errors.New("GitHub App token exchange: unreadable response")
	}
	return out.Token, out.ExpiresAt, nil
}

// ghMessage is GitHub's own error message, never the raw body (it is bounded and a body could echo anything).
func ghMessage(body []byte) string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &m) == nil && m.Message != "" {
		return strings.TrimSpace(m.Message)
	}
	return ""
}
