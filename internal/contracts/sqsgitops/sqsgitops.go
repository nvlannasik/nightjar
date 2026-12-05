// Package sqsgitops is the GitOps PR-flow SQS contract (devops-ai-agent-worker/src/gitops/
// message.ts). One request type carries every op; which fields are set depends on Op.
package sqsgitops

// Ops of a Request.
const (
	OpDryRun   = "dry_run"
	OpOpenPR   = "open_pr"
	OpHistory  = "history"
	OpRevertPR = "revert_pr"
	OpLocate   = "locate"
)

// HelmRef names a HelmRelease.
type HelmRef struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// Change is one field edit; From and To are a string or a number.
type Change struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

// Check is one of the agent's pre-merge reads; Status is ok, warn, info or unknown.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Incident is the context of a PR; every field is optional (an older agent sends none).
type Incident struct {
	Summary   string  `json:"summary,omitempty"`
	ThreadURL string  `json:"threadUrl,omitempty"`
	Checks    []Check `json:"checks,omitempty"`
}

// Current is what runs now; Replicas is a pointer because 0 is a real count.
type Current struct {
	Image    string `json:"image,omitempty"`
	Replicas *int   `json:"replicas,omitempty"`
}

// Target is one HelmRelease a locate request asks about.
type Target struct {
	Name      string  `json:"name"`
	Namespace string  `json:"namespace"`
	Current   Current `json:"current"`
	Component string  `json:"component,omitempty"`
}

// Request is one message on the gitops request queue. Field order is the union of every op's
// TypeScript declaration order, so each op's golden keeps its keys in sequence.
type Request struct {
	RequestID   string    `json:"requestId"`
	Op          string    `json:"op"`
	HelmRelease *HelmRef  `json:"helmRelease,omitempty"`
	Action      string    `json:"action,omitempty"` // set_image | scale | set_resources
	Container   string    `json:"container,omitempty"`
	Component   string    `json:"component,omitempty"`
	Changes     []Change  `json:"changes,omitempty"`
	SHA         string    `json:"sha,omitempty"`
	PathPrefix  string    `json:"pathPrefix,omitempty"`
	Targets     []Target  `json:"targets,omitempty"`
	Since       string    `json:"since,omitempty"` // ISO time, history only
	DryRun      *bool     `json:"dryRun,omitempty"`
	Incident    *Incident `json:"incident,omitempty"`
}
