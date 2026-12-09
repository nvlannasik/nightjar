package cluster

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
)

var names = []string{"dev", "stg"}

func TestMention(t *testing.T) {
	for _, c := range []struct {
		text, want string
		sw         bool
	}{
		{"cek pod di stg", "stg", false}, {"STG pods?", "stg", false},
		{"<@U123> kenapa orders-api restart di dev?", "dev", false},
		{"pindah ke dev, cek hal yang sama", "dev", true}, {"switch to stg", "stg", true},
		{"ganti ke cluster stg", "stg", true}, {"on dev", "dev", false}, {"SWITCH TO DEV", "dev", true},
		{"restart devops-ai-agent", "", false}, {"stg-backup job failed", "", false},
		{"the dev.annasik.cloud ingress", "", false}, {"bandingkan dev dan stg", "", false},
		{"switch to dev.annasik.cloud", "", false},
	} {
		got, sw, ok := ParseMention(c.text, names)
		if got != c.want || sw != c.sw || ok != (c.want != "") {
			t.Errorf("%q: %q %v %v", c.text, got, sw, ok)
		}
	}
	if _, _, ok := ParseMention("cek pod di stg", nil); ok {
		t.Fatal("no registry, no binding")
	}
}

func TestNote(t *testing.T) {
	reg, _ := NewRegistry(config.MCP{LocalCluster: "dev", SQSClusters: []config.SQSCluster{{Name: "stg", RequestQueue: "q.fifo"}}})
	b := Note(NoteState{Cluster: "stg", Reason: "bound"}, reg)
	want := "[Cluster: stg] Kubernetes tools read cluster stg. Every PromQL and LogQL selector must include cluster=\"stg\" — the central Prometheus and Loki hold every cluster (dev, stg), and node names repeat across them."
	if b != want {
		t.Fatal(b)
	}
	u := Note(NoteState{Reason: "unbound"}, reg)
	if u != "[Cluster: none] No cluster is bound to this thread, so there are no Kubernetes tools. Answer what metrics and logs can show, then ask which cluster this is about: dev, stg." {
		t.Fatal(u)
	}
	l := Note(NoteState{Reason: "unlabelled"}, reg)
	if !strings.Contains(l, "no `cluster` label") || !strings.Contains(l, "no Kubernetes") || !strings.HasPrefix(l, "[Cluster: unknown]") {
		t.Fatal(l)
	}
}

func TestVMNote(t *testing.T) {
	got := VMNote("vm1", []string{"nginx", "app"}, "host")
	want := "[Target: VM `vm1`] Not a Kubernetes workload: there are no Kubernetes tools in this investigation. Its metrics, logs and traces are in the central stack under `host=\"vm1\"`. The only action available is restarting one of its units: `nginx`, `app`."
	if got != want || !strings.HasSuffix(VMNote("v", nil, "h"), "units: none listed.") {
		t.Fatal(got)
	}
}

func TestAlertCluster(t *testing.T) {
	reg, _ := NewRegistry(config.MCP{LocalCluster: "dev", SQSClusters: []config.SQSCluster{{Name: "stg", RequestQueue: "q.fifo"}}})
	for _, c := range []struct {
		l    map[string]string
		want string
	}{{map[string]string{"cluster": "stg"}, "stg"}, {map[string]string{}, ""}, {map[string]string{"cluster": "prd"}, ""}} {
		if got, ok := AlertCluster(c.l, reg); got != c.want || !ok {
			t.Errorf("%v: %q %v", c.l, got, ok)
		}
	}
	single, _ := NewRegistry(config.MCP{})
	if _, ok := AlertCluster(map[string]string{"cluster": "stg"}, single); ok {
		t.Fatal("single-cluster mode: nothing to bind")
	}
}

func TestRepliesFollowLanguage(t *testing.T) {
	if !SpeaksIndonesian("pod mana yang restart?") || SpeaksIndonesian("unused resources on dev cluster") || SpeaksIndonesian("what current status?") {
		t.Fatal("detector")
	}
	en := []string{ReplyWhich(names, false), ReplyOther("stg", "dev", false), ReplySwitched("stg", "dev", false)}
	id := []string{ReplyWhich(names, true), ReplyOther("stg", "dev", true), ReplySwitched("stg", "dev", true)}
	for _, r := range en {
		if SpeaksIndonesian(r) {
			t.Errorf("Indonesian word in English reply: %s", r)
		}
	}
	for _, r := range id {
		if !SpeaksIndonesian(r) {
			t.Errorf("English reply for Indonesian: %s", r)
		}
	}
	if en[0] != "☸ I watch more than one cluster: `dev`, `stg`. Which one is this about? Reply with its name (e.g. \"on dev\") and I'll answer your question there." {
		t.Fatal(en[0])
	}
	if id[2] != "🔀 Thread ini sekarang memakai cluster dev. Jawaban sebelumnya tentang stg." || en[1] != "☸ This thread is about `stg`. To look at `dev`, say \"switch to dev\" here (earlier answers stay about stg), or ask in a new thread." {
		t.Fatal(id[2], en[1])
	}
	if !strings.HasPrefix(id[1], "☸ Thread ini tentang `stg`. Untuk melihat `dev`, bilang \"pindah ke dev\"") {
		t.Fatal(id[1])
	}
}

// Expected values from the TS parseClusterMention: JS \s is Unicode (NBSP, em space, ideographic
// space, VT) but not NEL.
func TestMentionUnicodeSpaces(t *testing.T) {
	for _, c := range []struct {
		text, want string
		sw         bool
	}{
		{"pindah ke stg", "stg", true}, {"switch to dev", "dev", true},
		{"ganti ke　cluster stg", "stg", true}, {"switch to\u000bdev", "dev", true},
		{"move to\u0085stg", "stg", false},
	} {
		got, sw, _ := ParseMention(c.text, names)
		if got != c.want || sw != c.sw {
			t.Errorf("%q: %q %v", c.text, got, sw)
		}
	}
}
