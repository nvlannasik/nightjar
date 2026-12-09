package skills_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
)

// section is prompt[from:] cut at the next "\n### ", as the TS tests slice it.
func section(t *testing.T, prompt, heading string) string {
	t.Helper()
	i := strings.Index(prompt, heading)
	if i < 0 {
		t.Fatalf("%s is gone", heading)
	}
	rest := prompt[i:]
	if j := strings.Index(rest[1:], "\n### "); j >= 0 {
		rest = rest[:j+1]
	}
	return rest
}

func fenced(s string) string {
	return strings.Join(regexp.MustCompile("(?s)```.*?```").FindAllString(s, -1), "\n")
}

var streamLabels = []string{"namespace", "app", "pod", "container", "job", "stream"}

func TestLokiPatternsOnlySelectOnLabelsFluentbitSets(t *testing.T) {
	prompt := prompts.Static(false)
	if !strings.Contains(prompt, "`namespace`, `app`, `pod`, `container`, `job`, `stream`") {
		t.Fatal("the stream label list must stay stated in the prompt")
	}
	queries := fenced(section(t, prompt, "### Loki"))
	selectors := regexp.MustCompile(`\{[^{}\n]*\}`).FindAllString(queries, -1)
	if len(selectors) == 0 {
		t.Fatal("no stream selectors found")
	}
	key := regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_./-]*)\s*=~?\s*"`)
	for _, sel := range selectors {
		for _, m := range key.FindAllStringSubmatch(sel, -1) {
			if !slices.Contains(streamLabels, m[1]) {
				t.Errorf("selector filters on `%s`, which fluentbit does not set: %s", m[1], sel)
			}
		}
	}
}

var appMetrics = []string{
	"http_server_requests_total", "http_server_request_duration_seconds", "http_client_requests_total", "http_client_request_duration_seconds",
	"db_pool_connections", "db_query_duration_seconds", "cache_requests_total", "queue_depth", "queue_oldest_job_age_seconds",
	"settlement_jobs_total", "settlement_batch_size", "build_info",
}

var infraMetrics = []string{
	"container_memory_working_set_bytes", "container_spec_memory_limit_bytes", "container_cpu_usage_seconds_total",
	"container_spec_cpu_quota", "container_spec_cpu_period", "kube_pod_container_status_restarts_total",
}

func TestPromQLPatternsOnlyNameMetricsThatExist(t *testing.T) {
	prompt := prompts.Static(false)
	known := map[string]bool{}
	for _, m := range infraMetrics {
		known[m] = true
	}
	for _, m := range appMetrics {
		for _, s := range []string{"", "_bucket", "_count", "_sum"} {
			known[m+s] = true
		}
		if !strings.Contains(prompt, m) {
			t.Errorf("the prompt's metric contract no longer names `%s`", m)
		}
	}
	queries := fenced(section(t, prompt, "### Prometheus"))
	named := regexp.MustCompile(`([a-z_][a-z0-9_]*)\{`).FindAllStringSubmatch(queries, -1)
	if len(named) == 0 {
		t.Fatal("no metric selectors found")
	}
	for _, m := range named {
		if !known[m[1]] {
			t.Errorf("PromQL names `%s`, which nothing in this cluster exposes", m[1])
		}
	}
}

func TestScopeSectionAdmitsTheChangesTheRemediationSectionCanPropose(t *testing.T) {
	prompt := prompts.Static(false)
	from := strings.Index(prompt, "## Scope of Work")
	if from < 0 {
		t.Fatal("the Scope of Work section is gone")
	}
	scope := prompt[from:]
	if j := strings.Index(scope[1:], "\n## "); j >= 0 {
		scope = scope[:j+1]
	}
	if !regexp.MustCompile(`(?i)remov\w+|delet\w+`).MatchString(scope) {
		t.Error("scope never mentions removal")
	}
	if !regexp.MustCompile(`(?i)any request to change the cluster is in scope`).MatchString(scope) {
		t.Error("the exhaustive-looking enumeration fix is gone")
	}
	if !strings.Contains(scope, "## Execution & Remediation") {
		t.Error("scope no longer points at the proposable list")
	}
}

func TestPromptNeverPromisesACardItCannotSee(t *testing.T) {
	p := prompts.Static(false)
	if regexp.MustCompile(`(?i)approval card for the action will follow`).MatchString(p) {
		t.Error("promises a card")
	}
	for _, s := range []string{"A card exists only if a `[system note]` says it was posted", "A message that itself asks for a change IS that request"} {
		if !strings.Contains(p, s) {
			t.Errorf("missing %q", s)
		}
	}
	if !regexp.MustCompile(`(?i)do not explain why`).MatchString(p) {
		t.Error("do not explain why is gone")
	}
}

func TestPromptAsksForTheOfferLineTheGateReads(t *testing.T) {
	p := prompts.Static(false)
	if !strings.Contains(p, "[OFFER] <action> `namespace/Kind/name`") || !regexp.MustCompile(`(?i)never make an offer as a question`).MatchString(p) {
		t.Fatal("offer line contract changed")
	}
}

func TestPromptForbidsSubstitutingANearMatch(t *testing.T) {
	p := prompts.Static(false)
	if !regexp.MustCompile(`(?i)Never substitute a near-match`).MatchString(p) || !regexp.MustCompile(`(?i)capped per kind`).MatchString(p) {
		t.Fatal("near-match rule gone")
	}
}
