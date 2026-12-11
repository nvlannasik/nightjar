// Package safe runs work that must not take the process down with it. In Go a panic in any goroutine
// kills the pod (recover reaches only its own goroutine), where TS's try/catch and Promise.race turned a
// throw into a rejected promise. Every goroutine a turn spawns runs its work through Call or Within.
package safe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"
)

// ErrTimeout is what Within returns when its deadline passed first.
var ErrTimeout = errors.New("timeout")

// Call runs fn and turns a panic into an error ("<what> panicked: <value>"), logged with its stack.
func Call(ctx context.Context, what string, fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, what+" panicked", "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			err = fmt.Errorf("%s panicked: %v", what, r)
		}
	}()
	return fn()
}

// Within runs fn under its own deadline d and gives up there, or when ctx ends, even if fn ignores its
// ctx (TS Promise.race): the abandoned fn is never waited for. It returns ErrTimeout when d passed
// first, ctx's error when ctx ended first, and a panic in fn as fn's error (Call).
func Within[T any](ctx context.Context, d time.Duration, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		var v T
		err := Call(ctx, "read", func() (err error) { v, err = fn(ctx); return err })
		ch <- res{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		var zero T
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return zero, ErrTimeout
		}
		return zero, ctx.Err()
	}
}
