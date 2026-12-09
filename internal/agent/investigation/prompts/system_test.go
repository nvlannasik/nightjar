package prompts

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	shipped "github.com/nvlannasik/nightjar/prompts"
)

type golden struct {
	Delegation string
	Times      []struct {
		Ms   int64
		Text string
	}
	Markers []struct {
		Text  string
		Alert *struct {
			Alertname string
			Namespace *string
		}
		Out string
	}
}

func loadGolden(t *testing.T) golden {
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

const core = "# core prompt\n\n## Scope of Work\nstay in the cluster."

// OFF is what ON is measured against, so it has to be the file and nothing else.
func TestWithTheFlagOffThePromptIsTheFileByteForByte(t *testing.T) {
	if got := Compose(core, false); got != core {
		t.Fatalf("%q", got)
	}
}

func TestWithTheFlagOnTheSectionIsAppended(t *testing.T) {
	got := Compose(core, true)
	if !strings.HasPrefix(got, core) || got != core+DelegationSection {
		t.Fatal("the core prompt was rewritten to make room")
	}
}

func TestDelegationSectionIsVerbatimTS(t *testing.T) {
	if DelegationSection != loadGolden(t).Delegation {
		t.Fatal("DELEGATION_SECTION drifted from the TS text")
	}
}

func TestSectionDefersToTheToolListNotTheFlag(t *testing.T) {
	for _, re := range []string{`not in your tool list`, `investigate everything yourself`, `two or more genuinely different candidate causes`, `Do NOT delegate to fetch one piece of data`, `SAME turn`, `names no\s+tool is unverified`} {
		if !regexp.MustCompile(re).MatchString(DelegationSection) {
			t.Errorf("missing %s", re)
		}
	}
}

func TestStaticIsTheTrimmedFileWithAndWithoutDelegation(t *testing.T) {
	file := strings.TrimFunc(shipped.System(), func(r rune) bool { return r == ' ' || r == '\n' || r == '\t' || r == '\r' })
	if Static(false) != file || Static(true) != file+DelegationSection {
		t.Fatal("Static drifted from system.md")
	}
}

func TestSystemPromptConstantAcrossSkills(t *testing.T) {
	// Skills ride in the first user message: nothing a skill set does may change the system prompt.
	a := Static(false)
	_ = shipped.Skills()
	if Static(false) != a || strings.Contains(a, "Terminated: OOMKilled (exit 137)") {
		t.Fatal("the system prompt varies or carries a skill body")
	}
}

func TestTimeContextMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Times {
		if got := TimeContext(time.UnixMilli(c.Ms)); got != c.Text {
			t.Errorf("%d:\n%s\nwant\n%s", c.Ms, got, c.Text)
		}
	}
}

func TestMentionMarkerMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Markers {
		var a *ThreadAlert
		if c.Alert != nil {
			a = &ThreadAlert{Alertname: c.Alert.Alertname}
			if c.Alert.Namespace != nil {
				a.Namespace = *c.Alert.Namespace
			}
		}
		if got := MentionMarker(c.Text, a); got != c.Out {
			t.Errorf("%q: %q want %q", c.Text, got, c.Out)
		}
	}
}

const question = "cara tau penyebab spike nya"

func TestMarkerRulesRideEveryMention(t *testing.T) {
	for _, a := range []*ThreadAlert{nil, {Alertname: "HighLatency", Namespace: "sample-apps"}} {
		m := MentionMarker(question, a)
		for _, s := range []string{"conversation mode by default", "Do NOT use the RCA incident format", "Scope of Work"} {
			if !strings.Contains(m, s) {
				t.Errorf("missing %q", s)
			}
		}
		if !strings.HasSuffix(m, "]\n"+question) {
			t.Error("the user's text must follow the marker verbatim")
		}
	}
}

func TestMarkerAlertThreadRestatesSubjectAndAllowsLeavingAgainstEvidence(t *testing.T) {
	m := MentionMarker(question, &ThreadAlert{Alertname: "HighLatency", Namespace: "sample-apps"})
	if !strings.Contains(m, "HighLatency incident in namespace `sample-apps`") || !strings.Contains(m, "allowed only when a tool result you have already read points there") {
		t.Fatal(m)
	}
	if regexp.MustCompile(`(?i)never|forbidden|do not look`).MatchString(m) {
		t.Error("the anchor must not forbid")
	}
}

func TestMarkerNoNamespaceAndNoAlert(t *testing.T) {
	m := MentionMarker(question, &ThreadAlert{Alertname: "TargetDown"})
	if !strings.Contains(m, "TargetDown incident; keep that the subject") || strings.Contains(m, "namespace ``") {
		t.Fatal(m)
	}
	if m := MentionMarker(question, nil); strings.Contains(m, "incident;") || strings.Contains(m, "keep that the subject") {
		t.Fatal("an alert clause on a thread that was never an alert")
	}
}
