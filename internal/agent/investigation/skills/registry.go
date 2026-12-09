package skills

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

const (
	// SkillMaxChars caps one skill file, in UTF-16 units like JS `.length`.
	SkillMaxChars = 8000
	// MaxMatchedSkills caps the failure-mode playbooks one selection may add.
	MaxMatchedSkills = 3
	triggerMaxChars  = 4000
)

var (
	requiredKeys = []string{"name", "description", "when"}
	nameRE       = regexp.MustCompile(`^[a-z0-9-]+$`)
	runModes     = []string{"alert", "investigation", "conversation"}
)

// Skill is one playbook.
type Skill struct {
	Name, Description string
	// When is the case-insensitive trigger; nil means always.
	When *regexp.Regexp
	// WhenSource is the pattern as written in the file ("always" included).
	WhenSource string
	Body       string
	// Chars is the size of the whole file, frontmatter included, in UTF-16 units.
	Chars int

	w *when
}

// IsShape reports a skill triggered by the MODE tag (`when: mode:...`): it describes the shape of an
// answer, never what evidence a fault needs, so a log tool named inside it must not arm a gate.
func (s *Skill) IsShape() bool { return s.When != nil && strings.HasPrefix(s.WhenSource, "mode:") }

// Matches is JS matchAll over text: every distinct-or-not match, in order. Always-skills match nothing.
func (s *Skill) Matches(text string) []string {
	if s.w == nil {
		return nil
	}
	return s.w.find(text)
}

// KeysOnMode reports a skill whose trigger matches one of the run-mode tags.
func (s *Skill) KeysOnMode() bool {
	return s.When != nil && slices.ContainsFunc(runModes, func(m string) bool { return len(s.Matches(ModeTag(m))) > 0 })
}

// ModeTag is the run-mode tag the loop puts at the head of the skill trigger.
func ModeTag(mode string) string { return "[mode:" + mode + "]" }

var modeTagRE = regexp.MustCompile(`^\[mode:[a-z]+\]`)

// Registry is the validated set of skills, in file-name order.
type Registry struct{ skills []*Skill }

// All returns every skill; the slice must not be modified.
func (r *Registry) All() []*Skill { return r.skills }

// Selection is the outcome of one selection.
type Selection struct {
	Selected []*Skill
	// Overflow names the skills that matched but lost to MaxMatchedSkills; the caller logs them.
	Overflow []string
}

func parseSkill(file, text string) (*Skill, error) {
	chars := jsstr.Len16(text)
	if chars > SkillMaxChars {
		return nil, fmt.Errorf("%s: %d chars exceeds SKILL_MAX_CHARS (%d)", file, chars, SkillMaxChars)
	}
	fm, err := ParseFrontmatter(text, file)
	if err != nil {
		return nil, err
	}
	for _, k := range requiredKeys {
		if fm.Keys[k] == "" {
			return nil, fmt.Errorf(`%s: missing required key "%s"`, file, k)
		}
	}
	// Unknown keys are an error: a typo'd key is a skill that silently does something else.
	for _, k := range fm.Order {
		if !slices.Contains(requiredKeys, k) {
			return nil, fmt.Errorf(`%s: unknown key "%s" (allowed: %s)`, file, k, strings.Join(requiredKeys, ", "))
		}
	}
	name := fm.Keys["name"]
	if !nameRE.MatchString(name) {
		return nil, fmt.Errorf(`%s: name "%s" must match %s`, file, name, nameRE)
	}
	if fm.Body == "" {
		return nil, fmt.Errorf("%s: body is empty", file)
	}
	s := &Skill{Name: name, Description: fm.Keys["description"], WhenSource: fm.Keys["when"], Body: fm.Body, Chars: chars}
	if s.WhenSource != "always" {
		w, err := translateWhen(s.WhenSource)
		if err != nil {
			return nil, fmt.Errorf("%s: when is not a valid regex — %v", file, err)
		}
		s.w, s.When = w, w.re
	}
	return s, nil
}

// Load reads and validates every *.md in fsys (the playbook directory itself). It fails on the first
// problem: a malformed skill must be a pod that refuses to start.
func Load(fsys fs.FS) (*Registry, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("skills directory could not be read — %v", err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".md") {
			files = append(files, e.Name())
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("skills directory holds no .md files — an agent with no skills has no RCA output format")
	}
	sort.Strings(files)
	r := &Registry{}
	seen := map[string]string{}
	for _, f := range files {
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, fmt.Errorf("skills directory could not be read — %v", err)
		}
		s, err := parseSkill(f, string(b))
		if err != nil {
			return nil, err
		}
		if prev, dup := seen[s.Name]; dup {
			return nil, fmt.Errorf(`duplicate skill name "%s" in %s and %s`, s.Name, prev, f)
		}
		seen[s.Name] = f
		r.skills = append(r.skills, s)
	}
	return r, nil
}
