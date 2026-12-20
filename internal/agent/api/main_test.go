package api

import (
	"os"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/passhash"
)

func TestMain(m *testing.M) {
	passhash.Params.Memory = 1024 // cheap hashes; the tests do not measure cost
	os.Exit(m.Run())
}
