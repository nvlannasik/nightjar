package mcpserver

import "bytes"

// anchors are the lowercase literals without which no redaction rule can fire: eyJ (both JWT
// patterns), Bearer, AKIA/ASIA, `://` (URL password), and every secret word the flag, key=value
// and SECRET_NAME key rules end in (password/passwd -> passw, pwd, secret incl. client_secret and
// aws_secret_access_key, token, api/access/private key in the three spellings).
var anchors = [][]byte{
	[]byte("eyj"), []byte("bearer"), []byte("akia"), []byte("asia"), []byte("://"),
	[]byte("passw"), []byte("pwd"), []byte("secret"), []byte("token"),
	[]byte("apikey"), []byte("api_key"), []byte("api-key"),
	[]byte("accesskey"), []byte("access_key"), []byte("access-key"),
	[]byte("privatekey"), []byte("private_key"), []byte("private-key"),
}

// foldsToASCII are the two non-ASCII letters Go's (?i) folds onto ASCII ones (U+212A to k,
// U+017F to s); a result holding either takes the full walk.
var foldsToASCII = [][]byte{[]byte("\u212a"), []byte("\u017f")}

// mayHoldSecret is false only when b cannot contain anything redact would mask, so redactJSON can
// skip its tree walk. Safe only because b comes from response.Marshal (and Normalize, which
// re-encodes any escaped string): letters are never \u-escaped, so the literals appear verbatim.
func mayHoldSecret(b []byte) bool {
	for _, f := range foldsToASCII {
		if bytes.Contains(b, f) {
			return true
		}
	}
	lower := make([]byte, len(b))
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		lower[i] = c
	}
	for _, a := range anchors {
		if bytes.Contains(lower, a) {
			return true
		}
	}
	return false
}
