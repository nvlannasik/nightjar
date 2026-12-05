package k8s

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nvlannasik/nightjar/pkg/response"
)

var (
	timeType      = reflect.TypeFor[metav1.Time]()
	microTimeType = reflect.TypeFor[metav1.MicroTime]()
	marshalerType = reflect.TypeFor[json.Marshaler]()
)

// ModelJSON encodes a typed Kubernetes object the way JSON.stringify prints the object
// @kubernetes/client-node's ObjectSerializer builds from it: struct keys in the model's order
// (alphabetical by wire name, as in the OpenAPI document its attributeTypeMap comes from; the wire
// and the Go structs use declaration order), map keys sorted, every date-time as a Date
// (toISOString, with milliseconds), a few keys under the names client-node's models give them
// (from -> _from ...), fields the model lacks dropped.
//
// wire is the JSON v was decoded from. Which fields exist comes from it, not from Go's struct
// tags (Go cannot omit a zero struct, so a tag-driven encoder prints `"creationTimestamp":null`
// where an apiserver sent nothing and client-node prints nothing). Nil falls back to the tags.
func ModelJSON(v any, wire []byte) ([]byte, error) {
	var w any
	if len(wire) > 0 && json.Unmarshal(wire, &w) != nil {
		w = nil
	}
	var b bytes.Buffer
	if err := encodeModel(&b, reflect.ValueOf(v), w); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// renamed are the wire keys client-node's generated models rename (reserved words in TypeScript).
var renamed = map[string]string{"from": "_from", "default": "_default", "int": "_int", "continue": "_continue"}

type field struct {
	name string
	v    reflect.Value
}

// fields flattens a struct (inline/embedded structs included) into its JSON-visible fields: those
// present in wire when it is known, else those the tags say Go would print.
func fields(v reflect.Value, wire map[string]any, out []field) []field {
	t := v.Type()
	for i := range t.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		if tag == "-" || !sf.IsExported() {
			continue
		}
		fv := v.Field(i)
		if sf.Anonymous && name == "" && sf.Type.Kind() == reflect.Struct { // `json:",inline"` and plain embedding
			out = fields(fv, wire, out)
			continue
		}
		if name == "" {
			name = sf.Name
		}
		if wire != nil {
			if _, ok := wire[name]; !ok {
				continue
			}
		} else if strings.Contains(opts, "omitempty") && isEmpty(fv) {
			continue
		}
		out = append(out, field{name, fv})
	}
	return out
}

func isEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice:
		return v.IsNil() || (v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface && v.Len() == 0)
	case reflect.String, reflect.Array:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	}
	return false
}

func encodeModel(b *bytes.Buffer, v reflect.Value, w any) error {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			b.WriteString("null")
			return nil
		}
		v = v.Elem()
	}
	switch v.Type() {
	case timeType:
		return encodeTime(b, v.Interface().(metav1.Time).Time)
	case microTimeType:
		return encodeTime(b, v.Interface().(metav1.MicroTime).Time)
	}
	if reflect.PointerTo(v.Type()).Implements(marshalerType) { // Quantity, IntOrString, FieldsV1, RawExtension ...
		return marshalWith(b, v)
	}
	switch v.Kind() {
	case reflect.Struct:
		return encodeStruct(b, v, w)
	case reflect.Map:
		return encodeMap(b, v, w)
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 { // []byte is base64, as on the wire
			return marshalWith(b, v)
		}
		return encodeSlice(b, v, w)
	}
	return marshalWith(b, v)
}

// encodeTime is `new Date(s)` stringified; the zero time is what a null date-time came from.
func encodeTime(b *bytes.Buffer, t time.Time) error {
	if t.IsZero() {
		b.WriteString("null")
		return nil
	}
	b.WriteString(`"` + t.UTC().Format("2006-01-02T15:04:05.000Z") + `"`)
	return nil
}

func marshalWith(b *bytes.Buffer, v reflect.Value) error {
	p := reflect.New(v.Type()) // addressable, so a pointer-receiver MarshalJSON runs too
	p.Elem().Set(v)
	out, err := response.Marshal(p.Interface())
	b.Write(out)
	return err
}

func encodeStruct(b *bytes.Buffer, v reflect.Value, w any) error {
	wire, _ := w.(map[string]any)
	fs := fields(v, wire, nil)
	sort.SliceStable(fs, func(i, j int) bool { return fs[i].name < fs[j].name })
	b.WriteByte('{')
	for i, f := range fs {
		if i > 0 {
			b.WriteByte(',')
		}
		key := f.name
		if r, ok := renamed[key]; ok {
			key = r
		}
		if err := writeKeyValue(b, key, f.v, wire, f.name); err != nil {
			return err
		}
	}
	b.WriteByte('}')
	return nil
}

func encodeMap(b *bytes.Buffer, v reflect.Value, w any) error {
	if v.IsNil() {
		b.WriteString("null")
		return nil
	}
	wire, _ := w.(map[string]any)
	keys := v.MapKeys()
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := writeKeyValue(b, k.String(), v.MapIndex(k), wire, k.String()); err != nil {
			return err
		}
	}
	b.WriteByte('}')
	return nil
}

func encodeSlice(b *bytes.Buffer, v reflect.Value, w any) error {
	if v.Kind() == reflect.Slice && v.IsNil() {
		b.WriteString("null")
		return nil
	}
	wire, _ := w.([]any)
	b.WriteByte('[')
	for i := range v.Len() {
		if i > 0 {
			b.WriteByte(',')
		}
		var wi any
		if i < len(wire) {
			wi = wire[i]
		}
		if err := encodeModel(b, v.Index(i), wi); err != nil {
			return err
		}
	}
	b.WriteByte(']')
	return nil
}

// writeKeyValue writes one member; wire is the enclosing wire object (nil when unknown), wkey the
// member's wire name. A member the wire holds as null is null, whatever Go made of it.
func writeKeyValue(b *bytes.Buffer, key string, v reflect.Value, wire map[string]any, wkey string) error {
	kb, err := response.Marshal(key)
	if err != nil {
		return err
	}
	b.Write(kb)
	b.WriteByte(':')
	child, ok := wire[wkey]
	if ok && child == nil {
		b.WriteString("null")
		return nil
	}
	return encodeModel(b, v, child)
}
