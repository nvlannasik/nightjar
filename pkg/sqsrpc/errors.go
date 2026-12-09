package sqsrpc

import (
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Kinds a caller matches with errors.Is; the *Error behind them carries what it needs to word its own text.
var (
	ErrTimeout       = errors.New("timeout")
	ErrRemote        = errors.New("remote error")
	ErrEmptyEnvelope = errors.New("empty envelope")
	ErrShutdown      = errors.New("dispatcher shutting down")
	ErrSend          = errors.New("send failed")
)

// Error is one failed Request. Error() reads as the MCP bridge's texts (the default caller).
type Error struct {
	Kind      error
	Label     string
	RequestID string
	Timeout   time.Duration // ErrTimeout
	Msg       string        // ErrRemote: the peer's text; ErrShutdown: the whole text
	Cause     error         // ErrSend
}

func (e *Error) Is(target error) bool { return target == e.Kind }
func (e *Error) Unwrap() error        { return e.Cause }

func (e *Error) Error() string {
	switch e.Kind {
	case ErrTimeout:
		return fmt.Sprintf("bridge %s did not answer within %ss", e.Label, strconv.FormatFloat(e.Timeout.Seconds(), 'f', -1, 64))
	case ErrRemote:
		return fmt.Sprintf("bridge %s: %s", e.Label, e.Msg)
	case ErrEmptyEnvelope:
		return fmt.Sprintf("bridge %s returned an empty envelope", e.Label)
	case ErrSend:
		return fmt.Sprintf("bridge %s: send: %v", e.Label, e.Cause)
	}
	return e.Msg
}
