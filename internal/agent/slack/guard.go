package slack

import (
	"context"

	"github.com/nvlannasik/nightjar/pkg/safe"
)

// Guard runs fn and turns a panic into an error, logged with its stack (safe.Call). TS's try/catch did
// this for free: a throw in a turn ended in the thread's error line. In Go a panic in a turn goroutine
// kills the pod, and the dead turn's 12 h dedup claim then blocks the re-run. Every turn runner calls
// its work through Guard, so the error line is posted and the process survives.
func Guard(ctx context.Context, what string, fn func() error) error { return safe.Call(ctx, what, fn) }
