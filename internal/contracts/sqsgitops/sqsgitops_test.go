package sqsgitops_test

import (
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/internal/goldentest"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

func TestGoldenRoundTrip(t *testing.T) {
	goldentest.Run(t, map[string]func() any{
		"request_": func() any { return &sqsgitops.Request{} },
		"reply_":   func() any { return &sqsgitops.Reply{} },
	})
}
