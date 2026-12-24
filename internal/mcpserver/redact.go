package mcpserver

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/nvlannasik/nightjar/pkg/redact"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Secret VALUES out of a tool result before it leaves the cluster. Port of
// devops-mcp-server/src/utils/redact/index.ts; the text patterns also mirror
// devops-ai-agent/src/replay/redact.ts (a pattern added on one side belongs on the other).
// Pattern matching is evadable by construction: defence in depth, not a guarantee.
const mask = "[REDACTED]"

// A JSON key that ENDS in a secret word (DB_PASSWORD, clientSecret) is redact.SecretName, the one rule the agent's
// API shares. Not secretName, secretKeyRef or tokenTTL: those name or describe a secret rather than hold one. An env
// var's value is judged by its name AND the value (redact.SecretValue): DB_PASSWORD_OLD is hidden, MAX_TOKENS=4096 not.
var (
	allDigits = regexp.MustCompile(`^\d+$`)
)

type pattern struct {
	re *regexp.Regexp
	// replace gets the submatches (index 0 = whole match); "" with ok=false keeps the match.
	replace func(g []string) (string, bool)
}

func always([]string) (string, bool) { return mask, true }

var patterns = []pattern{
	// JWT, then dotless base64 JSON (cloudflared), Bearer, AWS key id, URL password, CLI flags, key=value
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), always},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9+/_-]{30,}={0,2}`), always},
	{regexp.MustCompile(`(?i)\b(Bearer)[\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]+[A-Za-z0-9\-._~+/]{12,}=*`), func(g []string) (string, bool) { return g[1] + " " + mask, true }},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), always},
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}/:@]+):([^\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}/@]+)@`), func(g []string) (string, bool) { return g[1] + ":" + mask + "@", true }},
	{
		regexp.MustCompile(`(?i)(--(?:password|passwd|requirepass|secret|client-secret|token|access-token|api-key|access-key)\b)([\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]*=[\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]*|[\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]+)([^\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}"'&,;}\]]+)`),
		func(g []string) (string, bool) {
			if jsLen(g[3]) < 6 || g[3][0] == '-' || g[3][0] == '[' {
				return "", false
			}
			return g[1] + g[2] + mask, true
		},
	},
	{
		regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|client_secret|aws_secret_access_key|token|access_token|refresh_token|api[_-]?key|access[_-]?key)\b(["']?[\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]*[:=][\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]*["']?)([^\s\v\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}"'&,;}]+)`),
		func(g []string) (string, bool) {
			if jsLen(g[3]) < 6 || allDigits.MatchString(g[3]) || g[3][0] == '[' {
				return "", false
			}
			return g[1] + g[2] + mask, true
		},
	},
}

// jsLen is the UTF-16 length, which is what the TypeScript thresholds count.
func jsLen(s string) int { return len(utf16.Encode([]rune(s))) }

type redactor struct{ hits int }

func (r *redactor) text(s string) string {
	for _, p := range patterns {
		var out []byte
		last := 0
		for _, m := range p.re.FindAllStringSubmatchIndex(s, -1) {
			g := make([]string, len(m)/2)
			for i := range g {
				if m[2*i] >= 0 {
					g[i] = s[m[2*i]:m[2*i+1]]
				}
			}
			rep, ok := p.replace(g)
			if !ok {
				continue
			}
			r.hits++
			out = append(append(out, s[last:m[0]]...), rep...)
			last = m[1]
		}
		if last > 0 {
			s = string(append(out, s[last:]...))
		}
	}
	return s
}

// maskValue masks a string of 6+ characters that is not all digits; anything else is walked.
func (r *redactor) maskValue(v any) any {
	if s, ok := v.(string); ok && jsLen(s) >= 6 && !allDigits.MatchString(s) {
		r.hits++
		return mask
	}
	return r.walk(v)
}

func (r *redactor) walk(v any) any {
	switch x := v.(type) {
	case string:
		return r.text(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			if prev, ok := prevString(x, i); ok && flagTakes(prev, e) {
				out[i] = r.maskValue(e)
			} else if m, ok := r.flagEq(e); ok {
				out[i] = m
			} else {
				out[i] = r.walk(e)
			}
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		secretEnv := envSecret(x["name"], x)
		for k, e := range x {
			out[k] = r.field(k, e, secretEnv)
		}
		return out
	case *orderedObj:
		out := &orderedObj{keys: x.keys, vals: make(map[string]any, len(x.vals))}
		secretEnv := envSecret(x.vals["name"], x.vals)
		for _, k := range x.keys {
			out.vals[k] = r.field(k, x.vals[k], secretEnv)
		}
		return out
	}
	return r.walkTyped(v)
}

// walkTyped handles Go values outside the decoded-JSON shape (structs, []string, map[string]string):
// marshal, decode in order, walk. Fails closed: an unmarshalable value is masked whole.
func (r *redactor) walkTyped(v any) any {
	switch v.(type) {
	case nil, bool, float64, json.Number:
		return v
	}
	b, err := response.Marshal(v)
	if err != nil {
		r.hits++
		return mask
	}
	tree, err := decodeOrdered(b)
	if err != nil {
		r.hits++
		return mask
	}
	return r.walk(tree)
}

// flagShape is a flag as written: one or two dashes and a name with no space in it. "- connection to the token
// service refused" is a log line that starts with a dash, and its next element is not a value.
var flagShape = regexp.MustCompile(`^--?[^\s-]\S*$`)

// flagTakes: prev is a bare flag (--requirepass) and the element after it is a value redact.SecretValue says is a
// secret: a container's args, not any array (a log line is no argument list).
func flagTakes(prev string, v any) bool {
	val, ok := v.(string)
	if !ok || !flagShape.MatchString(prev) || strings.Contains(prev, "=") || strings.HasPrefix(val, "-") {
		return false
	}
	return redact.SecretValue(strings.TrimLeft(prev, "-"), val)
}

// flagEq is `--flag=value` whose value redact.SecretValue says is a secret.
func (r *redactor) flagEq(e any) (any, bool) {
	s, ok := e.(string)
	if !ok || !strings.HasPrefix(s, "-") {
		return nil, false
	}
	name, val, eq := strings.Cut(s, "=")
	if !eq || !redact.SecretValue(strings.TrimLeft(name, "-"), val) || jsLen(val) < 6 || allDigits.MatchString(val) {
		return nil, false
	}
	r.hits++
	return name + "=" + mask, true
}

func prevString(a []any, i int) (string, bool) {
	if i == 0 {
		return "", false
	}
	s, ok := a[i-1].(string)
	return s, ok
}

// env: [{ name: "DB_PASSWORD", value: "…" }]
func envSecret(name any, o map[string]any) bool {
	s, ok := name.(string)
	_, hasValue := o["value"]
	v, _ := o["value"].(string)
	return ok && hasValue && redact.SecretValue(s, v)
}

func (r *redactor) field(k string, v any, secretEnv bool) any {
	if (secretEnv && k == "value") || redact.SecretName(k) {
		return r.maskValue(v)
	}
	return r.walk(v)
}

// Redact walks decoded-JSON values (maps, slices, strings) and returns the masked copy and how
// many values were masked. Other Go values are marshalled and walked (map keys come back sorted; Invoke
// uses redactJSON on the marshalled result, which keeps the handler's key order).
func Redact(v any) (out any, hits int) {
	r := &redactor{}
	out = r.walk(v)
	return out, r.hits
}

// RedactString masks the secret patterns in a string.
func RedactString(s string) string { return (&redactor{}).text(s) }

// redactJSON masks a marshalled tool result, keeping its key order; unchanged input is returned
// as is (same bytes).
func redactJSON(b []byte) ([]byte, int, error) {
	if !mayHoldSecret(b) {
		return b, 0, nil
	}
	tree, err := decodeOrdered(b)
	if err != nil {
		return nil, 0, err
	}
	r := &redactor{}
	out := r.walk(tree)
	if r.hits == 0 {
		return b, 0, nil
	}
	enc, err := response.Marshal(out)
	return enc, r.hits, err
}
