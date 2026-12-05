// Package goldentest checks that a wire type reproduces a TypeScript-captured payload byte for
// byte in meaning AND in key order (the agent's parsers and its compaction depend on both).
package goldentest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// Run decodes every testdata/*.json into the value its filename prefix selects, re-encodes it
// with response.Marshal and compares the token streams. A file no prefix claims is a failure,
// so a new golden cannot be forgotten.
func Run(t *testing.T, kinds map[string]func() any) {
	t.Helper()
	files, err := filepath.Glob("testdata/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no goldens: %v", err)
	}
	prefixes := make([]string, 0, len(kinds))
	for p := range kinds {
		prefixes = append(prefixes, p)
	}
	sort.Slice(prefixes, func(i, j int) bool { return len(prefixes[i]) > len(prefixes[j]) })
	for _, f := range files {
		name := filepath.Base(f)
		t.Run(name, func(t *testing.T) {
			for _, p := range prefixes {
				if strings.HasPrefix(name, p) {
					roundTrip(t, f, kinds[p]())
					return
				}
			}
			t.Fatalf("no type registered for %s", name)
		})
	}
}

func roundTrip(t *testing.T, path string, v any) {
	t.Helper()
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(golden, v); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	out, err := response.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if diff := firstDiff(golden, out); diff != "" {
		t.Errorf("%s\n golden: %s\n    got: %s", diff, bytes.TrimSpace(golden), out)
	}
}

// firstDiff walks both token streams (keys in order, numbers as literal text).
func firstDiff(a, b []byte) string {
	da, db := decoder(a), decoder(b)
	for i := 0; ; i++ {
		ta, ea := da.Token()
		tb, eb := db.Token()
		if errors.Is(ea, io.EOF) && errors.Is(eb, io.EOF) {
			return ""
		}
		if ea != nil || eb != nil {
			return "token streams differ in length"
		}
		if !reflect.DeepEqual(ta, tb) {
			return "token " + itoa(i) + " differs: " + show(ta) + " vs " + show(tb)
		}
	}
}

func decoder(b []byte) *json.Decoder {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d
}

func show(v any) string {
	s, _ := json.Marshal(v)
	return string(s)
}

func itoa(i int) string { return show(i) }
