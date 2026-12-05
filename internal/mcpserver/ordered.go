package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// orderedObj is a decoded JSON object that remembers its key order, so a redacted result keeps
// the order the handler produced (a map would sort it).
type orderedObj struct {
	keys []string
	vals map[string]any
}

func (o *orderedObj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, err := response.Marshal(k)
		if err != nil {
			return nil, err
		}
		vb, err := response.Marshal(o.vals[k])
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// decodeOrdered decodes JSON into string, json.Number, bool, nil, []any and *orderedObj.
func decodeOrdered(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := decodeValue(d)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data after JSON value")
	}
	return v, nil
}

func decodeValue(d *json.Decoder) (any, error) {
	tok, err := d.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if delim == '[' {
		arr := []any{}
		for d.More() {
			v, err := decodeValue(d)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		_, err = d.Token()
		return arr, err
	}
	o := &orderedObj{vals: map[string]any{}}
	for d.More() {
		kt, err := d.Token()
		if err != nil {
			return nil, err
		}
		k := kt.(string)
		v, err := decodeValue(d)
		if err != nil {
			return nil, err
		}
		if _, dup := o.vals[k]; !dup {
			o.keys = append(o.keys, k)
		}
		o.vals[k] = v
	}
	_, err = d.Token()
	return o, err
}
