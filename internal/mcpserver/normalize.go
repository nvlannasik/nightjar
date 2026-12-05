package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// normalizeStream is JSON.stringify(JSON.parse(raw)) in one pass over the bytes: whitespace goes,
// structure, key order and number literals are copied verbatim, and only a string holding a
// backslash is decoded and re-encoded (so < prints as <). An invalid body returns the
// decoder's own error.
//
// shortcut: a duplicate key in one object is copied twice, where JSON.parse keeps the first
// position with the last value; no upstream we query emits one, upgrade if one starts to.
func normalizeStream(raw []byte) ([]byte, error) {
	if !json.Valid(raw) {
		_, err := decodeOrdered(raw)
		if err == nil {
			err = fmt.Errorf("invalid JSON")
		}
		return nil, err
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); {
		switch c := raw[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '"':
			end := stringEnd(raw, i)
			out = appendString(out, raw[i:end])
			i = end
		default:
			j := i + 1
			for j < len(raw) && raw[j] != '"' && raw[j] != ' ' && raw[j] != '\t' && raw[j] != '\r' && raw[j] != '\n' {
				j++
			}
			out = append(out, raw[i:j]...)
			i = j
		}
	}
	return out, nil
}

// stringEnd is the index just past the string token that starts at raw[i] (a valid body).
func stringEnd(raw []byte, i int) int {
	q := bytes.IndexByte(raw[i+1:], '"')
	if bytes.IndexByte(raw[i+1:i+1+q], '\\') < 0 {
		return i + q + 2
	}
	for j := i + 1; ; j++ {
		switch raw[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
}

// appendString copies a string token; one with an escape is decoded and printed the JavaScript way.
func appendString(out, tok []byte) []byte {
	if bytes.IndexByte(tok, '\\') < 0 {
		return append(out, tok...)
	}
	var s string
	_ = json.Unmarshal(tok, &s) // the whole body was validated
	b, _ := response.Marshal(s)
	// JSON.stringify leaves U+2028/U+2029 alone; Go's encoder escapes them.
	b = bytes.ReplaceAll(b, []byte(`\u2028`), []byte("\u2028"))
	b = bytes.ReplaceAll(b, []byte(`\u2029`), []byte("\u2029"))
	return append(out, b...)
}
