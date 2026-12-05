package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/response"
)

func TestPassthroughKeepsOrderAndUnescapes(t *testing.T) {
	got, err := Passthrough([]byte(`{"z":1.0,"a":"x > 0 && y","m":[{"b":2,"a":1}]}`), struct {
		Note string `json:"note"`
		Z    string `json:"z"`
	}{"n", "over"})
	want := `{"z":"over","a":"x > 0 && y","m":[{"b":2,"a":1}],"note":"n"}`
	if err != nil || string(got) != want {
		t.Errorf("got %s %v\nwant %s", got, err, want)
	}
}

func TestJSTimeAndISO(t *testing.T) {
	if b, _ := response.Marshal(struct{ T JSTime }{}); string(b) != `{"T":null}` {
		t.Errorf("zero: %s", b)
	}
	if got := ISOFromMillis(1500); got != "1970-01-01T00:00:01.500Z" {
		t.Errorf("got %s", got)
	}
	if ISOFromMillis(math.NaN()) != "" {
		t.Error("NaN must be empty")
	}
	if !math.IsNaN(ParseJSDate("nope")) || ParseJSDate("2026-09-29T15:03:23Z") != 1790694203000 {
		t.Errorf("ParseJSDate: %v", ParseJSDate("2026-09-29T15:03:23Z"))
	}
}

// matrix1_7MB is a Prometheus range answer of about 1.7 MB: 40 series of 1700 [ts,"value"] samples.
func matrix1_7MB() []byte {
	var b bytes.Buffer
	b.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	for s := 0; s < 40; s++ {
		if s > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"metric":{"__name__":"http_requests_total","pod":"api-%d","job":"k8s"},"values":[`, s)
		for i := 0; i < 1700; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `[%d.%d,"%d.%d"]`, 1790694203+i*15, i%1000, i, s)
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`]}}`)
	return b.Bytes()
}

func BenchmarkNormalize(b *testing.B) {
	raw := matrix1_7MB()
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Normalize(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func withLocal(t *testing.T, loc *time.Location) {
	t.Helper()
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
}

// Expectations are node's Date.parse (TZ=UTC; Asia/Jakarta for the zone-less rows). NaN is -1 here.
func TestParseJSDateMatchesV8(t *testing.T) {
	const nan = -1
	rows := []struct {
		in string
		ms int64
	}{
		{"2026-09-29 15:03:23", 1790694203000},
		{"2026-09-29 15:03:23.456", 1790694203456},
		{"2026-09-29 15:03:23Z", 1790694203000},
		{"2026-09-29 15:03:23+07:00", 1790669003000},
		{"2026-09-29 15:03:23+0700", 1790669003000},
		{"2026-09-29 15:03:23.5-0330", 1790706803500},
		{"2026-09-29 15:03:23.456789+07:00", 1790669003456},
		{"2026-09-29 15:03", 1790694180000},
		{"2026-09-29 15:03:23 +07:00", 1790669003000},
		{"2026-09-29  15:03:23", 1790694203000},
		{"2026-09-29 15:03:23z", 1790694203000},
		{"2026-09-29 25:03:23", nan},
		{"2026-9-29 15:03:23", 1790694203000},
		{"2026-09-29 15:03:23.", nan},
		{"2026-09-29 15:03:23+07", 1790669003000},
		{"2026-09-29 15:03Z", 1790694180000},
		{"2026-09-29 24:00:00", 1790726400000},
		{"2026-09-29 23:60:00", nan},
		{"2026-13-01 10:00:00", nan},
		{"2026-02-31 10:00:00", 1772532000000},
		{"2026-09-29T15:03:23", 1790694203000},
		{"2026-09-29T15:03", 1790694180000},
		{"2026-09-29", 1790640000000},
		{"2026-09-29T15:03:23+07:00", 1790669003000},
		{"2026-09-29T15:03:23.5Z", 1790694203500},
		{"nope", nan},
	}
	withLocal(t, time.UTC)
	for _, r := range rows {
		got := ParseJSDate(r.in)
		if (r.ms == nan) != math.IsNaN(got) || (r.ms != nan && int64(got) != r.ms) {
			t.Errorf("%q: got %v want %d", r.in, got, r.ms)
		}
	}
}

// A date-time without a zone is local time in V8, a date alone is UTC (node, TZ=Asia/Jakarta).
func TestParseJSDateZonelessIsLocal(t *testing.T) {
	withLocal(t, time.FixedZone("WIB", 7*3600))
	for in, want := range map[string]int64{
		"2026-09-29 15:03:23": 1790669003000, "2026-09-29T15:03": 1790668980000,
		"2026-09-29 24:00:00": 1790701200000, "2026-02-31 10:00:00": 1772506800000,
		"2026-09-29": 1790640000000, "2026-09-29 15:03:23Z": 1790694203000,
	} {
		if got := ParseJSDate(in); int64(got) != want {
			t.Errorf("%q: got %v want %d", in, got, want)
		}
	}
}

// Upstreams written in Go escape < > & as <…; JSON.stringify prints them raw.
func TestNormalizeUnescapesEscapedUpstreamInput(t *testing.T) {
	got, err := Normalize([]byte(`{"q":"rate(x[5m]) \u003e 0 \u0026\u0026 y \u003c 1","n":1.0,"e":"a\"b\\c\n\u2028","k\u003c":[ 1 , "p" ]}`))
	want := "{\"q\":\"rate(x[5m]) > 0 && y < 1\",\"n\":1.0,\"e\":\"a\\\"b\\\\c\\n\\u2028\",\"k<\":[1,\"p\"]}"
	if err != nil || string(got) != want {
		t.Errorf("got %s %v\nwant %s", got, err, want)
	}
}

// The streaming pass must print what the tree path (decode, then response.Marshal) printed.
func TestNormalizeStreamEqualsTreePath(t *testing.T) {
	for _, in := range []string{
		`{"a":[],"b":{},"c":null,"d":true,"e":-0.50e+3,"f":"","g":"x y"}`,
		"\n {\"a\" : [ 1 , { \"b\" : \"\\u003cb\\u003e\" } ] }\n",
		`[1,"two",[3,[4]],{"k":{"k":"\\"}}]`,
		`"just a \t string"`, `42`, `null`,
	} {
		tree, err := decodeOrdered([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		want, _ := response.Marshal(tree)
		if got, err := Normalize([]byte(in)); err != nil || string(got) != string(want) {
			t.Errorf("%s: got %s %v want %s", in, got, err, want)
		}
	}
}

func TestNormalizeRejectsBadBodies(t *testing.T) {
	for _, in := range []string{``, `{"a":`, `{"a":1} x`, `{"a":"\x"}`} {
		if got, err := Normalize([]byte(in)); err == nil || !strings.HasPrefix(err.Error(), "unexpected response:") {
			t.Errorf("%q: got %s %v", in, got, err)
		}
	}
}

// A string whose text is backslash-u2028 (not U+2028) must survive intact.
func TestNormalizeKeepsLiteralBackslashU2028(t *testing.T) {
	in := `{"msg":"a\\u2028b"}`
	got, err := Normalize([]byte(in))
	if err != nil || string(got) != in || !json.Valid(got) {
		t.Errorf("got %s %v", got, err)
	}
}
