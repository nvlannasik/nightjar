package llm

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func maskOf(s string) string { return MaskText(s, map[string]string{}) }

func TestMaskTokensAreStable(t *testing.T) {
	rev := map[string]string{}
	s := MaskText("pod 10.42.2.152 called api.example-corp.cloud; owner ops@example-corp.cloud; role arn:aws:iam::123456789012:role/agent; aws account id: 210987654321", rev)
	for _, leak := range []string{"10.42.2.152", "example-corp.cloud", "ops@", "arn:aws", "123456789012", "210987654321"} {
		if strings.Contains(s, leak) {
			t.Errorf("%q leaks in %q", leak, s)
		}
	}
	for _, re := range []string{`ip-[0-9a-f]{6}`, `host-[0-9a-f]{6}`, `email-[0-9a-f]{6}`, `arn-[0-9a-f]{6}`, `aws account id: acct-[0-9a-f]{6}`} {
		if !regexp.MustCompile(re).MatchString(s) {
			t.Errorf("no %s in %q", re, s)
		}
	}
	if maskOf("10.42.2.152") != maskOf("10.42.2.152") {
		t.Error("same value must be the same token")
	}
}

func TestMaskLeavesWhatTheModelNeeds(t *testing.T) {
	for _, k := range []string{
		"app.kubernetes.io/name", "helm.toolkit.fluxcd.io/name", "k8s.io/client-go@v0.35.2", "helm.sh/chart", "cert-manager.io/cluster-issuer",
		"ghcr.io/x/storefront:1.4.2", "docker.io/library/nginx", "quay.io/jetstack/cert-manager-controller:v1.20.2",
		"orders-api.sample-apps.svc.cluster.local", "cr.fluentbit.io/fluent/fluent-bit:3.1", "values.yaml", "release.yaml", "index.ts", "nginx.conf",
		"http_server_requests_total", "memory 134217728000 bytes", "checkout-gateway-6b747db7c9-zwdcv", "v1.27.0",
		"dial tcp 127.0.0.1:5432: connect: connection refused", "listening on 0.0.0.0:8080", "127.0.1.1", "k3s.io/hostname",
		"node.k3s.io/instance-type", "flannel.alpha.coreos.com/public-ip", "wrangler.cattle.io/finalizer", "driver.longhorn.io",
	} {
		if got := maskOf(k); got != k {
			t.Errorf("%q became %q", k, got)
		}
	}
	if !regexp.MustCompile(`^pod ip-[0-9a-f]{6} and node ip-[0-9a-f]{6}$`).MatchString(maskOf("pod 10.42.2.224 and node 10.10.10.3")) {
		t.Error("the neighbours of the loopback exemption must still be masked")
	}
}

// TestMaskCorpusEqualsTS: testdata/mask_corpus.json is the TS maskText run over the prompts, the
// TS test fixtures, hand-invented edge cases (host lookbehind/lookahead, JS whitespace, non-ASCII)
// and invented pod listings. Text and token map must match byte for byte.
func TestMaskCorpusEqualsTS(t *testing.T) {
	raw, err := os.ReadFile("testdata/mask_corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus []struct {
		Input, Masked string
		Rev           map[string]string
	}
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus) < 200 {
		t.Fatalf("corpus has %d entries", len(corpus))
	}
	for i, c := range corpus {
		rev := map[string]string{}
		if got := MaskText(c.Input, rev); got != c.Masked {
			t.Errorf("#%d text differs\ninput: %q\n got: %q\nwant: %q", i, c.Input, got, c.Masked)
		}
		if !reflect.DeepEqual(rev, c.Rev) && !(len(rev) == 0 && len(c.Rev) == 0) {
			t.Errorf("#%d token map differs\n got: %v\nwant: %v", i, rev, c.Rev)
		}
	}
}

// echo answers with the first ip and host token it was sent, in text and in nested tool input.
type echo struct{ seen *[]wire.Message }

func (e echo) Chat(_ context.Context, msgs []wire.Message, _ []wire.ToolDefinition, _ string) (Response, error) {
	*e.seen = msgs
	b, _ := json.Marshal(msgs)
	ip := regexp.MustCompile(`ip-[0-9a-f]{6}`).FindString(string(b))
	host := regexp.MustCompile(`host-[0-9a-f]{6}`).FindString(string(b))
	return Response{Response: wire.Response{StopReason: "tool_use", Content: []wire.ContentBlock{
		{Type: "text", Text: "the pod at " + ip + " cannot reach " + host + " and ip-ffffff is unknown"},
		{Type: "thinking", Thinking: "keep " + ip, Signature: "sig-" + host},
		{Type: "tool_use", ID: "t1", Name: "k8s_list_pods", Input: map[string]any{
			"note": "check " + ip, "n": 3.0, "nested": map[string]any{"list": []any{map[string]any{"h": host}, "x " + ip, 7.0, true, nil}},
		}},
	}}}, nil
}

func history() []wire.Message {
	return []wire.Message{
		{Role: "user", Content: wire.Content{Text: "why is 10.42.2.152 failing?"}},
		{Role: "assistant", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "tool_use", ID: "t0", Name: "k8s_get", Input: map[string]any{"host": "api.example-corp.cloud", "l": []any{"10.42.2.152"}}}}}},
		{Role: "user", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "tool_result", ToolUseID: "t0", Content: "upstream api.example-corp.cloud refused 10.42.2.152"},
			{Type: "thinking", Thinking: "api.example-corp.cloud", Signature: "10.42.2.152", Data: "10.9.9.9"}}}},
	}
}

func TestMaskRestoresNestedToolInput(t *testing.T) {
	var seen []wire.Message
	h := history()
	before, _ := json.Marshal(h)
	out, err := Masking(echo{&seen}).Chat(context.Background(), h, nil, "system prompt stays as written: example.com")
	if err != nil {
		t.Fatal(err)
	}
	// only the thinking block (checked below) may hold a real value
	for i, m := range seen {
		for j, bl := range m.Content.Blocks {
			if bl.Type == "thinking" {
				continue
			}
			if raw, _ := json.Marshal(bl); strings.Contains(string(raw), "10.42.2.152") || strings.Contains(string(raw), "example-corp.cloud") {
				t.Errorf("message %d block %d crosses the wire in clear: %s", i, j, raw)
			}
		}
		if strings.Contains(m.Content.Text, "10.42.2.152") {
			t.Errorf("message %d text in clear", i)
		}
	}
	if got := out.Content[0].Text; got != "the pod at 10.42.2.152 cannot reach api.example-corp.cloud and ip-ffffff is unknown" {
		t.Errorf("text = %q", got)
	}
	in := out.Content[2].Input
	want := map[string]any{"note": "check 10.42.2.152", "n": 3.0, "nested": map[string]any{"list": []any{map[string]any{"h": "api.example-corp.cloud"}, "x 10.42.2.152", 7.0, true, nil}}}
	if !reflect.DeepEqual(in, want) {
		t.Errorf("input = %#v", in)
	}
	if th := out.Content[1]; !strings.HasPrefix(th.Thinking, "keep ip-") || !strings.HasPrefix(th.Signature, "sig-host-") {
		t.Errorf("thinking/signature must come back untouched: %+v", th)
	}
	if after, _ := json.Marshal(h); string(after) != string(before) {
		t.Error("the caller's history was mutated")
	}
	if h[1].Content.Blocks[0].Input["host"] != "api.example-corp.cloud" {
		t.Error("nested input map was mutated")
	}
	// thinking / signature / data ride out whole
	tb := seen[2].Content.Blocks[1]
	if tb.Thinking != "api.example-corp.cloud" || tb.Signature != "10.42.2.152" || tb.Data != "10.9.9.9" {
		t.Errorf("thinking block was changed: %+v", tb)
	}
}

func TestMaskLeavesSystemAndTools(t *testing.T) {
	var gotSys string
	var gotTools []wire.ToolDefinition
	inner := clientFunc(func(_ context.Context, _ []wire.Message, tools []wire.ToolDefinition, sys string) (Response, error) {
		gotSys, gotTools = sys, tools
		return Response{}, nil
	})
	tools := []wire.ToolDefinition{{Name: "t", Description: "see 10.1.1.1 example.com"}}
	_, _ = Masking(inner).Chat(context.Background(), nil, tools, "sys 10.1.1.1")
	if gotSys != "sys 10.1.1.1" || gotTools[0].Description != "see 10.1.1.1 example.com" {
		t.Errorf("system/tools were masked: %q %+v", gotSys, gotTools)
	}
}

type clientFunc func(context.Context, []wire.Message, []wire.ToolDefinition, string) (Response, error)

func (f clientFunc) Chat(ctx context.Context, m []wire.Message, t []wire.ToolDefinition, s string) (Response, error) {
	return f(ctx, m, t, s)
}
