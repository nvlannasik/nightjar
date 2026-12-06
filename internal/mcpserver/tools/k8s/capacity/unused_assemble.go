package capacity

import (
	"bytes"
	"sort"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Per KIND, not per response: a flat cap would silently drop a whole category (the two orphaned
// PVCs) behind forty ConfigMaps. Counts are never capped, only the listings.
const perKindCap = 15

// Storage first, then broken routing, then idle workloads, then config leftovers: the order an
// on-call would act in, so the head of the list is the part worth reading.
var kindOrder = []string{"PersistentVolumeClaim", "Service", "Deployment", "StatefulSet", "DaemonSet", "ConfigMap", "Secret", "ServiceAccount"}

// crossCheck is what the custom-resource scan saw; a nil *crossCheck means it never ran.
type crossCheck struct {
	enabled        bool // false when the caller turned it off: the note then says the claim is unverified
	crdsScanned    int
	crdsUnreadable []string          // CRDs the ServiceAccount may not read: each is a blind spot, so each is named
	mentions       map[string]string // "namespace/name" -> the custom resource that mentioned it
}

type checked struct {
	ConfigMaps             int `json:"configMaps"`
	Secrets                int `json:"secrets"`
	PersistentVolumeClaims int `json:"persistentVolumeClaims"`
	ServiceAccounts        int `json:"serviceAccounts"`
	Services               int `json:"services"`
	Workloads              int `json:"workloads"`
	ReferenceSources       int `json:"referenceSources"`
}

func checkedOf(s snapshot) checked {
	return checked{len(s.configMaps), len(s.secrets), len(s.pvcs), len(s.serviceAccounts), len(s.services), len(s.workloads), len(s.podSpecs)}
}

type scanOpts struct {
	namespaces int
	complete   bool
}

type assembleOpts struct {
	namespaces int
	complete   bool
	checked    checked
	crossCheck *crossCheck
}

type suppressed struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	KeptBy    string `json:"keptBy"`
}

type crossOut struct {
	Enabled         bool         `json:"enabled"`
	CRDsScanned     int          `json:"crdsScanned"`
	CRDsUnreadable  []string     `json:"crdsUnreadable"`
	SuppressedTotal int          `json:"suppressedTotal"`
	Suppressed      []suppressed `json:"suppressed"`
}

type provenance struct {
	DeclaredInGit int `json:"declaredInGit"`
	Undeclared    int `json:"undeclared"`
}

// kindCounts is `Record<string, number>`: an object whose keys come out in insertion order.
type kindCounts []struct {
	kind string
	n    int
}

func (c kindCounts) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, e := range c {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(e.kind) + ":" + strconv.Itoa(e.n))
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// unusedResult is the tool's answer. orphanKeys is LAST, and so are idleWorkloads in the other
// tool, for the same reason: the agent drops the MIDDLE of any result over 8000 chars, and its
// gate fails closed on a missing key.
type unusedResult struct {
	Scanned struct {
		Namespaces int  `json:"namespaces"`
		Complete   bool `json:"complete"`
	} `json:"scanned"`
	Checked     checked    `json:"checked"`
	UnusedTotal int        `json:"unusedTotal"`
	Counts      kindCounts `json:"counts"`
	Provenance  provenance `json:"provenance"`
	Findings    []finding  `json:"findings"`
	Truncated   bool       `json:"truncated"`
	CrossCheck  *crossOut  `json:"crossCheck,omitempty"`
	Note        string     `json:"note"`
	OrphanKeys  []string   `json:"orphanKeys"`
}

// shapeUnused is the whole scan without a cross-check.
func shapeUnused(snap snapshot, o scanOpts) unusedResult {
	return assembleUnused(collectFindings(snap), assembleOpts{namespaces: o.namespaces, complete: o.complete, checked: checkedOf(snap)})
}

// dropSuppressed removes what an owner or a custom resource explains. An object a CR names is live,
// whatever the native scan concluded: dropped rather than annotated, because a "probably fine" row
// in a cleanup list is a row someone eventually acts on anyway.
func dropSuppressed(all []finding, cc *crossCheck) (kept []finding, drops []suppressed) {
	kept, drops = []finding{}, []suppressed{}
	for _, f := range all {
		by := f.ownerSuppressed
		if by == "" && cc != nil && referenceable[f.Kind] {
			by = cc.mentions[key(f.Namespace, f.Name)]
		}
		if by == "" {
			kept = append(kept, f)
			continue
		}
		drops = append(drops, suppressed{f.Kind, f.Namespace, f.Name, by})
	}
	return kept, drops
}

func assembleUnused(all []finding, o assembleOpts) unusedResult {
	cc := o.crossCheck
	findings, drops := dropSuppressed(all, cc)
	byKind := map[string][]finding{}
	for _, f := range findings {
		byKind[f.Kind] = append(byKind[f.Kind], f)
	}
	counts, shown, truncated, total := kindCounts{}, []finding{}, false, 0
	for _, kind := range kindOrder {
		list := byKind[kind]
		if len(list) == 0 {
			continue
		}
		// localeCompare in TypeScript; ICU and byte order agree on DNS-1123 names (lowercase, - . /).
		sort.SliceStable(list, func(i, j int) bool {
			return key(list[i].Namespace, list[i].Name) < key(list[j].Namespace, list[j].Name)
		})
		counts = append(counts, struct {
			kind string
			n    int
		}{kind, len(list)})
		total += len(list)
		truncated = truncated || len(list) > perKindCap
		shown = append(shown, list[:min(len(list), perKindCap)]...)
	}
	declared, orphans := 0, []string{}
	for _, f := range findings {
		switch f.ManagedBy {
		case k8s.ManagedFlux, k8s.ManagedHelm:
			declared++
		case k8s.ManagedNone:
			// `namespace/kind/name` for every finding nothing declares: the deletable set, and the only
			// thing k8s_delete_orphan may be proposed against. A key here says removal is even the right
			// shape of answer, which it never is for something Flux or Helm declares.
			orphans = append(orphans, f.Namespace+"/"+f.Kind+"/"+f.Name)
		}
	}
	sort.Strings(orphans)
	out := unusedResult{Checked: o.checked, UnusedTotal: total, Counts: counts, Findings: shown, Truncated: truncated,
		Provenance: provenance{DeclaredInGit: declared, Undeclared: len(findings) - declared},
		Note:       unusedNote(cc, o.complete), OrphanKeys: orphans}
	out.Scanned.Namespaces, out.Scanned.Complete = o.namespaces, o.complete
	if cc != nil {
		out.CrossCheck = &crossOut{Enabled: cc.enabled, CRDsScanned: cc.crdsScanned, CRDsUnreadable: capped(cc.crdsUnreadable, 20),
			SuppressedTotal: len(drops), Suppressed: drops[:min(len(drops), perKindCap)]}
	}
	return out
}

func capped(s []string, n int) []string {
	if s == nil {
		return []string{}
	}
	return s[:min(len(s), n)]
}

// unusedNote is assembled from what the cross-check saw rather than written once: an unreadable CRD
// is a blind spot and must downgrade the wording. "Not referenced" and "not referenced as far as I
// could look" are different sentences, and only one survives contact with an operator.
func unusedNote(cc *crossCheck, complete bool) string {
	var verdict string
	switch {
	case cc != nil && cc.enabled && cc.crdsScanned == 0 && len(cc.crdsUnreadable) == 0:
		verdict = "No ConfigMap/Secret/PVC/ServiceAccount candidate survived the native scan, so there was nothing " +
			"left for the custom-resource cross-check to disprove."
	case cc == nil || !cc.enabled:
		verdict = "Custom resources were NOT cross-checked (cross_check_crds is off), so a ConfigMap or Secret an " +
			"operator names in its CR spec is in this list and must not be removed."
	case len(cc.crdsUnreadable) > 0:
		verdict = strconv.Itoa(cc.crdsScanned) + " CRD kinds were scanned for mentions, but " + strconv.Itoa(len(cc.crdsUnreadable)) + " could NOT be " +
			"read (RBAC): " + strings.Join(cc.crdsUnreadable[:min(len(cc.crdsUnreadable), 5)], ", ") + ". Anything those operators reference still " +
			"looks unused here — say the cross-check was partial."
	default:
		verdict = "All " + strconv.Itoa(cc.crdsScanned) + " CRD kinds in the cluster were scanned for mentions of these names, so an " +
			"operator-referenced object has already been removed from the list."
	}
	note := "References come from running pods, every Deployment/StatefulSet/DaemonSet/Job/CronJob pod " +
		"template, and each object's ownerReferences. " + verdict +
		" Still a review list, not a delete list: an object read by name at runtime (a `kubectl create " +
		"--from-file`, an app reading its own ConfigMap through the API) leaves no trace anywhere. Name " +
		"the owner before proposing removal." +
		" Each finding carries `managedBy`: `flux`/`helm` means the cluster is not the place to remove " +
		"it — Flux restores it on the next reconcile, so removal is a PR against the GitOps repo — AND it " +
		"is evidence the finding is wrong, because somebody declared that object on purpose. `none` means " +
		"nothing declares it and no owner explains it: that is the only genuine orphan shape here."
	if !complete {
		note += " SCAN INCOMPLETE — hit its item ceiling, so some references were never read; treat every finding as unverified."
	}
	return note
}
