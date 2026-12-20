// Package passhash hashes passwords with argon2id in PHC string form. It is standalone: pkg/ never imports internal/.
package passhash

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Params is sized on worker1-raspi: ~70 ms; re-measure before changing.
var Params = struct {
	Memory  uint32
	Time    uint32
	Threads uint8
}{Memory: 64 * 1024, Time: 2, Threads: 2}

const (
	saltLen = 16
	keyLen  = 32
)

var b64 = base64.RawStdEncoding

// Hash returns `$argon2id$v=19$m=…,t=…,p=…$salt$key`.
func Hash(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, Params.Time, Params.Memory, Params.Threads, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, Params.Memory, Params.Time, Params.Threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// Verify checks password against encoded using the parameters stored in it, in constant time.
// A malformed encoded string is an error, never a match.
func Verify(password, encoded string) (bool, error) {
	p := strings.Split(encoded, "$")
	if len(p) != 6 || p[0] != "" || p[1] != "argon2id" {
		return false, errors.New("passhash: not an argon2id PHC string")
	}
	var ver int
	var m, t uint32
	var th uint8
	if _, err := fmt.Sscanf(p[2], "v=%d", &ver); err != nil || ver != argon2.Version {
		return false, errors.New("passhash: unsupported version")
	}
	if _, err := fmt.Sscanf(p[3], "m=%d,t=%d,p=%d", &m, &t, &th); err != nil || m == 0 || t == 0 || th == 0 {
		return false, errors.New("passhash: bad parameters")
	}
	salt, err := b64.DecodeString(p[4])
	if err != nil || len(salt) == 0 {
		return false, errors.New("passhash: bad salt")
	}
	want, err := b64.DecodeString(p[5])
	if err != nil || len(want) == 0 {
		return false, errors.New("passhash: bad key")
	}
	got := argon2.IDKey([]byte(password), salt, t, m, th, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}
