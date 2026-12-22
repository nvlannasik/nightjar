// Package passhash hashes passwords with argon2id in PHC string form. It is standalone: pkg/ never imports internal/.
package passhash

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// Params is the cost of new hashes: 19 MiB, the OWASP minimum for argon2id t=2 p=1. Measured on a Pi:
// ~177 ms per hash unthrottled; under the pod's 500m CPU limit one hash took ~460 ms and two in parallel
// ~950 ms. Re-measure under the limit before changing.
var Params = struct {
	Memory  uint32
	Time    uint32
	Threads uint8
}{Memory: 19456, Time: 2, Threads: 1}

const (
	saltLen = 16
	keyLen  = 32
	// Verify refuses stored parameters above these: a hostile or corrupt row must not allocate gigabytes.
	maxMemory  = 262144 // KiB
	maxTime    = 10
	maxThreads = 8
)

// ErrBusy means both hashing slots stayed taken for busyWait: the caller should answer 503, not queue.
var ErrBusy = errors.New("passhash: too many concurrent hashes")

// sem caps concurrent hashing at 2, so an unauthenticated flood holds at most 2 x 19 MiB.
var (
	sem      = make(chan struct{}, 2)
	busyWait = time.Second
)

func acquire() error {
	select {
	case sem <- struct{}{}:
		return nil
	default:
	}
	t := time.NewTimer(busyWait)
	defer t.Stop()
	select {
	case sem <- struct{}{}:
		return nil
	case <-t.C:
		return ErrBusy
	}
}

var b64 = base64.RawStdEncoding

// Hash returns `$argon2id$v=19$m=…,t=…,p=…$salt$key`, or ErrBusy.
func Hash(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	if err := acquire(); err != nil {
		return "", err
	}
	defer func() { <-sem }()
	key := argon2.IDKey([]byte(password), salt, Params.Time, Params.Memory, Params.Threads, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, Params.Memory, Params.Time, Params.Threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

type parsed struct {
	m, t      uint32
	p         uint8
	salt, key []byte
}

func parse(encoded string) (parsed, error) {
	var r parsed
	p := strings.Split(encoded, "$")
	if len(p) != 6 || p[0] != "" || p[1] != "argon2id" {
		return r, errors.New("passhash: not an argon2id PHC string")
	}
	var ver int
	if _, err := fmt.Sscanf(p[2], "v=%d", &ver); err != nil || ver != argon2.Version {
		return r, errors.New("passhash: unsupported version")
	}
	if _, err := fmt.Sscanf(p[3], "m=%d,t=%d,p=%d", &r.m, &r.t, &r.p); err != nil || r.m == 0 || r.t == 0 || r.p == 0 {
		return r, errors.New("passhash: bad parameters")
	}
	if r.m > maxMemory || r.t > maxTime || r.p > maxThreads {
		return r, errors.New("passhash: parameters above the accepted maximum")
	}
	var err error
	if r.salt, err = b64.DecodeString(p[4]); err != nil || len(r.salt) == 0 {
		return r, errors.New("passhash: bad salt")
	}
	if r.key, err = b64.DecodeString(p[5]); err != nil || len(r.key) == 0 {
		return r, errors.New("passhash: bad key")
	}
	return r, nil
}

// NeedsRehash is true when encoded was made with other parameters than Params (or is unreadable).
func NeedsRehash(encoded string) bool {
	r, err := parse(encoded)
	return err != nil || r.m != Params.Memory || r.t != Params.Time || r.p != Params.Threads
}

// Verify checks password against encoded using the parameters stored in it, in constant time.
// A malformed or oversized encoded string is an error, never a match; ErrBusy when the slots are full.
func Verify(password, encoded string) (bool, error) {
	r, err := parse(encoded)
	if err != nil {
		return false, err
	}
	if err := acquire(); err != nil {
		return false, err
	}
	defer func() { <-sem }()
	got := argon2.IDKey([]byte(password), r.salt, r.t, r.m, r.p, uint32(len(r.key)))
	return subtle.ConstantTimeCompare(got, r.key) == 1, nil
}
