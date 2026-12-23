package app

import (
	"context"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

// The API is built before the conversation store may be; a read made later finds the store the agent has by then.
func TestConvSourceLooksTheStoreUpWhenAsked(t *testing.T) {
	ctx := context.Background()
	a := &Agent{}
	c := convSource{a}
	if _, err := c.List(ctx, 10); err == nil {
		t.Fatal("no store yet is an error, not an empty list")
	}
	if _, err := c.Inspect(ctx, "1.1"); err == nil {
		t.Fatal("inspect with no store")
	}
	a.mem = memory.New(nil)
	if err := a.mem.Append(ctx, "1.1", llm.Message{Role: "user", Content: llm.Content{Text: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if l, err := c.List(ctx, 10); err != nil || len(l) != 1 || !c.InProcess() {
		t.Errorf("%v %v", l, err)
	}
	if m, err := c.Inspect(ctx, "1.1"); err != nil || m == nil {
		t.Errorf("%v %v", m, err)
	}
}
