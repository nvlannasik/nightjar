package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	env "github.com/nvlannasik/nightjar/pkg/config"
)

func seconds(key string, def int) time.Duration {
	return time.Duration(env.Int(key, def)) * time.Second
}

// notFalse is the TS `!== "false"` switch: on unless explicitly "false".
func notFalse(key string) bool { return os.Getenv(key) != "false" }

// Load reads the environment with the TS defaults; the first invalid value fails boot.
func Load() (Config, error) {
	c := Config{
		Env:  env.String("NODE_ENV", "dev"),
		Port: env.Int("PORT", 3000),
		Slack: Slack{
			BotToken: os.Getenv("SLACK_BOT_TOKEN"), SigningSecret: os.Getenv("SLACK_SIGNING_SECRET"),
			AppToken: os.Getenv("SLACK_APP_TOKEN"), AlertChannel: os.Getenv("SLACK_ALERT_CHANNEL"),
			OncallUsers: env.List("SLACK_ONCALL_USERS"), ApproverUsers: env.List("SLACK_APPROVER_USERS"),
			AllowedUsers:  env.List("SLACK_ALLOWED_USERS"),
			LearnReaction: env.String("SLACK_LEARN_REACTION", "white_check_mark"),
		},
		AlertWebhookToken: os.Getenv("ALERT_WEBHOOK_TOKEN"),
		LLM:               loadLLM(),
		Gitops: Gitops{
			Enabled:      env.Bool("GITOPS_REMEDIATION_ENABLED"),
			RequestQueue: env.String("SQS_GITOPS_REQUEST_QUEUE_NAME", "gitops-request.fifo"),
			Timeout:      seconds("SQS_GITOPS_TIMEOUT_SECONDS", 120),
		},
		Remediation: Remediation{
			VerifyDelay: seconds("REMEDIATION_VERIFY_DELAY_SECONDS", 300),
			VerifyPoll:  seconds("REMEDIATION_VERIFY_POLL_SECONDS", 30),
		},
		InvestigationTimeout:        seconds("INVESTIGATION_TIMEOUT_SECONDS", 300),
		Memory:                      loadMemory(),
		Trace:                       Trace{Enabled: notFalse("TRACE_ENABLED"), SHA: env.String("GIT_SHA", "unknown")},
		Incidents:                   loadIncidents(),
		Postmortem:                  Postmortem{AutoSeverities: autoSeverities()},
		Dashboard:                   loadDashboard(),
		Auth:                        Auth{AdminUsername: os.Getenv("NIGHTJAR_ADMIN_USERNAME"), AdminPassword: os.Getenv("NIGHTJAR_ADMIN_PASSWORD")},
		MaxConcurrentInvestigations: env.Int("MAX_CONCURRENT_INVESTIGATIONS", 5),
		MentionToolRounds:           env.Int("MENTION_TOOL_ROUNDS", 2),
		TourToolRounds:              env.Int("TOUR_TOOL_ROUNDS", 4),
		MaskIdentifiers:             notFalse("LLM_MASK_IDENTIFIERS"),
		Subagents: Subagents{
			Enabled: env.Bool("SUBAGENT_ENABLED"), MaxFanout: env.Int("SUBAGENT_MAX_FANOUT", 3),
			ToolRounds: env.Int("SUBAGENT_TOOL_ROUNDS", 3), MaxIterations: env.Int("SUBAGENT_MAX_ITERATIONS", 5),
		},
	}
	err := c.loadValidated()
	return c, err
}

// autoSeverities defaults to critical; a variable set to "" means an empty list = feature off.
func autoSeverities() []string {
	raw, set := os.LookupEnv("POSTMORTEM_AUTO_SEVERITIES")
	if !set {
		return []string{"critical"}
	}
	l := splitList(raw)
	for i := range l {
		l[i] = strings.ToLower(l[i])
	}
	return l
}

// loadValidated fills the fields whose bad values fail boot.
func (c *Config) loadValidated() (err error) {
	if c.MCP, err = loadMCP(); err != nil {
		return err
	}
	if c.VM.Tokens, err = parseVMTokens(); err != nil {
		return err
	}
	if c.Gitops.Mode = env.String("GITOPS_MODE", "worker"); c.Gitops.Mode != "worker" && c.Gitops.Mode != "in-process" {
		return fmt.Errorf("GITOPS_MODE %q is not worker or in-process", c.Gitops.Mode)
	}
	c.VM.HostLabel = env.String("VM_HOST_LABEL", "hostname")
	if c.HostWatch.SilentMinutes, err = boundedInt("HOST_SILENT_MINUTES", 5, 1); err != nil {
		return err
	}
	c.HostWatch.Enabled = notFalse("HOST_WATCH_ENABLED")
	if c.Repeat.WindowHours, err = boundedInt("REPEAT_WINDOW_HOURS", 24, 0); err != nil {
		return err
	}
	if c.Repeat.MaxIterations, err = boundedInt("REPEAT_MAX_ITERATIONS", 3, 1); err != nil {
		return err
	}
	c.Digest.Enabled = notFalse("DIGEST_ENABLED")
	c.Digest.Channel = env.String("DIGEST_CHANNEL", os.Getenv("SLACK_ALERT_CHANNEL"))
	if c.Digest.Time, err = digestTime(); err != nil {
		return err
	}
	c.Digest.TimeZone, err = digestTimeZone()
	return err
}
