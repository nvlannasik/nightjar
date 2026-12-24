// Package config is the Go agent's environment: the same variable names, defaults and boot-time
// validation as devops-ai-agent/src/config/index.ts, so the chart swaps images and nothing else.
// The LLM_BACKEND_N_* registry is not here (sub-plan 3b); the legacy single-backend variables are.
package config

import (
	"time"

	"github.com/nvlannasik/nightjar/pkg/cache"
)

// Config mirrors the TS `config` object, group for group. Unset optional strings are "".
type Config struct {
	Env  string
	Port int

	Slack             Slack
	AlertWebhookToken string
	LLM               LLM
	Gitops            Gitops
	Remediation       Remediation
	MCP               MCP
	VM                VM

	InvestigationTimeout time.Duration
	Memory               Memory
	Trace                Trace
	Incidents            Incidents
	HostWatch            HostWatch
	Repeat               Repeat
	Digest               Digest
	Postmortem           Postmortem
	Dashboard            Dashboard
	Auth                 Auth

	MaxConcurrentInvestigations int
	MentionToolRounds           int
	TourToolRounds              int
	MaskIdentifiers             bool
	Subagents                   Subagents
}

// Slack is who may talk to the agent and where it posts.
type Slack struct {
	BotToken, SigningSecret, AppToken, AlertChannel string
	OncallUsers, ApproverUsers, AllowedUsers        []string
	LearnReaction                                   string
}

// LLM holds the legacy single-backend settings plus the router's failover memory.
type LLM struct {
	Provider               string // claude | openai-compatible | private-llm | router (not validated, as in TS)
	MaxTokens              int
	RouterFailureThreshold int
	RouterCooloff          time.Duration
	RouterDescend          string // "credit" | "never"
	ClaudeAPIKey           string
	ClaudeModel            string
	Effort                 string
	OpenAIBaseURL          string
	OpenAIAPIKey           string
	OpenAIModel            string
	SQS                    LLMSQS
}

// LLMSQS is the private-llm path to the llm-worker.
type LLMSQS struct {
	Region, RequestQueue, ResponseQueue string
	Timeout                             time.Duration
	PollWaitSeconds                     int
}

// Gitops is the GitOps PR-flow queue (the worker holds the GitHub credentials).
type Gitops struct {
	Enabled      bool
	Mode         string // worker (SQS to the llm-worker) | in-process (internal/gitops here)
	RequestQueue string
	Timeout      time.Duration
}

// Remediation is post-remediation verification scheduling.
type Remediation struct{ VerifyDelay, VerifyPoll time.Duration }

// HTTPCluster is a remote cluster's MCP server reached over HTTP.
type HTTPCluster struct{ Name, URL string }

// SQSCluster is a cluster reached through the SQS bridge.
type SQSCluster struct{ Name, RequestQueue string }

// MCP is how the agent reaches its tool servers.
type MCP struct {
	Transport        string // stdio | http
	StdioCommand     string
	StdioArgs        []string
	HTTPURL          string
	AuthToken        string
	HTTPClusters     []HTTPCluster
	ToolTimeout      time.Duration
	LocalCluster     string
	SQSClusters      []SQSCluster
	SQSResponseQueue string
}

// VM is the per-VM bearer tokens (name -> token) and the alert label naming a VM.
type VM struct {
	Tokens    map[string]string
	HostLabel string
}

// Memory is the conversation cache backend.
type Memory struct {
	Backend                      string // inmemory | redis
	RedisHost                    string
	RedisPort, RedisDB           int
	RedisUsername, RedisPassword string
	RedisTLS                     bool
}

// Trace is investigation tracing; SHA is baked in by CI.
type Trace struct {
	Enabled bool
	SHA     string
}

// Incidents is durable incident memory; Enabled only when DB_HOST is set.
type Incidents struct {
	Enabled   bool
	Reconcile Reconcile
	DB        DB
}

// Reconcile is missed-resolved reconciliation.
type Reconcile struct {
	Enabled                                   bool
	MinAgeSeconds, ConfirmSeconds, BatchLimit int
}

// DB is the Postgres connection.
type DB struct {
	Host                 string
	Port                 int
	User, Password, Name string
	SSLMode              string
}

// HostWatch announces hosts whose vm-agent went silent.
type HostWatch struct {
	Enabled       bool
	SilentMinutes int
}

// Repeat is the recurrence shortcut: window in hours (0 = off) and the iteration cap.
type Repeat struct{ WindowHours, MaxIterations int }

// Digest is the daily health digest.
type Digest struct {
	Enabled        bool
	Channel        string
	Time, TimeZone string
}

// Postmortem lists the severities that get an automatic draft.
type Postmortem struct{ AutoSeverities []string }

// Auth is the first admin, used only while the users table is empty (never a default password).
type Auth struct{ AdminUsername, AdminPassword string }

// Dashboard is the incident dashboard (read-only, except that an admin may approve or reject a fix).
type Dashboard struct {
	Enabled                 bool
	Port                    int
	Password                string
	CookieSecure            bool
	PublicURL, TracingUIURL string
}

// Subagents is delegation to parallel sub-investigations.
type Subagents struct {
	Enabled                              bool
	MaxFanout, ToolRounds, MaxIterations int
}

// Strict reports whether any cluster variable is set: alerts then need a cluster label.
func (c Config) Strict() bool {
	return c.MCP.LocalCluster != "" || len(c.MCP.HTTPClusters) > 0 || len(c.MCP.SQSClusters) > 0
}

// Cache is the Valkey config for pkg/cache. Host is empty unless MEMORY_BACKEND=redis (the TS
// initRedis gate), so cache.New returns a nil client exactly when TS had no Redis, even though
// REDIS_HOST defaults to "localhost".
func (c Config) Cache() cache.Config {
	m := c.Memory
	if m.Backend != "redis" {
		return cache.Config{}
	}
	return cache.Config{Host: m.RedisHost, Port: m.RedisPort, DB: m.RedisDB, Username: m.RedisUsername,
		Password: m.RedisPassword, TLS: m.RedisTLS}
}
