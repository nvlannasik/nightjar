package gitops

import (
	"encoding/json"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// Preview is the PR preview the MCP GitOps guard returns on a Flux HelmRelease dry-run
// (preview.ts GitOpsPreview); its presence routes the proposal to the PR flow.
type Preview struct {
	GitOpsPrEligible bool               `json:"gitOpsPrEligible"`
	Source           string             `json:"source"`
	HelmRelease      sqsgitops.HelmRef  `json:"helmRelease"`
	Workload         string             `json:"workload"`
	Action           string             `json:"action"`
	Container        string             `json:"container,omitempty"`
	Component        string             `json:"component,omitempty"`
	Changes          []sqsgitops.Change `json:"changes"`
	Message          string             `json:"message"`
	// ToRevision and FromRevision are set on a rollback preview (the revert branch reads them).
	ToRevision   *float64 `json:"toRevision,omitempty"`
	FromRevision *float64 `json:"fromRevision,omitempty"`
}

// ParsePreview returns the preview only for a well-formed gitOpsPrEligible object, else nil (a
// normal dry-run validation, or anything unexpected).
func ParsePreview(dryRunResult string) *Preview {
	var p struct {
		Eligible    *bool `json:"gitOpsPrEligible"`
		HelmRelease *struct {
			Name      any `json:"name"`
			Namespace any `json:"namespace"`
		} `json:"helmRelease"`
		Action  any               `json:"action"`
		Changes []json.RawMessage `json:"changes"`
	}
	if json.Unmarshal([]byte(dryRunResult), &p) != nil || p.Eligible == nil || !*p.Eligible || p.HelmRelease == nil || p.Changes == nil {
		return nil
	}
	_, nameOK := p.HelmRelease.Name.(string)
	_, nsOK := p.HelmRelease.Namespace.(string)
	if _, actOK := p.Action.(string); !nameOK || !nsOK || !actOK {
		return nil
	}
	var out Preview
	if json.Unmarshal([]byte(dryRunResult), &out) != nil {
		return nil
	}
	return &out
}
