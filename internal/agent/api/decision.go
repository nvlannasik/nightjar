package api

import (
	"context"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
)

// DecideRemediation is the dashboard's approve and reject; the contract's first commit answers 503 until it lands.
func (h *handlers) DecideRemediation(context.Context, gen.DecideRemediationRequestObject) (gen.DecideRemediationResponseObject, error) {
	return nil, errUnavailable
}
