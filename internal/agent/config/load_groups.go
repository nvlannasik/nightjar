package config

import (
	"os"
	"strings"

	env "github.com/nvlannasik/nightjar/pkg/config"
)

func loadLLM() LLM {
	descend := "credit"
	if strings.ToLower(strings.TrimSpace(os.Getenv("LLM_ROUTER_DESCEND"))) == "never" {
		descend = "never"
	}
	return LLM{
		Provider:               env.String("LLM_PROVIDER", "claude"),
		MaxTokens:              env.Int("MAX_TOKENS", 8096),
		RouterFailureThreshold: env.Int("LLM_ROUTER_FAILURE_THRESHOLD", 2),
		RouterCooloff:          seconds("LLM_ROUTER_COOLOFF_SECONDS", 120),
		RouterDescend:          descend,
		ClaudeAPIKey:           os.Getenv("ANTHROPIC_API_KEY"),
		ClaudeModel:            env.String("CLAUDE_MODEL", "claude-opus-5-5"),
		Effort:                 os.Getenv("LLM_EFFORT"),
		OpenAIBaseURL:          os.Getenv("OPENAI_COMPATIBLE_BASE_URL"),
		OpenAIAPIKey:           env.String("OPENAI_COMPATIBLE_API_KEY", "none"),
		OpenAIModel:            env.String("OPENAI_COMPATIBLE_MODEL", "gpt-4"),
		SQS: LLMSQS{
			Region:          env.String("AWS_REGION", "ap-southeast-1"),
			RequestQueue:    env.String("SQS_REQUEST_QUEUE_NAME", "llm-request.fifo"),
			ResponseQueue:   env.String("SQS_RESPONSE_QUEUE_NAME", "llm-response.fifo"),
			Timeout:         seconds("SQS_LLM_TIMEOUT_SECONDS", 240),
			PollWaitSeconds: env.Int("SQS_POLL_WAIT_SECONDS", 10),
		},
	}
}

func loadMCP() (MCP, error) {
	httpC, err := parseHTTPClusters()
	if err != nil {
		return MCP{}, err
	}
	sqsC, err := parseSQSClusters()
	if err != nil {
		return MCP{}, err
	}
	return MCP{
		Transport:        env.String("MCP_TRANSPORT", "stdio"),
		StdioCommand:     env.String("MCP_STDIO_COMMAND", "node"),
		StdioArgs:        env.List("MCP_STDIO_ARGS"),
		HTTPURL:          env.String("MCP_HTTP_URL", "http://localhost:3001/mcp"),
		AuthToken:        os.Getenv("MCP_AUTH_TOKEN"),
		HTTPClusters:     httpC,
		ToolTimeout:      seconds("MCP_TOOL_TIMEOUT_SECONDS", 45),
		LocalCluster:     os.Getenv("MCP_LOCAL_CLUSTER"),
		SQSClusters:      sqsC,
		SQSResponseQueue: env.String("MCP_SQS_RESPONSE_QUEUE", "devops-mcp-response.fifo"),
	}, nil
}

func loadMemory() Memory {
	return Memory{
		Backend: env.String("MEMORY_BACKEND", "inmemory"), RedisHost: env.String("REDIS_HOST", "localhost"),
		RedisPort: env.Int("REDIS_PORT", 6379), RedisDB: env.Int("REDIS_DB", 0),
		RedisUsername: os.Getenv("REDIS_USERNAME"), RedisPassword: os.Getenv("REDIS_PASSWORD"),
		RedisTLS: env.Bool("REDIS_TLS"),
	}
}

func loadIncidents() Incidents {
	return Incidents{
		Enabled: os.Getenv("DB_HOST") != "",
		Reconcile: Reconcile{
			Enabled:        notFalse("INCIDENT_RECONCILE_ENABLED"),
			MinAgeSeconds:  env.Int("INCIDENT_RECONCILE_MIN_AGE_SECONDS", 600),
			ConfirmSeconds: env.Int("INCIDENT_RECONCILE_CONFIRM_SECONDS", 120),
			BatchLimit:     env.Int("INCIDENT_RECONCILE_BATCH", 50),
		},
		DB: DB{
			Host: os.Getenv("DB_HOST"), Port: env.Int("DB_PORT", 5432), User: os.Getenv("DB_USERNAME"),
			Password: os.Getenv("DB_PASSWORD"), Name: env.String("DB_NAME", "devops_agent"),
			SSLMode: env.String("DB_SSL_MODE", "disable"),
		},
	}
}

func loadDashboard() Dashboard {
	return Dashboard{
		Enabled: env.Bool("DASHBOARD_ENABLED"), Port: dashboardPort(), Password: os.Getenv("DASHBOARD_PASSWORD"),
		CookieSecure: notFalse("DASHBOARD_COOKIE_SECURE"),
		PublicURL:    strings.TrimRight(os.Getenv("DASHBOARD_PUBLIC_URL"), "/"),
		TracingUIURL: strings.TrimRight(os.Getenv("TRACING_UI_URL"), "/"),
	}
}
