package loki

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/tools"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// agentLogResultMinChars is LOG_RESULT_MIN_CHARS (devops-ai-agent/src/agent/loop/log-gap.ts:34).
const agentLogResultMinChars = 200

// Expected wire forms are what the TypeScript explainEmptyLogs serialises (run through tsx).
const (
	wantPipeline = `{"streams":[],"noLogLines":true,"namespacesWithLogs":0,"verdict":"pipeline_silent","note":"Loki holds NO log lines from ANY namespace in this window — the log pipeline was not ingesting. This empty result is NOT evidence that the workload logged nothing. Read the container's own logs with k8s_get_pod_logs (previous: true for a restarted container), and say in the answer that Loki was unavailable as a source."}`
	wantNsSilent = `{"streams":[],"noLogLines":true,"namespacesWithLogs":2,"verdict":"namespace_silent","note":"Loki is receiving logs from 2 namespace(s) in this window, but none from ` + "`bench-b04`" + `. Either nothing there wrote to stdout/stderr, the namespace name is wrong, or its containers exited before the shipper picked up their log files — a crash-looping container that dies within seconds is the usual case. k8s_get_pod_logs reads the kubelet's copy directly (previous: true for a restarted container)."}`
	wantNoMatch  = `{"streams":[],"noLogLines":true,"namespacesWithLogs":2,"verdict":"no_match","note":"Loki is ingesting (including from ` + "`sample-apps`" + `), but nothing matched this query. That is a fact about the selector or the line filter, not proof the event never happened: drop the |= / |~ or level filter and widen the selector before concluding the logs are clean."}`
)

func wire(t *testing.T, v any) string {
	t.Helper()
	b, err := response.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEmptyLokiVerdicts(t *testing.T) {
	cases := []struct {
		name, query string
		have        []string
		want        string
	}{
		{"no namespace has logs at all → the pipeline, not the workload", `{namespace="bench-b04", app="payments"}`, nil, ""},
		{"Loki is ingesting, but not from the namespace asked about", `{namespace="bench-b04"} |~ "(?i)database_url"`, []string{"flux-system", "monitoring"}, wantNsSilent},
		{"the namespace has logs, the query just matched none of them", `{namespace="sample-apps"} |= "panic"`, []string{"sample-apps", "monitoring"}, wantNoMatch},
	}
	verdicts := []string{tools.VerdictPipelineSilent, tools.VerdictNamespaceSilent, tools.VerdictNoMatch}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := explainEmptyLogs(c.query, c.have)
			if r.Verdict != verdicts[i] {
				t.Fatalf("verdict %s", r.Verdict)
			}
			if c.want != "" && wire(t, r) != c.want {
				t.Errorf("got  %s\nwant %s", wire(t, r), c.want)
			}
		})
	}
	if got := wire(t, explainEmptyLogs(`{namespace="a"}`, nil)); got != wantPipeline {
		t.Errorf("got %s", got)
	}
	for _, want := range []string{"NOT evidence that the workload logged nothing", "k8s_get_pod_logs"} {
		if !strings.Contains(explainEmptyLogs("{}", nil).Note, want) {
			t.Errorf("pipeline note lacks %q", want)
		}
	}
	if n := explainEmptyLogs(cases[1].query, cases[1].have); n.NamespacesWithLogs != 2 || !strings.Contains(n.Note, "none from `bench-b04`") {
		t.Errorf("namespace_silent: %+v", n)
	}
	if n := explainEmptyLogs(cases[2].query, cases[2].have); !strings.Contains(n.Note, "including from `sample-apps`") || !strings.Contains(n.Note, "not proof the event never happened") {
		t.Errorf("no_match: %+v", n)
	}
}

// A regex matcher could cover several namespaces; calling one of them "silent" would be a guess.
func TestRegexNamespaceMatcherNeverProducesANamespaceVerdict(t *testing.T) {
	for _, q := range []string{`{namespace=~"bench-.*"}`, `{app="api"}`} {
		if v := explainEmptyLogs(q, []string{"monitoring"}).Verdict; v != tools.VerdictNoMatch {
			t.Errorf("%s: %s", q, v)
		}
	}
	if got := wire(t, explainEmptyLogs(`{app="api"}`, []string{"x"})); !strings.Contains(got, `"note":"Loki is ingesting, but nothing`) {
		t.Errorf("no namespace named: %s", got)
	}
}

func TestEmptyLokiAnswerCarriesMarker(t *testing.T) {
	for _, r := range []tools.LokiEmpty{
		explainEmptyLogs(`{namespace="a"}`, nil),
		explainEmptyLogs(`{namespace="a"}`, []string{"b"}),
		explainEmptyLogs(`{namespace="a"}`, []string{"a"}),
	} {
		w := wire(t, r)
		if !strings.Contains(w, `"noLogLines":true`) || !strings.HasPrefix(w, `{"streams":[],`) {
			t.Errorf("marker/streams missing: %s", w)
		}
		// Longer than the agent's threshold, so the marker, not the size, must be what it reads.
		if len(w) < agentLogResultMinChars {
			t.Errorf("%d chars < %d", len(w), agentLogResultMinChars)
		}
	}
}
