package safe

import (
	"context"
	"errors"
	"testing"
	"time"
)

var ctx = context.Background()

func TestCallTurnsAPanicIntoAnError(t *testing.T) {
	if err := Call(ctx, "x", func() error { panic("boom") }); err == nil || err.Error() != "x panicked: boom" {
		t.Fatalf("err = %v", err)
	}
	want := errors.New("plain")
	if err := Call(ctx, "x", func() error { return want }); err != want {
		t.Fatalf("err = %v", err)
	}
}

func TestWithin(t *testing.T) {
	v, err := Within(ctx, time.Second, func(context.Context) (int, error) { return 7, nil })
	if v != 7 || err != nil {
		t.Fatal(v, err)
	}
	if _, err := Within(ctx, time.Second, func(context.Context) (int, error) { panic("boom") }); err == nil || err.Error() != "read panicked: boom" {
		t.Fatalf("a panicking source: %v", err)
	}
	block := make(chan struct{})
	defer close(block)
	if _, err := Within(ctx, time.Millisecond, func(context.Context) (int, error) { <-block; return 1, nil }); err != ErrTimeout {
		t.Fatalf("a source that ignores its ctx is abandoned at the deadline: %v", err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Within(gone, time.Hour, func(context.Context) (int, error) { <-block; return 1, nil }); err != context.Canceled {
		t.Fatalf("the caller's own end: %v", err)
	}
}
