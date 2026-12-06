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

func TestReplyEncodeKeepsHTMLVerbatim(t *testing.T) {
	b, err := (sqsgitops.Reply{RequestID: "r", Response: &sqsgitops.Payload{Reason: "a <b> & c"}}).Encode()
	if err != nil || string(b) != `{"requestId":"r","response":{"ok":false,"reason":"a <b> & c"}}` {
		t.Fatalf("%s %v", b, err)
	}
}
