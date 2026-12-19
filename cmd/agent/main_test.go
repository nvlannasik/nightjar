package main

import (
	"os"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// A boot refusal (here TS's Bolt refusing without a bot token) is exit 1, before any signal is awaited.
func TestBootRefusalExitsOne(t *testing.T) {
	t.Setenv("SLACK_BOT_TOKEN", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	if code := run(make(chan os.Signal)); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
}

func TestLogLevelLikeTS(t *testing.T) {
	for _, c := range []struct {
		m    map[string]string
		want string
	}{
		{nil, "debug"}, {map[string]string{"NODE_ENV": "prod"}, "info"}, {map[string]string{"NODE_ENV": "production"}, "debug"},
		{map[string]string{"NODE_ENV": "prod", "LOG_LEVEL": "warn"}, "warn"},
	} {
		if got := logLevel(envOf(c.m)); got != c.want {
			t.Errorf("%v: %s", c.m, got)
		}
	}
}

func TestJaegerServiceNameStaysTheTSAgents(t *testing.T) {
	if serviceName != "devops-ai-agent" {
		t.Fatal(serviceName)
	}
}
