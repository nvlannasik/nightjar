package skills_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/prompts"
)

func shipped(t testing.TB) *skills.Registry {
	t.Helper()
	r, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func nameList(ss []*skills.Skill) []string {
	out := []string{}
	for _, s := range ss {
		out = append(out, s.Name)
	}
	return out
}

// picks: selected plus overflow, because "matched" is what the routing tests are about.
func picks(r *skills.Registry, trigger string) []string {
	s := r.Select(trigger)
	return append(nameList(s.Selected), s.Overflow...)
}

type golden struct {
	Coverage     []struct{ Alertname, Summary, Text string }
	ControlPlane struct{ Group, One, App string }
	Bench        map[string]string
	Select       []struct {
		Trigger  string
		Selected []string
		Overflow []string
	}
	Skills []struct {
		Name   string
		Chars  int
		Always bool
	}
}

func loadGolden(t testing.TB) golden {
	t.Helper()
	b, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// The TS registry run over 294 triggers (every test input, the alert rules, the bench alerts, each
// with and without a mode tag) must select the same skills, in the same order, with the same overflow.
func TestSelectMatchesTypeScript(t *testing.T) {
	r, g := shipped(t), loadGolden(t)
	for _, c := range g.Select {
		s := r.Select(c.Trigger)
		got, want := nameList(s.Selected), c.Selected
		if !slices.Equal(got, want) || !slices.Equal(append([]string{}, s.Overflow...), append([]string{}, c.Overflow...)) {
			t.Errorf("trigger %.80q\n  got  %v / %v\n  want %v / %v", c.Trigger, got, s.Overflow, want, c.Overflow)
		}
	}
	if len(g.Skills) != len(r.All()) {
		t.Fatalf("%d skills, TS loads %d", len(r.All()), len(g.Skills))
	}
	for i, s := range r.All() {
		if w := g.Skills[i]; w.Name != s.Name || w.Chars != s.Chars || w.Always != (s.When == nil) {
			t.Errorf("%s: chars %d always %v, TS %+v", s.Name, s.Chars, s.When == nil, w)
		}
	}
}

func TestEveryShippedSkillLoads(t *testing.T) {
	all := shipped(t).All()
	if len(all) < 14 {
		t.Fatalf("expected at least 14 skills, got %d", len(all))
	}
	for _, s := range all {
		if s.Chars > skills.SkillMaxChars {
			t.Errorf("%s is %d chars", s.Name, s.Chars)
		}
		if s.Description == "" || strings.Contains(s.Description, "\n") {
			t.Errorf("%s needs a one-line description", s.Name)
		}
		if s.Body == "" {
			t.Errorf("%s has an empty body", s.Name)
		}
	}
}

func TestEveryDeployedAlertRuleSelectsAPlaybook(t *testing.T) {
	r, g := shipped(t), loadGolden(t)
	if len(g.Coverage) < 30 {
		t.Fatalf("expected the whole rule set, got %d", len(g.Coverage))
	}
	for _, c := range g.Coverage {
		naked := true
		for _, s := range r.Select(c.Text).Selected {
			if s.When != nil {
				naked = false
			}
		}
		if naked {
			t.Errorf("%s (%s) would be investigated with no playbook", c.Alertname, c.Summary)
		}
	}
}
