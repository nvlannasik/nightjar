package config

import (
	"os"
	"reflect"
	"testing"
	"time"
)

// Expected values below are printed by the TS config module (devops-ai-agent/src/config/index.ts)
// run with a clean env and with every variable overridden; see the 3a task-1 report.

var overrides = map[string]string{
	"PORT": "8080", "SLACK_BOT_TOKEN": "xb", "SLACK_SIGNING_SECRET": "ss", "SLACK_APP_TOKEN": "xa",
	"SLACK_ALERT_CHANNEL": "C1", "SLACK_ONCALL_USERS": "U1, U2,,", "SLACK_APPROVER_USERS": "U3",
	"SLACK_ALLOWED_USERS": "U4,U5", "SLACK_LEARN_REACTION": "eyes", "ALERT_WEBHOOK_TOKEN": "tok",
	"LLM_PROVIDER": "router", "MAX_TOKENS": "4000", "LLM_ROUTER_FAILURE_THRESHOLD": "0",
	"LLM_ROUTER_COOLOFF_SECONDS": "60", "LLM_ROUTER_DESCEND": "NEVER", "ANTHROPIC_API_KEY": "ak",
	"CLAUDE_MODEL": "m1", "LLM_EFFORT": "high", "OPENAI_COMPATIBLE_BASE_URL": "http://x",
	"OPENAI_COMPATIBLE_API_KEY": "k", "OPENAI_COMPATIBLE_MODEL": "g", "AWS_REGION": "us-east-1",
	"SQS_REQUEST_QUEUE_NAME": "a.fifo", "SQS_RESPONSE_QUEUE_NAME": "b.fifo", "SQS_LLM_TIMEOUT_SECONDS": "100",
	"SQS_POLL_WAIT_SECONDS": "5", "GITOPS_REMEDIATION_ENABLED": "true", "GITOPS_MODE": "in-process", "SQS_GITOPS_REQUEST_QUEUE_NAME": "g.fifo",
	"SQS_GITOPS_TIMEOUT_SECONDS": "30", "REMEDIATION_VERIFY_DELAY_SECONDS": "10", "REMEDIATION_VERIFY_POLL_SECONDS": "2",
	"MCP_TRANSPORT": "http", "MCP_STDIO_COMMAND": "bun", "MCP_STDIO_ARGS": "a, b", "MCP_HTTP_URL": "http://m/mcp",
	"MCP_AUTH_TOKEN": "mt", "MCP_HTTP_CLUSTERS": "stg=http://10.0.0.1:30300/mcp", "MCP_TOOL_TIMEOUT_SECONDS": "9",
	"MCP_LOCAL_CLUSTER": "dev", "MCP_SQS_CLUSTERS": "lab2=q.fifo,prd=p.fifo", "MCP_SQS_RESPONSE_QUEUE": "r.fifo",
	"VM_AGENT_TOKENS": "vm-1=t1,vm.2=t2", "VM_HOST_LABEL": "host", "INVESTIGATION_TIMEOUT_SECONDS": "60",
	"MEMORY_BACKEND": "redis", "REDIS_HOST": "rh", "REDIS_PORT": "6380", "REDIS_DB": "2", "REDIS_USERNAME": "ru",
	"REDIS_PASSWORD": "rp", "REDIS_TLS": "true", "TRACE_ENABLED": "false", "GIT_SHA": "abc", "DB_HOST": "dh",
	"DB_PORT": "5433", "DB_USERNAME": "du", "DB_PASSWORD": "dp", "DB_NAME": "dn", "DB_SSL_MODE": "require",
	"INCIDENT_RECONCILE_ENABLED": "false", "INCIDENT_RECONCILE_MIN_AGE_SECONDS": "1",
	"INCIDENT_RECONCILE_CONFIRM_SECONDS": "2", "INCIDENT_RECONCILE_BATCH": "3", "HOST_WATCH_ENABLED": "false",
	"HOST_SILENT_MINUTES": "7", "REPEAT_WINDOW_HOURS": "0", "REPEAT_MAX_ITERATIONS": "4", "DIGEST_ENABLED": "false",
	"DIGEST_CHANNEL": "CD", "DIGEST_TIME": "7:05", "DIGEST_TIMEZONE": "Asia/Jakarta",
	"POSTMORTEM_AUTO_SEVERITIES": "High, CRITICAL", "DASHBOARD_ENABLED": "true", "DASHBOARD_PORT": "4000",
	"DASHBOARD_PASSWORD": "dpw", "DASHBOARD_COOKIE_SECURE": "false", "DASHBOARD_PUBLIC_URL": "http://d//",
	"TRACING_UI_URL": "http://j/", "MAX_CONCURRENT_INVESTIGATIONS": "9", "MENTION_TOOL_ROUNDS": "3",
	"TOUR_TOOL_ROUNDS": "6", "LLM_MASK_IDENTIFIERS": "false", "SUBAGENT_ENABLED": "true",
	"SUBAGENT_MAX_FANOUT": "2", "SUBAGENT_TOOL_ROUNDS": "4", "SUBAGENT_MAX_ITERATIONS": "6",
	"NODE_ENV": "",
}

func clean(t *testing.T) {
	t.Helper()
	for k := range overrides {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

func load(t *testing.T, env map[string]string) (Config, error) {
	t.Helper()
	clean(t)
	for k, v := range env {
		t.Setenv(k, v)
	}
	return Load()
}

func TestDefaultsLikeTS(t *testing.T) {
	got, err := load(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := func() []string { return []string{} }
	want := Config{
		Env: "dev", Port: 3000,
		Slack: Slack{OncallUsers: s(), ApproverUsers: s(), AllowedUsers: s(), LearnReaction: "white_check_mark"},
		LLM: LLM{
			Provider: "claude", MaxTokens: 8096, RouterFailureThreshold: 2, RouterCooloff: 120 * time.Second,
			RouterDescend: "credit", ClaudeModel: "claude-opus-5-5", OpenAIAPIKey: "none", OpenAIModel: "gpt-4",
			SQS: LLMSQS{Region: "ap-southeast-1", RequestQueue: "llm-request.fifo", ResponseQueue: "llm-response.fifo",
				Timeout: 240 * time.Second, PollWaitSeconds: 10},
		},
		Gitops:      Gitops{Mode: "worker", RequestQueue: "gitops-request.fifo", Timeout: 120 * time.Second},
		Remediation: Remediation{VerifyDelay: 300 * time.Second, VerifyPoll: 30 * time.Second},
		MCP: MCP{
			Transport: "stdio", StdioCommand: "node", StdioArgs: s(), HTTPURL: "http://localhost:3001/mcp",
			HTTPClusters: []HTTPCluster{}, ToolTimeout: 45 * time.Second,
			SQSClusters: []SQSCluster{}, SQSResponseQueue: "devops-mcp-response.fifo",
		},
		VM:                   VM{Tokens: map[string]string{}, HostLabel: "hostname"},
		InvestigationTimeout: 300 * time.Second,
		Memory:               Memory{Backend: "inmemory", RedisHost: "localhost", RedisPort: 6379},
		Trace:                Trace{Enabled: true, SHA: "unknown"},
		Incidents: Incidents{
			Reconcile: Reconcile{Enabled: true, MinAgeSeconds: 600, ConfirmSeconds: 120, BatchLimit: 50},
			DB:        DB{Port: 5432, Name: "devops_agent", SSLMode: "disable"},
		},
		HostWatch:                   HostWatch{Enabled: true, SilentMinutes: 5},
		Repeat:                      Repeat{WindowHours: 24, MaxIterations: 3},
		Digest:                      Digest{Enabled: true, Time: "08:00", TimeZone: "UTC"},
		Postmortem:                  Postmortem{AutoSeverities: []string{"critical"}},
		Dashboard:                   Dashboard{Port: 3001, CookieSecure: true},
		MaxConcurrentInvestigations: 5, MentionToolRounds: 2, TourToolRounds: 4, MaskIdentifiers: true,
		Subagents: Subagents{MaxFanout: 3, ToolRounds: 3, MaxIterations: 5},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults differ from TS\n got %+v\nwant %+v", got, want)
	}
	if got.Strict() {
		t.Fatal("no cluster variable set must not be strict")
	}
}

func TestOverridesLikeTS(t *testing.T) {
	got, err := load(t, overrides)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Env: "dev", Port: 8080,
		Slack: Slack{BotToken: "xb", SigningSecret: "ss", AppToken: "xa", AlertChannel: "C1",
			OncallUsers: []string{"U1", "U2"}, ApproverUsers: []string{"U3"}, AllowedUsers: []string{"U4", "U5"},
			LearnReaction: "eyes"},
		AlertWebhookToken: "tok",
		LLM: LLM{
			Provider: "router", MaxTokens: 4000, RouterFailureThreshold: 0, RouterCooloff: 60 * time.Second,
			RouterDescend: "never", ClaudeAPIKey: "ak", ClaudeModel: "m1", Effort: "high",
			OpenAIBaseURL: "http://x", OpenAIAPIKey: "k", OpenAIModel: "g",
			SQS: LLMSQS{Region: "us-east-1", RequestQueue: "a.fifo", ResponseQueue: "b.fifo",
				Timeout: 100 * time.Second, PollWaitSeconds: 5},
		},
		Gitops:      Gitops{Enabled: true, Mode: "in-process", RequestQueue: "g.fifo", Timeout: 30 * time.Second},
		Remediation: Remediation{VerifyDelay: 10 * time.Second, VerifyPoll: 2 * time.Second},
		MCP: MCP{
			Transport: "http", StdioCommand: "bun", StdioArgs: []string{"a", "b"}, HTTPURL: "http://m/mcp",
			AuthToken: "mt", HTTPClusters: []HTTPCluster{{Name: "stg", URL: "http://10.0.0.1:30300/mcp"}},
			ToolTimeout: 9 * time.Second, LocalCluster: "dev",
			SQSClusters:      []SQSCluster{{Name: "lab2", RequestQueue: "q.fifo"}, {Name: "prd", RequestQueue: "p.fifo"}},
			SQSResponseQueue: "r.fifo",
		},
		VM:                   VM{Tokens: map[string]string{"vm-1": "t1", "vm.2": "t2"}, HostLabel: "host"},
		InvestigationTimeout: 60 * time.Second,
		Memory: Memory{Backend: "redis", RedisHost: "rh", RedisPort: 6380, RedisDB: 2, RedisUsername: "ru",
			RedisPassword: "rp", RedisTLS: true},
		Trace: Trace{Enabled: false, SHA: "abc"},
		Incidents: Incidents{Enabled: true,
			Reconcile: Reconcile{Enabled: false, MinAgeSeconds: 1, ConfirmSeconds: 2, BatchLimit: 3},
			DB:        DB{Host: "dh", Port: 5433, User: "du", Password: "dp", Name: "dn", SSLMode: "require"},
		},
		HostWatch:  HostWatch{Enabled: false, SilentMinutes: 7},
		Repeat:     Repeat{WindowHours: 0, MaxIterations: 4},
		Digest:     Digest{Enabled: false, Channel: "CD", Time: "07:05", TimeZone: "Asia/Jakarta"},
		Postmortem: Postmortem{AutoSeverities: []string{"high", "critical"}},
		Dashboard: Dashboard{Enabled: true, Port: 4000, Password: "dpw", CookieSecure: false,
			PublicURL: "http://d", TracingUIURL: "http://j"},
		MaxConcurrentInvestigations: 9, MentionToolRounds: 3, TourToolRounds: 6, MaskIdentifiers: false,
		Subagents: Subagents{Enabled: true, MaxFanout: 2, ToolRounds: 4, MaxIterations: 6},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("overrides differ from TS\n got %+v\nwant %+v", got, want)
	}
	if !got.Strict() {
		t.Fatal("cluster variables set must be strict")
	}
}

func TestValidationLikeTS(t *testing.T) {
	for _, c := range []struct{ k, v, msg string }{
		{"DIGEST_TIME", "25:00", `DIGEST_TIME "25:00" is not HH:MM (24 h)`},
		{"DIGEST_TIMEZONE", "Mars/X", `DIGEST_TIMEZONE "Mars/X" is not a time zone (an IANA name, e.g. Asia/Jakarta)`},
		{"HOST_SILENT_MINUTES", "0", `HOST_SILENT_MINUTES "0" is not a positive integer`},
		{"HOST_SILENT_MINUTES", "abc", `HOST_SILENT_MINUTES "abc" is not a positive integer`},
		{"REPEAT_MAX_ITERATIONS", "-3", `REPEAT_MAX_ITERATIONS "-3" is not a positive integer`},
		{"REPEAT_WINDOW_HOURS", "-1", `REPEAT_WINDOW_HOURS "-1" is not a non-negative integer`},
		{"MCP_SQS_CLUSTERS", "a", `MCP_SQS_CLUSTERS entry "a" is not name=queue`},
		{"MCP_SQS_CLUSTERS", "A=q.fifo", `MCP_SQS_CLUSTERS: bad cluster name "A" (lowercase letters, digits, -)`},
		{"MCP_SQS_CLUSTERS", "a=q", `MCP_SQS_CLUSTERS: queue for "a" must be a .fifo queue`},
		{"MCP_SQS_CLUSTERS", "a=q.fifo,a=r.fifo", `MCP_SQS_CLUSTERS: duplicate cluster "a"`},
		{"MCP_HTTP_CLUSTERS", "a", `MCP_HTTP_CLUSTERS entry "a" is not name=url`},
		{"MCP_HTTP_CLUSTERS", "a=ftp://x", `MCP_HTTP_CLUSTERS: the URL for "a" must be http:// or https://`},
		{"MCP_HTTP_CLUSTERS", "A=http://x", `MCP_HTTP_CLUSTERS: bad cluster name "A" (lowercase letters, digits, -)`},
		{"MCP_HTTP_CLUSTERS", "a=http://x,a=http://y", `MCP_HTTP_CLUSTERS: duplicate cluster "a"`},
		{"VM_AGENT_TOKENS", "a=", `VM_AGENT_TOKENS entry "a=…" is not name=token`},
		{"VM_AGENT_TOKENS", "A=t", `VM_AGENT_TOKENS: bad VM name "A" (lowercase letters, digits, . and -)`},
		{"GITOPS_MODE", "inproc", `GITOPS_MODE "inproc" is not worker or in-process`},
		{"VM_AGENT_TOKENS", "a=1,a=2", `VM_AGENT_TOKENS: duplicate VM "a"`},
	} {
		_, err := load(t, map[string]string{c.k: c.v})
		if err == nil || err.Error() != c.msg {
			t.Errorf("%s=%q: got %v, want %q", c.k, c.v, err, c.msg)
		}
	}
}

func TestDashboardPortFallsBack(t *testing.T) {
	for _, v := range []string{"abc", "70000", "0", "3.5"} {
		got, err := load(t, map[string]string{"DASHBOARD_PORT": v})
		if err != nil || got.Dashboard.Port != 3001 {
			t.Errorf("DASHBOARD_PORT=%q: port %d err %v, want 3001 and no error", v, got.Dashboard.Port, err)
		}
	}
}

func TestStrictAnyClusterVariable(t *testing.T) {
	for k, v := range map[string]string{
		"MCP_LOCAL_CLUSTER": "dev", "MCP_HTTP_CLUSTERS": "a=http://x", "MCP_SQS_CLUSTERS": "a=q.fifo",
	} {
		got, err := load(t, map[string]string{k: v})
		if err != nil || !got.Strict() {
			t.Errorf("%s set: strict=%v err=%v", k, got.Strict(), err)
		}
	}
}

func TestPostmortemSeveritiesEmptyMeansOff(t *testing.T) {
	got, err := load(t, map[string]string{"POSTMORTEM_AUTO_SEVERITIES": ""})
	if err != nil || len(got.Postmortem.AutoSeverities) != 0 {
		t.Fatalf("got %v err %v, want empty list", got.Postmortem.AutoSeverities, err)
	}
}

func TestCacheGatedOnMemoryBackend(t *testing.T) {
	c := Config{Memory: Memory{Backend: "inmemory", RedisHost: "localhost", RedisPort: 6379}}
	if got := c.Cache(); got.Host != "" {
		t.Fatalf("inmemory backend must give an empty Host, got %+v", got)
	}
	c.Memory = Memory{Backend: "redis", RedisHost: "rh", RedisPort: 6380, RedisDB: 2, RedisUsername: "u", RedisPassword: "p", RedisTLS: true}
	got := c.Cache()
	if got.Host != "rh" || got.Port != 6380 || got.DB != 2 || got.Username != "u" || got.Password != "p" || !got.TLS {
		t.Fatalf("redis backend: %+v", got)
	}
}

func TestAuthFirstAdminEnv(t *testing.T) {
	t.Setenv("NIGHTJAR_ADMIN_USERNAME", "root")
	t.Setenv("NIGHTJAR_ADMIN_PASSWORD", "pw")
	c, err := Load()
	if err != nil || c.Auth.AdminUsername != "root" || c.Auth.AdminPassword != "pw" {
		t.Fatalf("%+v %v", c.Auth, err)
	}
}
