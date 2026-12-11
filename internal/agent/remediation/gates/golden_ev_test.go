package gates

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// testdata/golden_evidence.json is what the TS replace-guard and evidence-refusals answered for the
// same inputs (a scratch tsx generator, never committed). Proposals and refusal texts are pooled and
// referenced by index; Out -1 is TS null. Every section asserts its exact case count and compares
// the raw string.
type evCase struct {
	PS, M, C, O, L, U, P, Pi, Out int
	Action                        string
	Params                        map[string]any
	Empty                         bool
	Pods                          []PodState
}

type evGolden struct {
	BigSets, SmallSets [][]PodState
	OddPods            [][]PodState
	Props              []Proposal
	Texts              []string
	Mentions, Claims   []string
	RbacObs            []string
	RbacParams         []map[string]any
	QuarObs, OrphObs   []*string
	UgObs              []*string
	UgLabels           []map[string]string
	ResObs, ScObs      []*string
	ImgObs             []*string
	Users              []string
	Offers             []*string
	Hists              [][]wire.Message
	Lts                []struct {
		H []wire.Message
		T string
	}
	ReplacementActions                                            []string
	Replace, ReplaceOdd, Healthy, Probe, Rbac                     []evCase
	Quarantine, Orphan, Ungrounded, Resource, Offer, Scale, Image []evCase
	Parse                                                         []struct {
		Raw string
		Out []PodState
	}
	Mentioned []struct {
		H   int
		Out string
	}
	Backup []struct {
		Raw string
		Out map[string]any
	}
	TargetKey []struct {
		A, N, Nm string
		C        *string
		Out      string
	}
	LastTool []struct {
		I   int
		Out *string
	}
}

var evGold = func() evGolden {
	b, err := os.ReadFile("testdata/golden_evidence.json")
	if err != nil {
		panic(err)
	}
	var g evGolden
	if err := json.Unmarshal(b, &g); err != nil {
		panic(err)
	}
	return g
}()

func (g evGolden) text(i int) string {
	if i < 0 {
		return ""
	}
	return g.Texts[i]
}

func derefOr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestGoldenPods(t *testing.T) {
	g := evGold
	count(t, "parse", len(g.Parse), 30)
	for i, c := range g.Parse {
		got := ParsePods(c.Raw)
		if len(got) != len(c.Out) || (len(got) > 0 && !reflect.DeepEqual(got, c.Out)) {
			t.Fatalf("parse #%d %q: got %+v want %+v", i, c.Raw, got, c.Out)
		}
	}
	count(t, "replace", len(g.Replace), 5202)
	for i, c := range g.Replace {
		var pods []PodState
		if !c.Empty {
			pods = g.BigSets[c.PS]
		}
		if got := ReplacementRefusal(c.Action, c.Params, pods); got != g.text(c.Out) {
			t.Fatalf("replace #%d %s %v %+v:\n got %q\nwant %q", i, c.Action, c.Params, pods, got, g.text(c.Out))
		}
	}
	count(t, "replaceOdd", len(g.ReplaceOdd), 4)
	for i, c := range g.ReplaceOdd {
		pods := c.Pods
		if pods == nil {
			pods = g.OddPods[0]
		}
		if got := ReplacementRefusal(c.Action, c.Params, pods); got != g.text(c.Out) {
			t.Fatalf("replaceOdd #%d:\n got %q\nwant %q", i, got, g.text(c.Out))
		}
	}
	if !reflect.DeepEqual(ReplacementActions, g.ReplacementActions) {
		t.Fatalf("ReplacementActions %v want %v", ReplacementActions, g.ReplacementActions)
	}
}

func TestGoldenHealthyAndProbe(t *testing.T) {
	g := evGold
	count(t, "mentions", len(g.Mentions), 35)
	count(t, "healthy", len(g.Healthy), 5949)
	for i, c := range g.Healthy {
		if got := HealthyTargetRefusal(c.Action, c.Params, g.SmallSets[c.PS], g.Mentions[c.M]); got != g.text(c.Out) {
			t.Fatalf("healthy #%d %s %v %+v %q:\n got %q\nwant %q", i, c.Action, c.Params, g.SmallSets[c.PS], g.Mentions[c.M], got, g.text(c.Out))
		}
	}
	count(t, "claims", len(g.Claims), 41)
	count(t, "probe", len(g.Probe), 4055)
	for i, c := range g.Probe {
		if got := PassingProbeRefusal(c.Action, c.Params, g.SmallSets[c.PS], g.Claims[c.C]); got != g.text(c.Out) {
			t.Fatalf("probe #%d %s %v %+v %q:\n got %q\nwant %q", i, c.Action, c.Params, g.SmallSets[c.PS], g.Claims[c.C], got, g.text(c.Out))
		}
	}
}

func TestGoldenRBAC(t *testing.T) {
	g := evGold
	count(t, "rbac", len(g.Rbac), 666)
	for i, c := range g.Rbac {
		obs := ""
		if c.O >= 0 {
			obs = g.RbacObs[c.O]
		}
		if got := RBACRestartRefusal(c.Action, g.RbacParams[c.Pi], obs); got != g.text(c.Out) {
			t.Fatalf("rbac #%d %s %v %q:\n got %q\nwant %q", i, c.Action, g.RbacParams[c.Pi], obs, got, g.text(c.Out))
		}
	}
}

func TestGoldenGrounding(t *testing.T) {
	g := evGold
	count(t, "quarantine", len(g.Quarantine), 4256)
	for i, c := range g.Quarantine {
		if got := QuarantineRefusal(g.Props[c.P], g.QuarObs[c.O]); got != g.text(c.Out) {
			t.Fatalf("quarantine #%d %+v %v:\n got %q\nwant %q", i, g.Props[c.P], g.QuarObs[c.O], got, g.text(c.Out))
		}
	}
	count(t, "orphan", len(g.Orphan), 1456)
	for i, c := range g.Orphan {
		if got := OrphanDeleteRefusal(g.Props[c.P], g.OrphObs[c.O]); got != g.text(c.Out) {
			t.Fatalf("orphan #%d %+v %v:\n got %q\nwant %q", i, g.Props[c.P], g.OrphObs[c.O], got, g.text(c.Out))
		}
	}
	count(t, "ungrounded", len(g.Ungrounded), 10074)
	for i, c := range g.Ungrounded {
		var labels map[string]string
		if c.L >= 0 {
			labels = g.UgLabels[c.L]
		}
		if got := UngroundedTargetRefusal(g.Props[c.P], g.UgObs[c.O], labels); got != g.text(c.Out) {
			t.Fatalf("ungrounded #%d %+v %v %v:\n got %q\nwant %q", i, g.Props[c.P], g.UgObs[c.O], labels, got, g.text(c.Out))
		}
	}
	count(t, "offer", len(g.Offer), 442)
	for i, c := range g.Offer {
		if got := OfferMismatchRefusal(g.Props[c.P], derefOr(g.Offers[c.O])); got != g.text(c.Out) {
			t.Fatalf("offer #%d %+v %v:\n got %q\nwant %q", i, g.Props[c.P], g.Offers[c.O], got, g.text(c.Out))
		}
	}
}

func TestGoldenFaultScaleImage(t *testing.T) {
	g := evGold
	count(t, "resource", len(g.Resource), 2429)
	for i, c := range g.Resource {
		if got := ResourceFaultRefusal(g.Props[c.P], g.ResObs[c.O]); got != g.text(c.Out) {
			t.Fatalf("resource #%d %+v %v:\n got %q\nwant %q", i, g.Props[c.P], g.ResObs[c.O], got, g.text(c.Out))
		}
	}
	count(t, "scale", len(g.Scale), 1755)
	for i, c := range g.Scale {
		if got := ScaleOutRefusal(g.Props[c.P], g.ScObs[c.O]); got != g.text(c.Out) {
			t.Fatalf("scale #%d %+v %v:\n got %q\nwant %q", i, g.Props[c.P], g.ScObs[c.O], got, g.text(c.Out))
		}
	}
	count(t, "image", len(g.Image), 6973)
	for i, c := range g.Image {
		if got := UnseenImageRefusal(g.Props[c.P], g.ImgObs[c.O], g.Users[c.U]); got != g.text(c.Out) {
			t.Fatalf("image #%d %+v %v %q:\n got %q\nwant %q", i, g.Props[c.P], g.ImgObs[c.O], g.Users[c.U], got, g.text(c.Out))
		}
	}
}

func TestGoldenHelpers(t *testing.T) {
	g := evGold
	count(t, "mentioned", len(g.Mentioned), 17)
	for i, c := range g.Mentioned {
		if got := MentionedText(g.Hists[c.H]); got != c.Out {
			t.Fatalf("mentioned #%d:\n got %q\nwant %q", i, got, c.Out)
		}
	}
	count(t, "backup", len(g.Backup), 26)
	for i, c := range g.Backup {
		got, ok := BackupFrom(c.Raw)
		if ok != (c.Out != nil) || (ok && !reflect.DeepEqual(got, c.Out)) {
			t.Fatalf("backup #%d %q: got (%v,%v) want %v", i, c.Raw, got, ok, c.Out)
		}
	}
	count(t, "targetKey", len(g.TargetKey), 14)
	for i, c := range g.TargetKey {
		if got := TargetKey(c.A, c.N, c.Nm, derefOr(c.C)); got != c.Out {
			t.Fatalf("targetKey #%d: got %q want %q", i, got, c.Out)
		}
	}
	count(t, "lastTool", len(g.LastTool), 14)
	for i, c := range g.LastTool {
		lt := g.Lts[c.I]
		if got := LastToolResult(lt.H, lt.T); got != derefOr(c.Out) {
			t.Fatalf("lastTool #%d: got %q want %v", i, got, c.Out)
		}
	}
}
