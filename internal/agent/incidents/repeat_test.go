package incidents

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

type goldenFile struct {
	Notice, Line, NoticeFresh string
	Workloads                 [][2]string
	Keys                      [][3]json.RawMessage
}

func loadGolden(t *testing.T) goldenFile {
	t.Helper()
	b, err := os.ReadFile("testdata/lifecycle_ts.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func tm(s string) time.Time { x, _ := time.Parse(time.RFC3339, s); return x }

func TestRepeatTextsEqualTS(t *testing.T) {
	g := loadGolden(t)
	now := tm("2026-11-24T12:00:00Z")
	prior := PriorIncident{ID: 42, CreatedAt: tm("2026-11-24T05:29:00Z"), ResolvedAt: tm("2026-11-24T10:30:00Z"),
		RootCause: "  Node  memory\n\npressure \u00a0 caused by " + strings.Repeat("x", 800)}
	if got := RepeatNotice(prior, now, 3); got != g.Notice {
		t.Errorf("notice:\n%s\nwant\n%s", got, g.Notice)
	}
	if got := RepeatLine(prior, now, 3); got != g.Line {
		t.Errorf("line: %s", got)
	}
	fresh := PriorIncident{ID: 42, CreatedAt: tm("2026-11-24T11:50:00Z"), ResolvedAt: tm("2026-11-24T11:55:00Z"), RootCause: "short"}
	if got := RepeatNotice(fresh, now, 2); got != g.NoticeFresh {
		t.Errorf("fresh (hours floor at 1): %s", got)
	}
}

func TestWorkloadOfEqualsTS(t *testing.T) {
	g := loadGolden(t)
	if len(g.Workloads) != 7 {
		t.Fatalf("golden has %d cases, want 7: the set was changed or truncated", len(g.Workloads))
	}
	for _, w := range g.Workloads {
		if got := WorkloadOf(w[0]); got != w[1] {
			t.Errorf("%s: %s want %s", w[0], got, w[1])
		}
	}
}

func TestRepeatKeyEqualsTS(t *testing.T) {
	g := loadGolden(t)
	if len(g.Keys) != 7 {
		t.Fatalf("golden has %d cases, want 7: the set was changed or truncated", len(g.Keys))
	}
	for _, k := range g.Keys {
		var labels map[string]string
		var subjects []string
		var want *string
		_ = json.Unmarshal(k[0], &labels)
		_ = json.Unmarshal(k[1], &subjects)
		_ = json.Unmarshal(k[2], &want)
		got, ok := RepeatKey(labels, subjects)
		if (want == nil) == ok || (ok && got != *want) {
			t.Errorf("%v %v: %q %v want %v", labels, subjects, got, ok, want)
		}
	}
}

func TestRepeatKeyDoesNotReorderCallersSubjects(t *testing.T) {
	s := []string{"b", "a"}
	RepeatKey(map[string]string{"namespace": "n"}, s)
	if s[0] != "b" {
		t.Fatal("sorted a copy")
	}
}
