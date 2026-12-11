package proposal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
)

// Goldens are produced by running the TS proposal.ts (scratch generator, not committed). Every
// section asserts its exact case count and compares raw strings or any-decoded JSON.
type golden struct {
	Parse []struct {
		In  string
		Out any
	}
	System  string
	Actions []string
	Prompt  []struct {
		Labels map[string]string
		Rca    string
		Out    string
		Split  bool
	}
	AlertCtx []struct {
		Timeline, Memory, Rca, Out string
		Split                      bool
	}
	Worth []struct {
		U, R    string
		Rca     bool
		P, O    string
		Propose bool
		Reason  string
		ByUser  bool
		Explain string
	}
	Retry []struct {
		Raw      string
		Declared *string
		Notice   string
	}
	Refusal []struct {
		Summary, Gate, Reason, Out string
	}
	WithRetry []struct {
		Name           string
		Labels         map[string]string
		Rca            string
		Answers        []string
		Refuse         *[]*Refusal
		Prompts        []string
		RefusedActions []string
		Proposal       any
		Raw            string
		Refused        *string
		Threw          bool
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

// asAny is the TS proposal object as the generator serialised it, built field by field (not through
// struct tags) so the comparison sees exactly what was set.
func asAny(p *gates.Proposal) any {
	if p == nil {
		return nil
	}
	m := map[string]any{"action": p.Action, "namespace": p.Namespace, "name": p.Name, "reason": p.Reason, "toolParams": p.ToolParams, "summary": p.Summary}
	if p.Quarantine {
		m["quarantine"] = true
	}
	// Round-trip so ToolParams compare as decoded JSON on both sides.
	b, _ := json.Marshal(m)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func wantCount(t *testing.T, what string, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: %d cases, want exactly %d", what, got, want)
	}
}

func TestGoldenParse(t *testing.T) {
	g := loadGolden(t)
	wantCount(t, "parse", len(g.Parse), 709)
	for i, c := range g.Parse {
		if got := asAny(Parse(c.In)); !reflect.DeepEqual(got, c.Out) {
			t.Fatalf("parse #%d %q\n got %v\nwant %v", i, c.In, got, c.Out)
		}
	}
}

func TestGoldenSystemAndActions(t *testing.T) {
	g := loadGolden(t)
	if System != g.System {
		t.Fatalf("System\n got %q\nwant %q", System, g.System)
	}
	if !reflect.DeepEqual(ProposableActions, g.Actions) {
		t.Fatalf("actions %v want %v", ProposableActions, g.Actions)
	}
}

// A JS slice can cut a surrogate pair in two; the generator strips the lone half from the TS output
// (Split), and the Go cut drops the whole pair, so the two meet there.
func TestGoldenBuildPrompt(t *testing.T) {
	g := loadGolden(t)
	wantCount(t, "prompt", len(g.Prompt), 70)
	for i, c := range g.Prompt {
		if got := BuildPrompt(c.Labels, c.Rca); got != c.Out {
			t.Fatalf("prompt #%d (split=%v) differs\n got %q\nwant %q", i, c.Split, got, c.Out)
		}
	}
}

func TestGoldenAlertContext(t *testing.T) {
	g := loadGolden(t)
	wantCount(t, "alertCtx", len(g.AlertCtx), 210)
	for i, c := range g.AlertCtx {
		if got := AlertContext(c.Timeline, CapMemory(c.Memory), c.Rca); got != c.Out {
			t.Fatalf("alertCtx #%d (split=%v) differs\n got %q\nwant %q", i, c.Split, got, c.Out)
		}
	}
}

func TestGoldenWorthAndExplain(t *testing.T) {
	g := loadGolden(t)
	wantCount(t, "worth", len(g.Worth), 5893)
	propose := 0
	for i, c := range g.Worth {
		got := WorthProposing(c.U, c.R, c.Rca, c.P, c.O)
		if got.Propose != c.Propose || got.Reason != c.Reason || got.ByUser != c.ByUser {
			t.Fatalf("worth #%d u=%q r=%q p=%q o=%q\n got %+v\nwant %v %q %v", i, c.U, c.R, c.P, c.O, got, c.Propose, c.Reason, c.ByUser)
		}
		if got := ExplainGate(c.U, c.R, c.P, c.O); got != c.Explain {
			t.Fatalf("explain #%d\n got %q\nwant %q", i, got, c.Explain)
		}
		if c.Propose {
			propose++
		}
	}
	if propose == 0 || propose == len(g.Worth) {
		t.Fatalf("degenerate golden: %d of %d propose", propose, len(g.Worth))
	}
}

func TestGoldenRetryNoticeAndDeclared(t *testing.T) {
	g := loadGolden(t)
	wantCount(t, "retry", len(g.Retry), 27)
	for i, c := range g.Retry {
		want := ""
		if c.Declared != nil {
			want = *c.Declared
		}
		if got := DeclaredAction(c.Raw); got != want {
			t.Fatalf("declared #%d %q: got %q want %q", i, c.Raw, got, want)
		}
		if got := RetryNotice(c.Raw); got != c.Notice {
			t.Fatalf("notice #%d\n got %q\nwant %q", i, got, c.Notice)
		}
	}
}

func TestGoldenRefusalNotice(t *testing.T) {
	g := loadGolden(t)
	wantCount(t, "refusal", len(g.Refusal), 24)
	byTitle := map[string]bool{}
	for i, c := range g.Refusal {
		byTitle[c.Summary] = true
		got := RefusalNotice(gates.Proposal{Summary: c.Summary}, Refusal{Gate: c.Gate, Reason: c.Reason})
		if got != c.Out {
			t.Fatalf("refusal #%d\n got %q\nwant %q", i, got, c.Out)
		}
	}
	wantCount(t, "distinct summaries", len(byTitle), 6)
}

func TestGoldenWithRetry(t *testing.T) {
	g := loadGolden(t)
	wantCount(t, "withRetry", len(g.WithRetry), 20)
	for _, c := range g.WithRetry {
		t.Run(c.Name, func(t *testing.T) {
			var prompts, refusedActions []string
			ask := func(_ context.Context, prompt string) (string, error) {
				prompts = append(prompts, prompt)
				if len(prompts) > len(c.Answers) || c.Answers[len(prompts)-1] == "THROW" {
					return "", errors.New("ask")
				}
				return c.Answers[len(prompts)-1], nil
			}
			var refuse func(context.Context, gates.Proposal) *Refusal
			if c.Refuse != nil {
				list, n := *c.Refuse, 0
				refuse = func(_ context.Context, p gates.Proposal) *Refusal {
					refusedActions = append(refusedActions, p.Action)
					n++
					if n > len(list) {
						return nil
					}
					return list[n-1]
				}
			}
			p, raw, refused, err := WithRetry(context.Background(), c.Labels, c.Rca, ask, refuse)
			if (err != nil) != c.Threw {
				t.Fatalf("err = %v, threw = %v", err, c.Threw)
			}
			if c.Threw {
				if !reflect.DeepEqual(prompts, c.Prompts) {
					t.Fatalf("prompts before the throw differ")
				}
				return
			}
			want := ""
			if c.Refused != nil {
				want = *c.Refused
			}
			if raw != c.Raw || refused != want || !reflect.DeepEqual(asAny(p), c.Proposal) {
				t.Fatalf("result differs\n raw %q\nwant %q\n refused %q want %q\n p %v want %v", raw, c.Raw, refused, want, asAny(p), c.Proposal)
			}
			if !reflect.DeepEqual(prompts, c.Prompts) || !reflect.DeepEqual(nilIfEmpty(refusedActions), nilIfEmpty(c.RefusedActions)) {
				t.Fatalf("prompts or refuse calls differ: %d prompts want %d, refused %v want %v", len(prompts), len(c.Prompts), refusedActions, c.RefusedActions)
			}
			if len(prompts) > 3 {
				t.Fatalf("%d asks", len(prompts))
			}
		})
	}
	if !strings.Contains(g.WithRetry[0].Prompts[0], "Alert labels: {}") {
		t.Fatal("golden prompt shape changed")
	}
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}
