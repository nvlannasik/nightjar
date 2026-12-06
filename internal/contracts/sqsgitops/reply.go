package sqsgitops

import "github.com/nvlannasik/nightjar/pkg/response"

// Commit is one history entry; Author is a login or name, never an email.
type Commit struct {
	SHA     string   `json:"sha"`
	At      string   `json:"at"`
	Author  string   `json:"author"`
	Message string   `json:"message"`
	URL     string   `json:"url"`
	Paths   []string `json:"paths"`
}

// File is a file a HelmRelease lives in; Role is overlay or base.
type File struct {
	Path string `json:"path"`
	Role string `json:"role"`
}

// GitKey is where one value sits in Git.
type GitKey struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Key      string `json:"key"`
	GitValue string `json:"gitValue"`
	Drift    bool   `json:"drift"`
}

// Keys holds the locatable values of a release.
type Keys struct {
	Image    *GitKey `json:"image,omitempty"`
	Replicas *GitKey `json:"replicas,omitempty"`
}

// Release is one locate answer. Initialise Files and Notes: a nil slice encodes as null.
type Release struct {
	Name      string   `json:"name"`
	Namespace string   `json:"namespace"`
	Files     []File   `json:"files"`
	Keys      Keys     `json:"keys"`
	Notes     []string `json:"notes"`
}

// Drift: the repo declares the key but the cluster runs something else.
type Drift struct {
	Path         string `json:"path"`
	ValuesKey    string `json:"valuesKey"`
	GitValue     string `json:"gitValue"`
	ClusterValue string `json:"clusterValue"`
}

// Payload is the business result. OK=false carries Reason (and maybe Drift); OK=true carries
// the fields of its Op. Field order is the union of every variant's TypeScript order. Commits
// is a pointer to a slice so an empty history still encodes as `[]`.
type Payload struct {
	OK        bool      `json:"ok"`
	Op        string    `json:"op,omitempty"`
	DryRun    *bool     `json:"dryRun,omitempty"`
	Path      string    `json:"path,omitempty"`
	ValuesKey string    `json:"valuesKey,omitempty"`
	Before    string    `json:"before,omitempty"`
	After     string    `json:"after,omitempty"`
	Paths     []string  `json:"paths,omitempty"`
	Diff      string    `json:"diff,omitempty"`
	PRURL     string    `json:"prUrl,omitempty"`
	Commits   *[]Commit `json:"commits,omitempty"`
	Revision  string    `json:"revision,omitempty"`
	Releases  []Release `json:"releases,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Drift     *Drift    `json:"drift,omitempty"`
}

// Reply is one message on the shared response queue, routed by RequestID.
type Reply struct {
	RequestID string   `json:"requestId"`
	Response  *Payload `json:"response,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// Encode is the one way to serialise a reply: response.Marshal keeps <, > and & verbatim, as
// JSON.stringify does (encoding/json would escape them).
func (r Reply) Encode() ([]byte, error) { return response.Marshal(r) }
