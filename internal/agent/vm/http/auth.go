// Package vmhttp serves the VM agent's three pull routes (TS app/vm-routes.ts). They are public
// behind Cloudflare, so the caller is only ever the VM whose token was presented.
package vmhttp

import (
	"crypto/sha256"
	"crypto/subtle"
	"strings"
)

// vmOf is the name whose token this Authorization header carries, or "" and false. The compare is
// constant time over sha256 digests (no length leak) and runs against every token, so the time
// does not say which one matched. TS accepts exactly `Bearer <token>`: no other case, no trimming.
func vmOf(tokens map[string]string, header string) (string, bool) {
	given, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || given == "" {
		return "", false
	}
	d := sha256.Sum256([]byte(given))
	name, found := "", false
	for n, t := range tokens {
		td := sha256.Sum256([]byte(t))
		if subtle.ConstantTimeCompare(d[:], td[:]) == 1 && !found {
			name, found = n, true
		}
	}
	return name, found
}
