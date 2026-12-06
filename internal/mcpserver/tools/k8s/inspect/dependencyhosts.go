package inspect

import (
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// What a workload is CONFIGURED to depend on, from its env (dependency-hosts.ts). Values are read
// here and nowhere else, and never returned: the output is env NAMES, matched Services and host
// names. userinfo is stripped before any parsing, so a password in a URL is gone before a regex
// sees it. Secrets are never resolved.

type containerEnv struct {
	Env []struct {
		Name      string  `json:"name"`
		Value     *string `json:"value"`
		ValueFrom *struct {
			ConfigMapKeyRef *struct {
				Name string `json:"name"`
				Key  string `json:"key"`
			} `json:"configMapKeyRef"`
		} `json:"valueFrom"`
	} `json:"env"`
	EnvFrom []struct {
		ConfigMapRef *struct {
			Name string `json:"name"`
		} `json:"configMapRef"`
	} `json:"envFrom"`
}

type dependency struct {
	Service   string `json:"service"`
	Namespace string `json:"namespace"`
	Via       string `json:"via"`
	Role      string `json:"role"`
}

type hostVia struct {
	Host string `json:"host"`
	Via  string `json:"via"`
}

type envDepsResult struct {
	DependsOn     []dependency `json:"dependsOn"`
	ExternalHosts []hostVia    `json:"externalHosts"`
	Unresolved    []hostVia    `json:"unresolved"`
}

// hostMatch is matchHost's answer; Kind "" is null.
type hostMatch struct{ Kind, Namespace, Name string }

// jsSpace is JavaScript's \s, which Go's is not (no no-break space, no byte order mark, no Unicode spaces).
const jsSpace = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

var (
	telemetryEnv = regexp.MustCompile(`^(OTEL_|JAEGER_|ZIPKIN_|PROMETHEUS_|LOKI_)`)
	telemetrySvc = regexp.MustCompile(`(?i)(jaeger|tempo|zipkin|otel|opentelemetry|collector|prometheus|loki|fluent|grafana|alertmanager)`)
	// A bare single word is a host only under a name that says it is one: `DB_TYPE=postgres`
	// beside a Service named postgres is a value, not a dependency.
	hostishName = regexp.MustCompile(`(?i)(HOST|ADDR|URL|URI|ENDPOINT|SERVER|BROKER|DSN|SERVICE)`)
	// HOSTNAME's lookahead `(?=.*[a-z])` is hasLetter.
	hostname   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
	userinfo   = regexp.MustCompile(`(//)[^/@` + jsSpace + `]*@`)
	tokenSplit = regexp.MustCompile(`[` + jsSpace + `,;]+`)
	hostPort   = regexp.MustCompile(`^([^:]+)(?::(\d+))?$`)
	inCluster  = regexp.MustCompile(`\.svc(\.cluster\.local)?$`)
)

func stripUserinfo(v string) string { return userinfo.ReplaceAllString(v, "$1") }

func hasLetter(s string) bool { return strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz") }

// urlHost is new URL(token).hostname, "" where the constructor throws.
func urlHost(token string) string {
	u, err := url.Parse(token)
	if err != nil {
		return ""
	}
	if n, _ := strconv.Atoi(u.Port()); n > 65535 {
		return ""
	}
	return u.Hostname()
}

func hostsIn(value string) []string {
	out := []string{}
	for _, token := range tokenSplit.Split(stripUserinfo(value), -1) {
		if token == "" {
			continue
		}
		var host string
		if strings.Contains(token, "://") {
			host = urlHost(token)
		} else if m := hostPort.FindStringSubmatch(strings.SplitN(token, "/", 2)[0]); m != nil {
			host = m[1]
		}
		host = strings.ToLower(host)
		if host != "" && len(host) <= 253 && hasLetter(host) && hostname.MatchString(host) && !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	return out
}

func matchHost(host, workloadNs string, services map[string]bool, hostish bool) hostMatch {
	isIn := inCluster.MatchString(host)
	labels := strings.Split(inCluster.ReplaceAllString(host, ""), ".")
	switch len(labels) {
	case 1:
		if !isIn && !hostish {
			return hostMatch{}
		}
		if services[workloadNs+"/"+labels[0]] {
			return hostMatch{"service", workloadNs, labels[0]}
		}
		if isIn {
			return hostMatch{Kind: "unresolved"}
		}
		return hostMatch{}
	case 2:
		if services[labels[1]+"/"+labels[0]] {
			return hostMatch{"service", labels[1], labels[0]}
		}
	}
	if isIn {
		return hostMatch{Kind: "unresolved"}
	}
	return hostMatch{Kind: "external"}
}

type envPair struct{ name, value string }

// pairs is every (envName, value) the container exposes: literal env and ConfigMap-sourced,
// never Secrets. cms nil means the ConfigMap read was refused.
func (c containerEnv) pairs(ns string, cms map[string]map[string]string) []envPair {
	var out []envPair
	for _, e := range c.Env {
		if e.Value != nil {
			out = append(out, envPair{e.Name, *e.Value})
		}
		if e.ValueFrom != nil && e.ValueFrom.ConfigMapKeyRef != nil && cms != nil {
			ref := e.ValueFrom.ConfigMapKeyRef
			if v, ok := cms[ns+"/"+ref.Name][ref.Key]; ok {
				out = append(out, envPair{e.Name, v})
			}
		}
	}
	for _, f := range c.EnvFrom {
		if f.ConfigMapRef == nil || cms == nil {
			continue
		}
		data := cms[ns+"/"+f.ConfigMapRef.Name]
		keys := make([]string, 0, len(data))
		for k := range data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, envPair{k, data[k]})
		}
	}
	return out
}

func envDeps(containers []containerEnv, workloadNs string, services map[string]bool, cms map[string]map[string]string) envDepsResult {
	out := envDepsResult{DependsOn: []dependency{}, ExternalHosts: []hostVia{}, Unresolved: []hostVia{}}
	seen := map[string]bool{}
	for _, c := range containers {
		for _, p := range c.pairs(workloadNs, cms) {
			for _, host := range hostsIn(p.value) {
				m := matchHost(host, workloadNs, services, hostishName.MatchString(p.name))
				if m.Kind == "" {
					continue
				}
				target := host
				if m.Kind == "service" {
					target = m.Namespace + "/" + m.Name
				}
				if key := m.Kind + "\x00" + p.name + "\x00" + target; !seen[key] {
					seen[key] = true
					out.add(m, host, p.name)
				}
			}
		}
	}
	return out
}

func (o *envDepsResult) add(m hostMatch, host, via string) {
	switch m.Kind {
	case "service":
		role := "app"
		if telemetryEnv.MatchString(via) || telemetrySvc.MatchString(m.Name) {
			role = "telemetry"
		}
		o.DependsOn = append(o.DependsOn, dependency{m.Name, m.Namespace, via, role})
	case "external":
		o.ExternalHosts = append(o.ExternalHosts, hostVia{host, via})
	default:
		o.Unresolved = append(o.Unresolved, hostVia{host, via})
	}
}

func configMapRefs(containers []containerEnv, workloadNs string) []string {
	refs := []string{}
	add := func(name string) {
		if r := workloadNs + "/" + name; !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	for _, c := range containers {
		for _, e := range c.Env {
			if e.ValueFrom != nil && e.ValueFrom.ConfigMapKeyRef != nil {
				add(e.ValueFrom.ConfigMapKeyRef.Name)
			}
		}
		for _, f := range c.EnvFrom {
			if f.ConfigMapRef != nil {
				add(f.ConfigMapRef.Name)
			}
		}
	}
	return refs
}
