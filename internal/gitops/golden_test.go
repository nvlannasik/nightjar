package gitops

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// The cases and their expected answers come from the TypeScript resolve.ts run over the same
// fixtures (a scratch generator, not committed): cases.json is the input, expected.json what
// resolveGitOpsEdit / locateKeys returned.

type goldenCase struct {
	Kind    string     `json:"kind"`
	Name    string     `json:"name"`
	Files   []jsonFile `json:"files"`
	Base    []jsonFile `json:"base"`
	Overlay []jsonFile `json:"overlay"`
	HR      HelmRef    `json:"hr"`
	Spec    struct {
		Action    string             `json:"action"`
		Container string             `json:"container"`
		Component string             `json:"component"`
		Changes   []sqsgitops.Change `json:"changes"`
	} `json:"spec"`
	Target sqsgitops.Target `json:"target"`
}

type jsonFile struct{ Path, Content string }

func repoFiles(in []jsonFile) []RepoFile {
	if in == nil {
		return nil
	}
	out := make([]RepoFile, len(in))
	for i, f := range in {
		out[i] = RepoFile(f)
	}
	return out
}

type tsEdit struct {
	OK            bool             `json:"ok"`
	Path          string           `json:"path"`
	ValuesKey     string           `json:"valuesKey"`
	Before        string           `json:"before"`
	After         string           `json:"after"`
	NewContent    string           `json:"newContent"`
	Diff          string           `json:"diff"`
	AddedFromBase bool             `json:"addedFromBase"`
	Reason        string           `json:"reason"`
	TryBase       bool             `json:"tryBase"`
	Drift         *sqsgitops.Drift `json:"drift"`
}

func loadGolden(t *testing.T) ([]goldenCase, []json.RawMessage) {
	t.Helper()
	var cases []goldenCase
	var expected []json.RawMessage
	for file, dst := range map[string]any{"testdata/cases.json": &cases, "testdata/expected.json": &expected} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, dst); err != nil {
			t.Fatal(err)
		}
	}
	if len(cases) != len(expected) {
		t.Fatalf("%d cases, %d expected", len(cases), len(expected))
	}
	return cases, expected
}

func TestTSGoldens(t *testing.T) {
	cases, expected := loadGolden(t)
	for i, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if c.Kind == "locate" {
				goldenLocate(t, c, expected[i])
				return
			}
			var want tsEdit
			if err := json.Unmarshal(expected[i], &want); err != nil {
				t.Fatal(err)
			}
			spec := ChangeSpec{Action: c.Spec.Action, Container: c.Spec.Container, Component: c.Spec.Component, Changes: c.Spec.Changes}
			got := Edit(repoFiles(c.Files), c.HR, spec, repoFiles(c.Base))
			checkEdit(t, got, want)
		})
	}
}

func checkEdit(t *testing.T, got EditResult, want tsEdit) {
	t.Helper()
	if got.OK != want.OK || got.Path != want.Path || got.ValuesKey != want.ValuesKey || got.Before != want.Before ||
		got.After != want.After || got.Reason != want.Reason || got.TryBase != want.TryBase || got.AddedFromBase != want.AddedFromBase {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if !reflect.DeepEqual(got.Drift, want.Drift) {
		t.Fatalf("drift got %+v want %+v", got.Drift, want.Drift)
	}
	wantContent, wantDiff := want.NewContent, want.Diff
	if want.AddedFromBase {
		// The TS re-serialised the whole overlay and so appended a final newline (and a `+` line
		// for it in the diff); we insert lines and leave the rest of the file as it was.
		wantContent = strings.TrimSuffix(wantContent, "\n")
		wantDiff = strings.TrimSuffix(wantDiff, "\n+")
	}
	if got.NewContent != wantContent {
		t.Fatalf("newContent got\n%s\nwant\n%s", got.NewContent, wantContent)
	}
	if got.Diff != wantDiff {
		t.Fatalf("diff got\n%s\nwant\n%s", got.Diff, wantDiff)
	}
}

func goldenLocate(t *testing.T, c goldenCase, raw json.RawMessage) {
	t.Helper()
	got := locateKeys(repoFiles(c.Overlay), repoFiles(c.Base), c.Target)
	gb, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var g, w any
	_ = json.Unmarshal(gb, &g)
	_ = json.Unmarshal(raw, &w)
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("got %s\nwant %s", gb, raw)
	}
	// The same through the Tree, one listing per prefix.
	tree := newMemTree(append(repoFiles(c.Overlay), repoFiles(c.Base)...)...)
	p, err := Locate(context.Background(), tree, sqsgitops.Request{Op: sqsgitops.OpLocate, PathPrefix: "apps/dev/applications", Targets: []sqsgitops.Target{c.Target}})
	if err != nil || !p.OK || len(p.Releases) != 1 {
		t.Fatalf("Locate: %+v %v", p, err)
	}
	if !reflect.DeepEqual(p.Releases[0], got) {
		t.Fatalf("Locate differs from locateKeys: %+v vs %+v", p.Releases[0], got)
	}
}
