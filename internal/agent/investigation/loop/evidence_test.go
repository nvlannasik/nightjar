package loop

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func stamped(at int64) []wire.Message {
	return []wire.Message{
		{Role: "user", Content: wire.Content{Text: "what is broken?"}},
		{Role: "assistant", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "tool_use", ID: "1", Name: "k8s_cluster_health"}}}},
		{Role: "user", Content: wire.Content{Blocks: []wire.ContentBlock{
			{Type: "tool_result", ToolUseID: "1", Content: "59 pods, 14 namespaces, all ready"},
			{Type: "text", Text: EvidenceStamp(time.UnixMilli(at))},
		}}},
	}
}

func TestEvidenceStampMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Stamp {
		if got := EvidenceStamp(time.UnixMilli(c.Ms)); got != c.Stamp {
			t.Errorf("%d: %q", c.Ms, got)
		}
	}
}

func TestStaleEvidenceNoticeMatchesTS(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Stale {
		var h []wire.Message
		for _, s := range c.Stamps {
			h = append(h, stamped(s)...)
		}
		if got := StaleEvidenceNotice(h, time.UnixMilli(c.Now)); got != c.Notice {
			t.Errorf("%v: got %q want %q", c.Stamps, got, c.Notice)
		}
	}
	p := g.StalePlain
	h := []wire.Message{{Role: "user", Content: wire.Content{Text: EvidenceStamp(time.UnixMilli(c0(p.Now-7*60000))) + " tail"}}, {Role: "assistant", Content: wire.Content{Text: "hi"}}}
	if got := StaleEvidenceNotice(h, time.UnixMilli(p.Now)); got != p.Notice || got == "" {
		t.Errorf("plain-string history: %q", got)
	}
}

func c0(v int64) int64 { return v }

func TestStaleEvidenceNoticeReads(t *testing.T) {
	now := time.UnixMilli(1790962747342)
	min := int64(60000)
	if StaleEvidenceNotice(nil, now) != "" || StaleEvidenceNotice([]wire.Message{{Role: "user", Content: wire.Content{Text: "hello"}}}, now) != "" {
		t.Error("a thread with no stamp gets no notice")
	}
	if StaleEvidenceNotice(stamped(now.UnixMilli()-min), now) != "" {
		t.Error("a minute old is current")
	}
	n := StaleEvidenceNotice(stamped(now.UnixMilli()-30*min), now)
	for _, want := range []string{"read 30 minutes ago", "AS IT WAS THEN", "saat ini"} {
		if !strings.Contains(n, want) {
			t.Errorf("notice lacks %q", want)
		}
	}
	h := append(stamped(now.UnixMilli()-50*min), stamped(now.UnixMilli()-10*min)...)
	if !strings.Contains(StaleEvidenceNotice(h, now), "read 10 minutes ago") {
		t.Error("the freshest stamp wins")
	}
}

func TestEvidenceTextsReadsToolResultsAndSkipsTheRest(t *testing.T) {
	got := EvidenceTexts([]wire.ContentBlock{
		{Type: "tool_result", ToolUseID: "1", Content: "Error: ImagePullBackOff"},
		{Type: "tool_result", ToolUseID: "2", Content: "    "},
		{Type: "text", Text: "tool budget exhausted"},
		{Type: "tool_use", ID: "3", Name: "k8s_list_pods"},
		{Type: "text", Text: EvidenceStamp(time.Now())}, // bookkeeping, never evidence
	})
	if want := []string{"Error: ImagePullBackOff", "tool budget exhausted"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	if got := EvidenceTexts(nil); got == nil || len(got) != 0 {
		t.Errorf("an empty round is an empty slice, not %v", got)
	}
}

func TestExtractTextJoinsTextBlocks(t *testing.T) {
	got := ExtractText([]wire.ContentBlock{{Type: "text", Text: " a"}, {Type: "tool_use", Name: "x"}, {Type: "text", Text: "b \n"}, {Type: "text"}})
	if got != "a\nb" {
		t.Errorf("%q", got)
	}
}

func TestReportProgress(t *testing.T) {
	var swallowed []any
	onErr := func(r any) { swallowed = append(swallowed, r) }
	var rounds []int
	var names []string
	rec := func(r int, tools []string) { rounds, names = append(rounds, r), tools }
	// the round is the one about to run: toolRounds counts COMPLETED rounds
	ReportProgress(rec, 0, []string{"k8s_list_pods"}, onErr)
	ReportProgress(rec, 2, []string{"k8s_get_pod_logs", "k8s_get_pod_logs", "prometheus_query", ""}, onErr)
	if !reflect.DeepEqual(rounds, []int{1, 3}) || !reflect.DeepEqual(names, []string{"k8s_get_pod_logs", "prometheus_query"}) {
		t.Errorf("%v %v", rounds, names)
	}
	ReportProgress(rec, 1, nil, onErr) // a round every call of which was refused still reports
	if rounds[2] != 2 || names == nil || len(names) != 0 {
		t.Errorf("%v %#v", rounds, names)
	}
	// a callback that panics is swallowed: a Slack outage must not end an investigation
	boom := errors.New("slack rate limited")
	ReportProgress(func(int, []string) { panic(boom) }, 1, []string{"x"}, onErr)
	if len(swallowed) != 1 || swallowed[0] != boom {
		t.Errorf("%v", swallowed)
	}
	ReportProgress(nil, 1, []string{"x"}, onErr)
	if len(swallowed) != 1 {
		t.Error("no callback means no work")
	}
}
