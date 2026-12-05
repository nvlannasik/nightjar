package sqsllm_test

import (
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/internal/goldentest"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
)

func TestGoldenRoundTrip(t *testing.T) {
	goldentest.Run(t, map[string]func() any{
		"request":  func() any { return &sqsllm.Request{} },
		"response": func() any { return &sqsllm.Response{} },
	})
}
