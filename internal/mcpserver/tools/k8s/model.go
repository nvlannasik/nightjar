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
// (alphabetical, as in the OpenAPI document its attributeTypeMap comes from; the wire and the Go
// structs use declaration order), map keys sorted, every date-time as a Date (toISOString, with
// milliseconds), absent fields absent.
func ModelJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := encodeModel(&b, reflect.ValueOf(v)); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

type field struct {
	name string
	v    reflect.Value
}

// fields flattens a struct (inline/embedded structs included) into its JSON-visible fields.
func fields(v reflect.Value, out []field) []field {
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
			out = fields(fv, out)
			continue
		}
		if name == "" {
			name = sf.Name
		}
		if strings.Contains(opts, "omitempty") && isEmpty(fv) {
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

func encodeModel(b *bytes.Buffer, v reflect.Value) error {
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
		return encodeStruct(b, v)
	case reflect.Map:
		return encodeMap(b, v)
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 { // []byte is base64, as on the wire
			return marshalWith(b, v)
		}
		return encodeSlice(b, v)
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

func encodeStruct(b *bytes.Buffer, v reflect.Value) error {
	fs := fields(v, nil)
	sort.SliceStable(fs, func(i, j int) bool { return fs[i].name < fs[j].name })
	b.WriteByte('{')
	for i, f := range fs {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := writeKeyValue(b, f.name, f.v); err != nil {
			return err
		}
	}
	b.WriteByte('}')
	return nil
}

func encodeMap(b *bytes.Buffer, v reflect.Value) error {
	if v.IsNil() {
		b.WriteString("null")
		return nil
	}
	keys := v.MapKeys()
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := writeKeyValue(b, k.String(), v.MapIndex(k)); err != nil {
			return err
		}
	}
	b.WriteByte('}')
	return nil
}

func encodeSlice(b *bytes.Buffer, v reflect.Value) error {
	if v.Kind() == reflect.Slice && v.IsNil() {
		b.WriteString("null")
		return nil
	}
	b.WriteByte('[')
	for i := range v.Len() {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := encodeModel(b, v.Index(i)); err != nil {
			return err
		}
	}
	b.WriteByte(']')
	return nil
}

func writeKeyValue(b *bytes.Buffer, key string, v reflect.Value) error {
	kb, err := response.Marshal(key)
	if err != nil {
		return err
	}
	b.Write(kb)
	b.WriteByte(':')
	return encodeModel(b, v)
}
