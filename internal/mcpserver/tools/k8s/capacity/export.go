package capacity

import (
	"context"

	"k8s.io/client-go/kubernetes"
)

// What the write tools (k8s_drain) share with the scans: the same quantity parsing and the same
// bounded list, so a drain's capacity check reads sizes exactly as k8s_recommend_resources does.

// ParseCPU is parseCPU (cores; nil when absent or unparseable).
func ParseCPU(q string) *float64 { return parseCPU(q) }

// ParseMem is parseMem (bytes; nil when absent or unparseable).
func ParseMem(q string) *float64 { return parseMem(q) }

// ListAll is listAll of a cluster-scoped or all-namespaces path: every page up to the scan
// bound, and false when it stopped short of the end.
func ListAll[T any](ctx context.Context, kc kubernetes.Interface, path string) ([]T, bool, error) {
	l, err := listAll[T](ctx, kc, path, nil)
	return l.items, l.complete, err
}
