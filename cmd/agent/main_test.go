package main

import (
	"bytes"
	"os"
	"strings"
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

// An argument the agent does not know is one line on stderr and exit 2, before anything is opened; no argument
// starts the agent, and `users` is still the users command.
func TestAnUnknownArgumentIsRefused(t *testing.T) {
	for _, a := range []string{"health", "--help", "-h", "-version", ""} {
		var out, errw bytes.Buffer
		code, done := command([]string{a}, &out, &errw)
		if code != 2 || !done || out.Len() != 0 || strings.Count(errw.String(), "\n") != 1 || !strings.Contains(errw.String(), "unknown argument") {
			t.Errorf("%q: exit %d done %v out %q err %q", a, code, done, out.String(), errw.String())
		}
	}
	var out, errw bytes.Buffer
	if code, done := command([]string{"users"}, &out, &errw); !done || code != 2 || !strings.Contains(errw.String(), usersUsage) {
		t.Errorf("users: %d %v %q", code, done, errw.String())
	}
	if code, done := command(nil, &out, &errw); done || code != 0 {
		t.Errorf("no argument must start the agent: %d %v", code, done)
	}
}
