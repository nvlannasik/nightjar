package main

import (
	"context"
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaultsLikeConfigTS(t *testing.T) {
	c := sqsConfig(envOf(nil))
	if c.Region != "ap-southeast-1" || c.RequestQueue != "llm-request.fifo" || c.ResponseQueue != "llm-response.fifo" ||
		c.DLQ != "llm-request-dlq.fifo" || c.GitOpsQueue != "gitops-request.fifo" || c.MaxConcurrency != 10 ||
		c.MaxMessages != 5 || c.MaxReceiveCount != 3 || c.PollWaitSeconds != 10 || c.VisibilityTimeoutSeconds != 300 ||
		c.GitHubAPIURL != "https://api.github.com" {
		t.Fatalf("%+v", c)
	}
	a := authOptions(envOf(nil), c)
	if a.AuthMode != "iam-anywhere" || a.CertPath != "/certs/tls.crt" || a.KeyPath != "/certs/tls.key" {
		t.Fatalf("%+v", a)
	}
}

func TestBootFailsBeforeSQS(t *testing.T) {
	err := run(context.Background(), envOf(map[string]string{"LLM_API_FORMAT": "nope", "LLM_BASE_URL": "x", "LLM_MODEL": "m"}))
	if err == nil || !strings.Contains(err.Error(), "LLM_API_FORMAT") {
		t.Fatal(err)
	}
	err = run(context.Background(), envOf(map[string]string{"LLM_BASE_URL": "x", "LLM_MODEL": "m", "AWS_TRUST_ANCHOR_ARN": "a",
		"AWS_ROLESANYWHERE_PROFILE_ARN": "p", "AWS_ROLE_ARN": "r", "CERT_PATH": "/nope/crt"}))
	if err == nil || err.Error() != "Certificate not found at /nope/crt" {
		t.Fatal(err)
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

func TestJaegerServiceNameStaysLLMWorker(t *testing.T) {
	if serviceName != "llm-worker" {
		t.Fatal(serviceName)
	}
}
