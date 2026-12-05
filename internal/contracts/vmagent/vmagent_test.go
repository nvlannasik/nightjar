package vmagent_test

import (
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/internal/goldentest"
	"github.com/nvlannasik/nightjar/internal/contracts/vmagent"
)

func TestGoldenRoundTrip(t *testing.T) {
	goldentest.Run(t, map[string]func() any{
		"heartbeat": func() any { return &vmagent.Heartbeat{} },
		"claim_":    func() any { return &vmagent.ClaimedAction{} },
		"result_":   func() any { return &vmagent.ActionResult{} },
	})
}
