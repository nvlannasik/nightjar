package gitops

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
)

// ts_goldens.json is what the TypeScript parseGitOpsPreview and pickRevertCommit returned.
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
	for _, c := range loadGoldens(t).Preview {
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
	for _, c := range loadGoldens(t).Pick {
		got, ok := PickRevertCommit(c.Timeline, c.HelmRelease, c.Before)
		if got.SHA != c.WantSha || ok != (c.WantSha != "") {
			t.Errorf("%s: got %q ok=%v, want %q", c.Name, got.SHA, ok, c.WantSha)
		}
	}
}
