package gitops

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"
	"time"
)

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	return k, string(pemBytes)
}

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAppJWTClaims(t *testing.T) {
	key, pemStr := testKey(t)
	now := time.Unix(1_700_000_000, 0)
	jwt, err := buildAppJWT("123456", pemStr, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("want 3 parts, got %d", len(parts))
	}
	var header map[string]string
	_ = json.Unmarshal(b64(t, parts[0]), &header)
	if header["alg"] != "RS256" || header["typ"] != "JWT" {
		t.Fatalf("header %v", header)
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	_ = json.Unmarshal(b64(t, parts[1]), &claims)
	if claims.Iss != "123456" || claims.Iat != now.Unix()-60 {
		t.Fatalf("claims %+v", claims)
	}
	if claims.Exp <= claims.Iat || claims.Exp-claims.Iat > 600+60 || claims.Exp-now.Unix() > 600 {
		t.Fatalf("exp %d outside GitHub's 10 min ceiling", claims.Exp)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], b64(t, parts[2])); err != nil {
		t.Fatalf("signature: %v", err)
	}
	// a tampered payload fails verification
	forged := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"999","iat":1,"exp":600}`))
	sum = sha256.Sum256([]byte(parts[0] + "." + forged))
	if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], b64(t, parts[2])) == nil {
		t.Fatal("forged payload verified")
	}
}

func TestAppJWTBadKeyDoesNotEchoKey(t *testing.T) {
	_, err := buildAppJWT("1", "-----BEGIN RSA PRIVATE KEY-----\nSECRETBYTES\n-----END RSA PRIVATE KEY-----", time.Now())
	if err == nil || bytes.Contains([]byte(err.Error()), []byte("SECRETBYTES")) {
		t.Fatalf("err = %v", err)
	}
}
