package topology

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
)

// marks hands out one distinct marker per field, so a marker found in the answer names the field it came from.
type marks struct{ by map[string]string } // marker -> field

func (m *marks) next(field string) string {
	k := fmt.Sprintf("ZQ%03dZQ", len(m.by))
	m.by[k] = field
	return k
}

// urlFields are the fields the page may show as host and path, never the user, password, query or fragment.
var urlFields = []string{"MCP.HTTPURL", "LLM.OpenAIBaseURL", "Spec.BaseURL"}

func (m *marks) url(field string) string {
	return "https://u" + m.next(field+"#user") + ":p" + m.next(field+"#password") + "@h" + m.next(field) + ".example/r" + m.next(field) +
		"?q" + m.next(field+"#query") + "#f" + m.next(field+"#fragment")
}

// fill gives every string in v, nested structs, slices and maps included, its own marker; bools are on and
// numbers are 3, so every branch of Build has something to render.
func (m *marks) fill(v reflect.Value, field string) {
	switch v.Kind() {
	case reflect.String:
		if slices.Contains(urlFields, field) {
			v.SetString(m.url(field))
		} else {
			v.SetString(m.next(field))
		}
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(3)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				m.fill(v.Field(i), strings.TrimPrefix(field+"."+v.Type().Field(i).Name, "."))
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := range 2 {
			m.fill(v.Index(i), field)
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		m.fill(k, field+"#key")
		m.fill(e, field)
		v.SetMapIndex(k, e)
	}
}

// allowed is the whole list of configuration that may reach the answer: each is named by what it is, and the
// test below fails when a field is emitted that is not here, and when one here is never emitted.
var allowed = []string{
	"Slack.AlertChannel", "LLM.Provider", "LLM.ClaudeModel", "LLM.OpenAIModel", "LLM.OpenAIBaseURL",
	"LLM.SQS.Region", "LLM.SQS.RequestQueue", "LLM.SQS.ResponseQueue", "Gitops.RequestQueue",
	"MCP.HTTPURL", "Memory.RedisHost", "Incidents.DB.Host", "Incidents.DB.Name", "Incidents.DB.SSLMode",
	"Spec.Name", "Spec.Kind", "Spec.Model", "Spec.BaseURL",
}

// seen builds the topology of cfg and returns the fields whose markers are in its JSON.
func seen(t *testing.T, m *marks, cfg config.Config, routes *llm.Registry) map[string]bool {
	t.Helper()
	js, err := json.Marshal(Build(cfg, routes, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	return found(m, string(js))
}

func found(m *marks, js string) map[string]bool {
	out := map[string]bool{}
	for k, f := range m.by {
		if strings.Contains(js, k) {
			out[f] = true
		}
	}
	return out
}

func TestTopologyNeverLeaks(t *testing.T) {
	m := &marks{by: map[string]string{}}
	var base config.Config
	m.fill(reflect.ValueOf(&base).Elem(), "")
	var spec llm.Spec
	m.fill(reflect.ValueOf(&spec).Elem(), "Spec")
	private := llm.Spec{Name: "pl", Kind: llm.KindPrivate, RequestQueue: spec.RequestQueue, APIKey: spec.APIKey}
	routes := &llm.Registry{Backends: []llm.Spec{spec, private}, Heavy: []string{spec.Name}, Light: []string{spec.Name, "x"}}

	all := map[string]bool{}
	// Each branch of Build: the provider (the marker itself is the unknown one), the transport, GitOps mode.
	for _, provider := range []string{"router", "claude", "openai-compatible", "private-llm", base.LLM.Provider} {
		for _, transport := range []string{"http", "stdio"} {
			for _, mode := range []string{"worker", "in-process"} {
				cfg := base
				cfg.LLM.Provider, cfg.MCP.Transport, cfg.Gitops.Mode, cfg.Memory.Backend = provider, transport, mode, "redis"
				var r *llm.Registry
				if provider == "router" {
					r = routes
				}
				for f := range seen(t, m, cfg, r) {
					all[f] = true
				}
			}
		}
	}

	var got []string
	for f := range all {
		got = append(got, f)
	}
	sort.Strings(got)
	want := slices.Clone(allowed)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		var extra, missing []string
		for _, f := range got {
			if !slices.Contains(want, f) {
				extra = append(extra, f)
			}
		}
		for _, f := range want {
			if !slices.Contains(got, f) {
				missing = append(missing, f)
			}
		}
		t.Fatalf("the answer carries fields outside the allowlist: %v\nallowlisted fields it never carries: %v", extra, missing)
	}
}

// The check bites: a topology that does carry a secret is found by the same scan.
func TestTheLeakScanFindsAPlantedSecret(t *testing.T) {
	m := &marks{by: map[string]string{}}
	var cfg config.Config
	m.fill(reflect.ValueOf(&cfg).Elem(), "")
	cfg.LLM.Provider = "claude"
	top := Build(cfg, nil, nil, nil)
	top.Inbound[0].Meta += " " + cfg.Slack.BotToken
	js, _ := json.Marshal(top)
	if !found(m, string(js))["Slack.BotToken"] {
		t.Fatal("a planted bot token was not found")
	}
}
