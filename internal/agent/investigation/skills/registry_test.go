package skills

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func goodReg(t *testing.T) *Registry {
	t.Helper()
	r, err := Load(os.DirFS("testdata/good"))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func names(ss []*Skill) []string {
	out := []string{}
	for _, s := range ss {
		out = append(out, s.Name)
	}
	return out
}

func mapFS(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for k, v := range files {
		m[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return m
}

func sk(name, when, body string) string {
	return strings.Join([]string{"---", "name: " + name, "description: d", "when: " + when, "---", body}, "\n")
}

func TestLoadSortedWithSizes(t *testing.T) {
	r := goodReg(t)
	if got := names(r.All()); !reflect.DeepEqual(got, []string{"crashloopbackoff", "oomkilled", "pvc-pending", "rca-format"}) {
		t.Fatal(got)
	}
	for _, s := range r.All() {
		if s.Chars <= 0 {
			t.Errorf("%s has no size", s.Name)
		}
		if (s.Name == "rca-format") != (s.When == nil) {
			t.Errorf("%s: always-ness wrong", s.Name)
		}
	}
}

func TestAlwaysSelectedMatchedOnlyOnHit(t *testing.T) {
	sel := goodReg(t).Select("Pod api-7f was OOMKilled (exit code 137)")
	if got := names(sel.Selected); !reflect.DeepEqual(got, []string{"rca-format", "oomkilled"}) {
		t.Fatal(got)
	}
}

func TestMatchingCaseInsensitiveAndSkipsAlreadyLoaded(t *testing.T) {
	sel := goodReg(t).SelectExcluding("OOMKILL", map[string]struct{}{"rca-format": {}, "oomkilled": {}})
	if len(sel.Selected) != 0 {
		t.Fatal(names(sel.Selected))
	}
}

func TestCapKeepsBestThreeAndReportsRest(t *testing.T) {
	r, err := Load(mapFS(map[string]string{"a.md": sk("aaa", "boom", "b"), "b.md": sk("bbb", "boom", "b"), "c.md": sk("ccc", "boom", "b"), "d.md": sk("ddd", "boom", "b")}))
	if err != nil {
		t.Fatal(err)
	}
	sel := r.Select("boom")
	if len(sel.Selected) != MaxMatchedSkills || !reflect.DeepEqual(names(sel.Selected), []string{"aaa", "bbb", "ccc"}) || !reflect.DeepEqual(sel.Overflow, []string{"ddd"}) {
		t.Fatal(names(sel.Selected), sel.Overflow)
	}
}

func TestMoreDistinctMatchesOutranksFewer(t *testing.T) {
	r, _ := Load(mapFS(map[string]string{"one.md": sk("one", "alpha", "b"), "two.md": sk("two", "alpha|beta|gamma", "b")}))
	if got := names(r.Select("alpha beta gamma").Selected); !reflect.DeepEqual(got, []string{"two", "one"}) {
		t.Fatal(got)
	}
}

func TestTriggerIsCapped(t *testing.T) {
	got := names(goodReg(t).Select(strings.Repeat("x", 4000) + " oomkill").Selected)
	if !reflect.DeepEqual(got, []string{"rca-format"}) {
		t.Fatal(got)
	}
}

// 2000 emoji are 4000 UTF-16 units, so the cap lands right after them and the keyword is cut off;
// counting runes (4000 of them) would keep it. 1990 emoji leave room for the whole keyword.
func TestTriggerCapCountsUTF16(t *testing.T) {
	r := goodReg(t)
	if got := names(r.Select(strings.Repeat("😀", 2000) + " oomkill").Selected); !reflect.DeepEqual(got, []string{"rca-format"}) {
		t.Fatal(got)
	}
	if got := names(r.Select(strings.Repeat("😀", 1999) + " oomkill").Selected); !reflect.DeepEqual(got, []string{"rca-format"}) {
		t.Fatal(got) // " o" fits, "oomkill" does not
	}
	if got := names(r.Select(strings.Repeat("😀", 1990) + " oomkill").Selected); !reflect.DeepEqual(got, []string{"rca-format", "oomkilled"}) {
		t.Fatal(got)
	}
}

func TestLoadRejections(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"empty directory", map[string]string{}, "holds no .md files"},
		{"missing key", map[string]string{"a.md": "---\nname: a\ndescription: d\n---\nb"}, `a.md: missing required key "when"`},
		{"unknown key", map[string]string{"a.md": "---\nname: a\ndescription: d\nwhen: x\ncolour: red\n---\nb"}, `a.md: unknown key "colour"`},
		{"illegal name", map[string]string{"a.md": sk("Not_A_Name", "x", "b")}, "must match"},
		{"uncompilable regex", map[string]string{"a.md": sk("a", "([unclosed", "b")}, "a.md: when is not a valid regex"},
		{"empty body", map[string]string{"a.md": "---\nname: a\ndescription: d\nwhen: x\n---\n  "}, "a.md: body is empty"},
		{"duplicate name", map[string]string{"a.md": sk("dup", "x", "b"), "b.md": sk("dup", "y", "b")}, `duplicate skill name "dup" in a.md and b.md`},
		{"oversized file", map[string]string{"a.md": sk("a", "x", strings.Repeat("y", SkillMaxChars))}, "exceeds SKILL_MAX_CHARS"},
		{"lookbehind", map[string]string{"a.md": sk("a", `(?<=x)y`, "b")}, "a.md: when is not a valid regex"},
		{"backreference", map[string]string{"a.md": sk("a", `(x)\1`, "b")}, "a.md: when is not a valid regex"},
		{"nested lookahead", map[string]string{"a.md": sk("a", `(x(?!y))z`, "b")}, "a.md: when is not a valid regex"},
	}
	for _, c := range cases {
		_, err := Load(mapFS(c.files))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := Load(fstest.MapFS{}); err == nil {
		t.Error("an empty FS must fail")
	}
}

// resource-rightsizing's `\bidle\b(?! in\b)` is the one lookahead the shipped skills use.
func TestTrailingNegativeLookaheadIsEmulated(t *testing.T) {
	r, err := Load(mapFS(map[string]string{"a.md": sk("a", `\bidle\b(?! in\b)|wasted`, "b")}))
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{"idle node": true, "idle": true, "idle in transaction": false, "IDLE IN x": false, "idle inside": true, "wasted": true, "idle in": false} {
		if got := len(r.Select(text).Selected) == 1; got != want {
			t.Errorf("%q selected=%v want %v", text, got, want)
		}
	}
}

func TestIsShapeAndKeysOnMode(t *testing.T) {
	r, _ := Load(mapFS(map[string]string{"a.md": sk("a", "mode:(alert|investigation)", "b"), "b.md": sk("b", "mode:postmortem", "b"), "c.md": sk("c", "oom", "b")}))
	by := map[string]*Skill{}
	for _, s := range r.All() {
		by[s.Name] = s
	}
	if !by["a"].IsShape() || !by["b"].IsShape() || by["c"].IsShape() {
		t.Error("IsShape")
	}
	if !by["a"].KeysOnMode() || by["b"].KeysOnMode() || by["c"].KeysOnMode() {
		t.Error("KeysOnMode")
	}
}
