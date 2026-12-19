package vmhttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"mime"
	"net/http"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// maxBody is express.json()'s default limit (100 kB); past it express answers 413.
const maxBody = 100 * 1024

// snapshotMaxChars: a host snapshot is a few KB; anything far larger is not one and is dropped.
const snapshotMaxChars = 64 * 1024

var placeName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

// readBody is express.json(): a JSON content type with a non-empty body must be an object or an
// array (strict mode) or it is 400; over the cap is 413. Anything else leaves an empty body.
// The returned status is 0 when the body is fine; the map is nil for an array or no body.
func readBody(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, int) {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" && !strings.HasSuffix(mt, "+json") {
		return nil, 0
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, maxBody)); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, http.StatusRequestEntityTooLarge
		}
		return nil, http.StatusBadRequest
	}
	raw := bytes.TrimSpace(buf.Bytes())
	if len(raw) == 0 {
		return nil, 0
	}
	switch raw[0] {
	case '[':
		if !json.Valid(raw) {
			return nil, http.StatusBadRequest
		}
		return nil, 0
	case '{':
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return nil, http.StatusBadRequest
		}
		return m, 0
	}
	return nil, http.StatusBadRequest
}

func decode(raw json.RawMessage) any {
	var v any
	_ = json.Unmarshal(raw, &v)
	return v
}

// unitsOf keeps the strings of body.units.
func unitsOf(body map[string]json.RawMessage) []string {
	out := []string{}
	if list, ok := decode(body["units"]).([]any); ok {
		for _, u := range list {
			if s, ok := u.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// jsString is JS String(v) for a decoded JSON value; null and absent are "" (the `?? ""`).
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return jsstr.NumberString(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				parts[i] = jsString(e)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// snapshotOf is the snapshot when it is a JSON object whose compact JSON fits the cap, else nil.
func snapshotOf(body map[string]json.RawMessage) map[string]any {
	raw := body["snapshot"]
	var snap map[string]any
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &snap) != nil || snap == nil {
		return nil
	}
	var c bytes.Buffer
	if json.Compact(&c, raw) != nil || jsstr.Len16(c.String()) > snapshotMaxChars {
		return nil
	}
	return snap
}

// placeOf is the cluster and node a version-4 agent names; anything not shaped like a name is nil.
func placeOf(body map[string]json.RawMessage) vm.HostPlace {
	pick := func(k string) *string {
		if s, ok := decode(body[k]).(string); ok && placeName.MatchString(s) {
			return &s
		}
		return nil
	}
	return vm.HostPlace{Cluster: pick("cluster"), Node: pick("node")}
}

// idOf is Number(params.id) when it is an integer (Number.isInteger), else ok=false.
func idOf(s string) (int64, bool) {
	f, ok := jsstr.ToNumber(s)
	if !ok || f != math.Trunc(f) || math.Abs(f) >= 1<<53 {
		return 0, false
	}
	return int64(f), true
}
