package list

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// lastApplied is masked because `kubectl apply` keeps the whole Secret, values included, in it.
const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

const secretNote = "Secret values are never returned: metadata, type and key names only."

// secretView is what k8s_get_resource shows for one core Secret: never a value. A deliberate
// difference from the TypeScript server, which returned the whole object (owner, 2026-12-06).
type secretView struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   json.RawMessage   `json:"metadata"`
	Type       corev1.SecretType `json:"type,omitempty"`
	Immutable  *bool             `json:"immutable,omitempty"`
	Keys       []string          `json:"keys"`
	Note       string            `json:"note"`
}

func isCoreSecret(apiVersion, kind string) bool { return apiVersion == "v1" && kind == "Secret" }

func readSecret(raw []byte) (any, error) {
	var s corev1.Secret
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	if _, ok := s.Annotations[lastApplied]; ok {
		s.Annotations[lastApplied] = "[REDACTED]"
	}
	var wire struct {
		Metadata json.RawMessage `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, err
	}
	meta, err := k8s.ModelJSON(&s.ObjectMeta, wire.Metadata)
	if err != nil {
		return nil, err
	}
	return secretView{"v1", "Secret", meta, s.Type, s.Immutable, sortedKeys(s.Data), secretNote}, nil
}
