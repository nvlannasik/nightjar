package k8s

import (
	"math"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// ManagedBy is who put an object in the cluster, as the object itself records it. flux and helm
// mean something DECLARES it (deleting it through the API is undone by the next reconcile, and it
// is evidence an "unused" finding is wrong); none means the object exists only in etcd, which is
// the dangerous case, not the safe one: it does not mean nothing uses it, only that nothing
// declares it.
type ManagedBy string

// The three provenances.
const (
	ManagedFlux ManagedBy = "flux"
	ManagedHelm ManagedBy = "helm"
	ManagedNone ManagedBy = "none"
)

const (
	fluxLabel      = "kustomize.toolkit.fluxcd.io/name" // set by the Kustomization controller on everything it applies
	helmAnnotation = "meta.helm.sh/release-name"        // written by Helm on every object in a release
)

// Provenance is ProvenanceOf's answer.
type Provenance struct {
	ManagedBy ManagedBy
	CreatedAt string // RFC 3339 with milliseconds; "" when the object has no timestamp
}

// ProvenanceOf is provenanceOf. Flux first: a Flux-managed HelmRelease produces objects carrying
// both markers, and the actionable answer there is the Kustomization's repo path.
func ProvenanceOf(labels, annotations map[string]string, created time.Time) Provenance {
	p := Provenance{ManagedBy: ManagedNone}
	switch {
	case labels[fluxLabel] != "":
		p.ManagedBy = ManagedFlux
	case annotations[helmAnnotation] != "":
		p.ManagedBy = ManagedHelm
	}
	if !created.IsZero() {
		p.CreatedAt = mcpserver.ISOFromMillis(float64(created.UnixMilli()))
	}
	return p
}

// AgeInDays is whole days since createdAt, false when there is no timestamp to measure from.
func AgeInDays(createdAt string, nowMs int64) (int, bool) {
	if createdAt == "" {
		return 0, false
	}
	t := mcpserver.ParseJSDate(createdAt)
	if math.IsNaN(t) {
		return 0, false
	}
	return int(math.Floor((float64(nowMs) - t) / 86_400_000)), true // Math.floor: a timestamp in the future is -1 day, not 0
}
