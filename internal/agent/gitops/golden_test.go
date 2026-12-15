package gitops

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
)

// ts_goldens.json is what the TypeScript parseGitOpsPreview and pickRevertCommit returned (pick's whole
// commit as `want`, null for none).
const previewCases, pickCases = 16, 10

type goldens struct {
	Preview []struct {
		Name, Input string
		Want        any
	}
	Pick []struct {
		Name        string
		Timeline    *changes.ChangeTimeline
		HelmRelease string
		Before      string
		WantSha     string
		Want        any
	}
}

func loadGoldens(t *testing.T) goldens {
	t.Helper()
	b, err := os.ReadFile("testdata/ts_goldens.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldens
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestParsePreviewLikeTS(t *testing.T) {
	cases := loadGoldens(t).Preview
	if len(cases) != previewCases {
		t.Fatalf("golden has %d preview cases, want %d", len(cases), previewCases)
	}
	for _, c := range cases {
		got := ParsePreview(c.Input)
		if c.Want == nil {
			if got != nil {
				t.Errorf("%s: got %+v, want nil", c.Name, got)
			}
			continue
		}
		if got == nil {
			t.Errorf("%s: got nil, want a preview", c.Name)
			continue
		}
		b, _ := json.Marshal(got)
		var back any
		_ = json.Unmarshal(b, &back)
		if !reflect.DeepEqual(back, c.Want) {
			t.Errorf("%s:\n got %s\nwant %v", c.Name, b, c.Want)
		}
	}
}

func TestPickRevertCommitLikeTS(t *testing.T) {
	cases := loadGoldens(t).Pick
	if len(cases) != pickCases {
		t.Fatalf("golden has %d pick cases, want %d", len(cases), pickCases)
	}
	for _, c := range cases {
		got, ok := PickRevertCommit(c.Timeline, c.HelmRelease, c.Before)
		var back any // TS's null when there is none, else the whole commit as TS returned it
		if ok {
			b, _ := json.Marshal(got)
			_ = json.Unmarshal(b, &back)
		}
		if !reflect.DeepEqual(back, c.Want) || got.SHA != c.WantSha {
			t.Errorf("%s: got %v ok=%v, want %v", c.Name, back, ok, c.Want)
		}
	}
}
