package write

import (
	"bytes"
	"maps"
	"math"
	"slices"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// An orphan's backup is the only undo of a delete, so it is built to be re-applied as it stands
// and to read the way the TypeScript tool printed it (key order included).

type member struct {
	key string
	val any
}

// object is a JSON object that keeps the order it was built in (a Go map would sort it).
type object []member

// MarshalJSON writes the members in order, unescaped like every other result.
func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := response.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		v, err := response.Marshal(m.val)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// isIndex is a canonical array index: the keys a JavaScript object lists first.
func isIndex(k string) bool {
	n, err := strconv.ParseUint(k, 10, 32)
	return err == nil && n < math.MaxUint32 && strconv.FormatUint(n, 10) == k
}

// jsOrder returns v with every object in the order the TypeScript tool's client-node models
// listed it: index-like keys ascending, then the rest by name. A model's fields are generated
// alphabetically and the apiserver sorts every map it sends, so by name is also the order the
// TypeScript printed; a plain Go map would put "10" before "2" where JavaScript puts "2" first.
func jsOrder(v any) any {
	switch t := v.(type) {
	case map[string]any:
		keys := slices.Sorted(maps.Keys(t))
		idx := slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return !isIndex(k) })
		slices.SortFunc(idx, func(a, b string) int {
			x, _ := strconv.ParseUint(a, 10, 32)
			y, _ := strconv.ParseUint(b, 10, 32)
			return int(x) - int(y)
		})
		o := make(object, 0, len(t))
		for _, k := range idx {
			o = append(o, member{k, jsOrder(t[k])})
		}
		for _, k := range keys {
			if !isIndex(k) {
				o = append(o, member{k, jsOrder(t[k])})
			}
		}
		return o
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = jsOrder(t[i])
		}
		return out
	}
	return v
}

// objectMetaKeys are the V1ObjectMeta fields client-node's model deserialized: it dropped the rest.
var objectMetaKeys = []string{"annotations", "creationTimestamp", "deletionGracePeriodSeconds", "deletionTimestamp", "finalizers",
	"generateName", "generation", "labels", "managedFields", "name", "namespace", "ownerReferences", "resourceVersion", "selfLink", "uid"}

// serverFields make a manifest un-appliable; the owner references and finalizers go with them.
var serverFields = []string{"uid", "resourceVersion", "generation", "creationTimestamp", "managedFields", "selfLink", "ownerReferences", "finalizers"}

const lastApplied = "kubectl.kubernetes.io/last-applied-configuration" // rejected on re-apply when stale

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	}
	return true
}

// restorableMeta is the object's metadata as `kubectl apply -f` would accept it back.
func restorableMeta(obj map[string]any) map[string]any {
	src, _ := obj["metadata"].(map[string]any)
	meta := map[string]any{}
	for _, k := range objectMetaKeys {
		if v, ok := src[k]; ok {
			meta[k] = v
		}
	}
	for _, f := range serverFields {
		delete(meta, f)
	}
	if s, ok := meta["deletionTimestamp"].(string); ok { // a Date in the model, printed with milliseconds
		meta["deletionTimestamp"] = nil
		if ms := mcpserver.ParseJSDate(s); !math.IsNaN(ms) {
			meta["deletionTimestamp"] = mcpserver.ISOFromMillis(ms)
		}
	}
	ann, _ := meta["annotations"].(map[string]any)
	ann = maps.Clone(ann)
	delete(ann, lastApplied)
	if len(ann) > 0 {
		meta["annotations"] = ann
	} else {
		delete(meta, "annotations")
	}
	return meta
}

// restorableManifest is the object as `kubectl apply -f` would accept it back: the server-set
// fields, the status and, for a Service, the IPs this cluster's allocator assigned are gone, and
// nothing else is. "The backup restores what we deleted" is the claim that makes this tool
// acceptable at all, and one leftover resourceVersion fails every restore with a conflict.
func restorableManifest(kind string, obj map[string]any) object {
	k := orphanKinds[kind]
	out := object{{"apiVersion", k.apiVersion}, {"kind", k.kind}, {"metadata", jsOrder(restorableMeta(obj))}}
	if spec, ok := obj["spec"].(map[string]any); ok {
		spec = maps.Clone(spec)
		if kind == "service" {
			// a Service's assigned IPs belong to this cluster's allocator, not to the manifest: kept,
			// the restore fails with "provided IP is already allocated"
			delete(spec, "clusterIP")
			delete(spec, "clusterIPs")
		}
		out = append(out, member{"spec", jsOrder(spec)})
	}
	// data and the like are kept when set; immutable and automountServiceAccountToken whenever
	// present, because false is the value that matters (TypeScript dropped both: a restored
	// ServiceAccount would mount API tokens into every pod again)
	for _, f := range []string{"data", "binaryData", "immutable", "secrets", "imagePullSecrets", "automountServiceAccountToken"} {
		if v, ok := obj[f]; ok && (truthy(v) || f == "immutable" || f == "automountServiceAccountToken") && v != nil {
			out = append(out, member{f, jsOrder(v)})
		}
	}
	return out
}
