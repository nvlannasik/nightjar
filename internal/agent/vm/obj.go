package vm

import (
	"bytes"
	"encoding/json"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Obj is a JSON object that keeps insertion order, as a JS object does: the tool results are
// JSON.stringify'd in TS and the model reads them in that order.
type Obj struct{ kv []objKV }

type objKV struct {
	k string
	v any
}

// Set appends key k, or replaces its value in place when it is already there.
func (o *Obj) Set(k string, v any) {
	for i := range o.kv {
		if o.kv[i].k == k {
			o.kv[i].v = v
			return
		}
	}
	o.kv = append(o.kv, objKV{k, v})
}

// WithPlace is `{...o, cluster, host}`: the trailer the tools add (a nil cluster is JSON null).
func (o Obj) WithPlace(cluster *string, host string) Obj {
	out := Obj{kv: append([]objKV(nil), o.kv...)}
	if cluster == nil {
		out.Set("cluster", nil)
	} else {
		out.Set("cluster", *cluster)
	}
	out.Set("host", host)
	return out
}

// Get is the value under k, for tests and callers that read a result back.
func (o Obj) Get(k string) (any, bool) {
	for _, e := range o.kv {
		if e.k == k {
			return e.v, true
		}
	}
	return nil, false
}

// JSON is JSON.stringify(o): insertion order, no HTML escaping, numbers as JS writes them.
func (o Obj) JSON() string {
	var b bytes.Buffer
	_ = o.write(&b) // values are strings, numbers and nested objects: nothing here can fail to encode
	return b.String()
}

// MarshalJSON lets an Obj sit inside any other JSON value. json.Marshal HTML-escapes what this
// returns; use JSON() for the exact JS text.
func (o Obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	err := o.write(&b)
	return b.Bytes(), err
}

func (o Obj) write(b *bytes.Buffer) error {
	b.WriteByte('{')
	for i, e := range o.kv {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := writeVal(b, e.k); err != nil {
			return err
		}
		b.WriteByte(':')
		if err := writeVal(b, e.v); err != nil {
			return err
		}
	}
	b.WriteByte('}')
	return nil
}

func writeVal(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case Obj:
		return x.write(b)
	case float64:
		b.WriteString(jsstr.NumberString(x))
	case []Obj:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := e.write(b); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeVal(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	default:
		var raw bytes.Buffer
		enc := json.NewEncoder(&raw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(x); err != nil {
			return err
		}
		b.Write(bytes.TrimRight(raw.Bytes(), "\n"))
	}
	return nil
}
