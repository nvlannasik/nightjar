package config

import (
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // IANA zones in distroless images
)

var (
	clusterName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	vmName      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	httpURL     = regexp.MustCompile(`^https?://[^\s/]+`)
	hhmm        = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)
)

// pairs splits "a=b,c=d" into trimmed (name, value) with the TS entry errors; what is "queue" etc.
func pairs(key, what string, each func(name, val string) error) error {
	for _, part := range splitList(os.Getenv(key)) {
		eq := strings.Index(part, "=")
		if eq <= 0 {
			return fmt.Errorf("%s entry %q is not name=%s", key, part, what)
		}
		if err := each(strings.TrimSpace(part[:eq]), strings.TrimSpace(part[eq+1:])); err != nil {
			return err
		}
	}
	return nil
}

func splitList(raw string) []string {
	out := []string{}
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseSQSClusters() ([]SQSCluster, error) {
	out := []SQSCluster{}
	err := pairs("MCP_SQS_CLUSTERS", "queue", func(name, q string) error {
		switch {
		case !clusterName.MatchString(name):
			return fmt.Errorf("MCP_SQS_CLUSTERS: bad cluster name %q (lowercase letters, digits, -)", name)
		case !strings.HasSuffix(q, ".fifo"):
			return fmt.Errorf("MCP_SQS_CLUSTERS: queue for %q must be a .fifo queue", name)
		}
		for _, c := range out {
			if c.Name == name {
				return fmt.Errorf("MCP_SQS_CLUSTERS: duplicate cluster %q", name)
			}
		}
		out = append(out, SQSCluster{name, q})
		return nil
	})
	return out, err
}

func parseHTTPClusters() ([]HTTPCluster, error) {
	out := []HTTPCluster{}
	err := pairs("MCP_HTTP_CLUSTERS", "url", func(name, u string) error {
		switch {
		case !clusterName.MatchString(name):
			return fmt.Errorf("MCP_HTTP_CLUSTERS: bad cluster name %q (lowercase letters, digits, -)", name)
		case !httpURL.MatchString(u):
			return fmt.Errorf("MCP_HTTP_CLUSTERS: the URL for %q must be http:// or https://", name)
		}
		for _, c := range out {
			if c.Name == name {
				return fmt.Errorf("MCP_HTTP_CLUSTERS: duplicate cluster %q", name)
			}
		}
		out = append(out, HTTPCluster{name, u})
		return nil
	})
	return out, err
}

func parseVMTokens() (map[string]string, error) {
	out := map[string]string{}
	for _, part := range splitList(os.Getenv("VM_AGENT_TOKENS")) {
		eq := strings.Index(part, "=")
		if eq <= 0 || eq == len(part)-1 {
			shown := part
			if eq > 0 {
				shown = part[:eq]
			}
			return nil, fmt.Errorf("VM_AGENT_TOKENS entry %q is not name=token", shown+"=…")
		}
		name := strings.TrimSpace(part[:eq])
		if !vmName.MatchString(name) {
			return nil, fmt.Errorf("VM_AGENT_TOKENS: bad VM name %q (lowercase letters, digits, . and -)", name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("VM_AGENT_TOKENS: duplicate VM %q", name)
		}
		out[name] = strings.TrimSpace(part[eq+1:])
	}
	return out, nil
}

// boundedInt is a boot-failing integer >= min, or def when unset.
func boundedInt(key string, def, min int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min {
		kind := "a positive integer"
		if min == 0 {
			kind = "a non-negative integer"
		}
		return 0, fmt.Errorf("%s %q is not %s", key, v, kind)
	}
	return n, nil
}

func digestTime() (string, error) {
	v := strings.TrimSpace(os.Getenv("DIGEST_TIME"))
	if v == "" {
		v = "08:00"
	}
	m := hhmm.FindStringSubmatch(v)
	if m == nil {
		return "", fmt.Errorf("DIGEST_TIME %q is not HH:MM (24 h)", v)
	}
	return fmt.Sprintf("%02s:%s", m[1], m[2]), nil
}

func digestTimeZone() (string, error) {
	v := strings.TrimSpace(os.Getenv("DIGEST_TIMEZONE"))
	if v == "" {
		return "UTC", nil
	}
	if _, err := time.LoadLocation(v); err != nil {
		return "", fmt.Errorf("DIGEST_TIMEZONE %q is not a time zone (an IANA name, e.g. Asia/Jakarta)", v)
	}
	return v, nil
}

// dashboardPort never fails boot: a statistics page must not take the pod down.
func dashboardPort() int {
	const def = 3001
	raw, set := os.LookupEnv("DASHBOARD_PORT")
	if !set {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 || n > 65535 {
		slog.Warn("DASHBOARD_PORT is not a port number (1-65535), using default", "value", raw, "default", def)
		return def
	}
	return n
}
