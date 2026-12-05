package mcpserver

import (
	"time"

	"github.com/nvlannasik/nightjar/pkg/config"
)

// Upstream is one HTTP backend (Prometheus, Alertmanager, Loki, tracing).
type Upstream struct{ URL, Username, Password string }

// SQSConfig is the TRANSPORT=sqs bridge's settings.
type SQSConfig struct {
	Region, RequestQueue, ResponseQueue, HeartbeatFile string
	Concurrency, PollWaitSeconds                       int
}

// Config mirrors devops-mcp-server/src/config/index.ts: same variables, same defaults.
type Config struct {
	Transport, Port   string
	UpstreamTimeout   time.Duration
	AuthToken         string
	EnableWriteTools  bool
	AllowedNamespaces []string
	MaxScaleDelta     int
	MinOrphanAgeDays  int
	K8sListLimit      int
	K8sAuthMode       string
	KubeconfigPath    string
	Prometheus        Upstream
	Alertmanager      Upstream
	Loki              Upstream
	TracingBackend    string
	Tracing           Upstream
	SQS               SQSConfig
}

// HandlerTimeout is the hard ceiling per tool call: just above the upstream timeouts so their
// specific errors surface first, but still bounding anything that ignores them.
func (c Config) HandlerTimeout() time.Duration { return c.UpstreamTimeout + 5*time.Second }

func upstream(prefix, url string) Upstream {
	return Upstream{
		URL:      config.String(prefix+"_URL", url),
		Username: config.String(prefix+"_USERNAME", ""),
		Password: config.String(prefix+"_PASSWORD", ""),
	}
}

// LoadConfig reads the environment.
func LoadConfig() Config {
	return Config{
		Transport:         config.String("TRANSPORT", "stdio"),
		Port:              config.String("PORT", "3000"),
		UpstreamTimeout:   time.Duration(config.Int("UPSTREAM_TIMEOUT_SECONDS", 30)) * time.Second,
		AuthToken:         config.String("MCP_AUTH_TOKEN", ""),
		EnableWriteTools:  config.Bool("MCP_ENABLE_WRITE_TOOLS"),
		AllowedNamespaces: config.List("ALLOWED_REMEDIATION_NAMESPACES"),
		MaxScaleDelta:     config.Int("MAX_SCALE_DELTA", 5),
		MinOrphanAgeDays:  config.Int("MIN_ORPHAN_AGE_DAYS", 14),
		K8sListLimit:      config.Int("K8S_LIST_LIMIT", 100),
		K8sAuthMode:       config.String("K8S_AUTH_MODE", "kubeconfig"),
		KubeconfigPath:    config.String("K8S_KUBECONFIG_PATH", "~/.kube/config"),
		Prometheus:        upstream("PROMETHEUS", "http://localhost:9090"),
		Alertmanager:      upstream("ALERTMANAGER", "http://localhost:9093"),
		Loki:              upstream("LOKI", "http://localhost:3100"),
		TracingBackend:    config.String("TRACING_BACKEND", "tempo"),
		Tracing:           upstream("TRACING", ""),
		SQS: SQSConfig{
			Region:          config.String("AWS_REGION", "ap-southeast-1"),
			RequestQueue:    config.String("MCP_SQS_REQUEST_QUEUE", ""),
			ResponseQueue:   config.String("MCP_SQS_RESPONSE_QUEUE", "devops-mcp-response.fifo"),
			Concurrency:     config.Int("MCP_SQS_CONCURRENCY", 4),
			PollWaitSeconds: config.Int("MCP_SQS_POLL_WAIT_SECONDS", 20),
			HeartbeatFile:   config.String("MCP_SQS_HEARTBEAT_FILE", "/tmp/bridge-heartbeat"),
		},
	}
}
