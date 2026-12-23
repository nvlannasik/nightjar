package api

import (
	"context"
	"net/http"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
)

// The contract lists every page of phase 4d; these are the operations whose handlers have not landed yet.
var errNotImplemented = &apiError{http.StatusNotImplemented, "not_implemented", "this operation is not built yet", 0}

func (h *handlers) GetAgentContext(context.Context, gen.GetAgentContextRequestObject) (gen.GetAgentContextResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetAgentPrompt(context.Context, gen.GetAgentPromptRequestObject) (gen.GetAgentPromptResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetAgentSkill(context.Context, gen.GetAgentSkillRequestObject) (gen.GetAgentSkillResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetHarness(context.Context, gen.GetHarnessRequestObject) (gen.GetHarnessResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetHarnessGate(context.Context, gen.GetHarnessGateRequestObject) (gen.GetHarnessGateResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetTrace(context.Context, gen.GetTraceRequestObject) (gen.GetTraceResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListReplayCandidates(context.Context, gen.ListReplayCandidatesRequestObject) (gen.ListReplayCandidatesResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetBenchHistory(context.Context, gen.GetBenchHistoryRequestObject) (gen.GetBenchHistoryResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetPeople(context.Context, gen.GetPeopleRequestObject) (gen.GetPeopleResponseObject, error) {
	return nil, errNotImplemented
}
