package inspect

import (
	"bytes"
	"sort"
	"strconv"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/redact"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Change timeline, the pure half (changes.ts): every function takes plain values, so the
// decisions (what counts as a change, what a secret renders as) are tested without a cluster.
//
// The diff is over the POD TEMPLATE, not the image tag: every revision of checkout-gateway runs
// `:latest`, so a tag diff says "nothing changed" about a real rollout.

type fieldDiff struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// change prints in two key orders, as the TypeScript object literals do: a config change is
// {at, source, kind, workload}, the other two {at, source, workload, revision?, kind, diff?}.
type change struct {
	At, Source, Kind, Workload, Revision string
	Diff                                 []fieldDiff
}

func (c change) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	put := func(k string, v any) {
		if b.Len() > 1 {
			b.WriteByte(',')
		}
		kb, _ := response.Marshal(k)
		vb, _ := response.Marshal(v)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	put("at", c.At)
	put("source", c.Source)
	if c.Source == "config" {
		put("kind", c.Kind)
		put("workload", c.Workload)
	} else {
		put("workload", c.Workload)
		if c.Revision != "" {
			put("revision", c.Revision)
		}
		put("kind", c.Kind)
		if c.Diff != nil {
			put("diff", c.Diff)
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

type window struct{ from, to time.Time }

// tmplContainer holds what the diff reads of a container; command, args and probes are kept as
// the JSON.stringify of them, which is all the diff ever compares.
type tmplContainer struct {
	name                string
	image               *string
	command, args       *string
	env                 []tmplEnv
	requests, limits    map[string]string
	readiness, liveness *string
}

type tmplEnv struct {
	name      string
	value     *string
	secretRef *[2]*string // name, key
	configRef *[2]*string
	fieldPath *string
	fieldRef  bool
}

type podTemplate struct {
	annotations map[string]string
	containers  []tmplContainer
	configMaps  []string // names the template references, in the order found
}

type revision struct {
	revision float64
	at       string
	template podTemplate
}

type helmEntry struct {
	version                                *float64
	chartVersion, configDigest, deployedAt *string
}

type configMapMeta struct {
	name   string
	fields []string // managedFields times that were set
}

const (
	absent      = "(none)"
	restartedAt = "kubectl.kubernetes.io/restartedAt"
)

func inWindow(at string, w window) bool {
	t := mcpserver.ParseJSDate(at)
	return t >= float64(w.from.UnixMilli()) && t <= float64(w.to.UnixMilli())
}

func orAbsent(s *string) string {
	if s == nil {
		return absent
	}
	return *s
}

func jsStr(s *string) string { // a template literal prints a missing value as "undefined"
	if s == nil {
		return "undefined"
	}
	return *s
}

// envValue: a secret's VALUE never leaves this function, only where it comes from.
func envValue(e tmplEnv) string {
	switch {
	case e.value != nil:
		return *e.value
	case e.secretRef != nil:
		return "secret:" + jsStr(e.secretRef[0]) + "/" + jsStr(e.secretRef[1])
	case e.configRef != nil:
		return "configmap:" + jsStr(e.configRef[0]) + "/" + jsStr(e.configRef[1])
	case e.fieldRef:
		return "field:" + jsStr(e.fieldPath)
	}
	return "(from source)"
}

// orderedUnion is [...new Set([...a, ...b])].
func orderedUnion(a, b []string) []string {
	out := append([]string{}, a...)
	seen := map[string]bool{}
	for _, k := range a {
		seen[k] = true
	}
	for _, k := range b {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

func containerIndex(t podTemplate) ([]string, map[string]tmplContainer) {
	var names []string
	m := map[string]tmplContainer{}
	for _, c := range t.containers {
		if _, ok := m[c.name]; !ok {
			names = append(names, c.name)
		}
		m[c.name] = c
	}
	return names, m
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func lookup(m map[string]string, k string) *string {
	if v, ok := m[k]; ok {
		return &v
	}
	return nil
}

// maskArgs is a container's command or args as they may be shown (see redact.Args).
func maskArgs(s *string) *string {
	if s == nil {
		return nil
	}
	out := redact.Args(*s)
	return &out
}

// envMap returns each variable's value as compared (raw) and as shown: a literal under a secret-like name is
// hidden and any other literal passes through Secrets, a reference is a name and stays.
func envMap(c tmplContainer) (keys []string, raw, shown map[string]string) {
	raw, shown = map[string]string{}, map[string]string{}
	for _, e := range c.env {
		if _, ok := raw[e.name]; !ok {
			keys = append(keys, e.name)
		}
		raw[e.name] = envValue(e)
		shown[e.name] = raw[e.name]
		switch {
		case e.value == nil:
		default:
			shown[e.name] = redact.Env(e.name, raw[e.name])
		}
	}
	return keys, raw, shown
}

func ptrEq(a, b *string) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func diffPodTemplates(prev, next podTemplate) []fieldDiff {
	out := []fieldDiff{}
	// the comparison is over the raw values, so a changed secret is still listed; only what is shown is masked
	addShown := func(field string, a, b, sa, sb *string) {
		if !ptrEq(a, b) {
			out = append(out, fieldDiff{field, orAbsent(sa), orAbsent(sb)})
		}
	}
	add := func(field string, a, b *string) { addShown(field, a, b, a, b) }
	pn, p := containerIndex(prev)
	nn, n := containerIndex(next)
	for _, name := range orderedUnion(pn, nn) {
		a, aok := p[name]
		b, bok := n[name]
		if !aok || !bok {
			present := "present"
			if aok {
				add("container "+name, &present, nil)
			} else {
				add("container "+name, nil, &present)
			}
			continue
		}
		add(name+".image", a.image, b.image)
		addShown(name+".command", a.command, b.command, maskArgs(a.command), maskArgs(b.command))
		addShown(name+".args", a.args, b.args, maskArgs(a.args), maskArgs(b.args))
		ak, am, ash := envMap(a)
		bk, bm, bsh := envMap(b)
		for _, k := range orderedUnion(ak, bk) {
			addShown(name+".env."+k, lookup(am, k), lookup(bm, k), lookup(ash, k), lookup(bsh, k))
		}
		for _, side := range []struct {
			name   string
			ra, rb map[string]string
		}{{"requests", a.requests, b.requests}, {"limits", a.limits, b.limits}} {
			for _, k := range orderedUnion(sortedMapKeys(side.ra), sortedMapKeys(side.rb)) {
				add(name+".resources."+side.name+"."+k, lookup(side.ra, k), lookup(side.rb, k))
			}
		}
		add(name+".readinessProbe", a.readiness, b.readiness)
		add(name+".livenessProbe", a.liveness, b.liveness)
	}
	return out
}

func jsNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// rolloutChanges: `at` is the revision object's creationTimestamp, so a rollback that REUSES an
// old ReplicaSet (it only bumps the revision annotation) is invisible here.
func rolloutChanges(workload string, revisions []revision, w window) []change {
	sorted := append([]revision{}, revisions...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].revision < sorted[j].revision })
	out := []change{}
	for i, r := range sorted {
		if !inWindow(r.at, w) {
			continue
		}
		c := change{At: r.at, Source: "rollout", Workload: workload, Revision: jsNum(r.revision)}
		if i == 0 {
			c.Kind = "spec-change"
			if r.revision == 1 {
				c.Kind = "created"
			}
			out = append(out, c)
			continue
		}
		prev := sorted[i-1]
		pa, pok := prev.template.annotations[restartedAt]
		ra, rok := r.template.annotations[restartedAt]
		c.Kind = "spec-change"
		if diff := diffPodTemplates(prev.template, r.template); len(diff) > 0 {
			c.Diff = diff
		} else if pa != ra || pok != rok {
			c.Kind = "restart"
		}
		out = append(out, c)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// helmChanges reads Flux's status.history, newest first.
func helmChanges(hr string, history []helmEntry, w window) []change {
	out := []change{}
	for i, e := range history {
		if e.deployedAt == nil || !inWindow(*e.deployedAt, w) {
			continue
		}
		c := change{At: *e.deployedAt, Source: "helm", Workload: "HelmRelease/" + hr}
		if e.version != nil {
			c.Revision = jsNum(*e.version)
		}
		switch {
		case i+1 >= len(history):
			// Flux keeps only a few snapshots, so "no older entry" usually means "the predecessor
			// aged out", not "first deploy": only version 1 can claim `created`.
			c.Kind = "deployed"
			if e.version != nil && *e.version == 1 {
				c.Kind = "created"
			}
		case !ptrEq(history[i+1].chartVersion, e.chartVersion):
			c.Kind = "chart-upgrade"
			c.Diff = []fieldDiff{{"chart", orAbsent(history[i+1].chartVersion), orAbsent(e.chartVersion)}}
		case !ptrEq(history[i+1].configDigest, e.configDigest):
			c.Kind = "values-changed"
		default:
			continue
		}
		out = append(out, c)
	}
	return out
}

// referencedConfigMaps reads env refs, envFrom and volumes. The result is never nil: nil means
// "the rollout source was unread" to configChanges.
func referencedConfigMaps(templates []podTemplate) map[string]bool {
	names := map[string]bool{}
	for _, t := range templates {
		for _, n := range t.configMaps {
			names[n] = true
		}
	}
	return names
}

// configChanges: Kubernetes keeps no previous content, so a ConfigMap change is a time and
// nothing else. referenced nil = the rollout source was unread, so every ConfigMap counts.
func configChanges(cms []configMapMeta, referenced map[string]bool, w window) []change {
	out := []change{}
	for _, cm := range cms {
		if referenced != nil && !referenced[cm.name] {
			continue
		}
		latest := ""
		for _, t := range cm.fields {
			if t > latest {
				latest = t
			}
		}
		if latest != "" && inWindow(latest, w) {
			out = append(out, change{At: latest, Source: "config", Kind: "config-updated", Workload: "ConfigMap/" + cm.name})
		}
	}
	return out
}
