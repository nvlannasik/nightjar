package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// Credential-ish identifiers never leave the agent in clear (every backend: the external APIs and the
// private LLM alike). IPs, emails, AWS ARNs and account ids, and hostnames become stable tokens
// `<kind>-<6 hex of sha256(value)>` before a request is sent, and every token is restored in the
// response (text and tool_use inputs) before the loop sees it. Port of agent/llm/mask.ts: the same
// patterns, allowlists and hash, so one value is one token in both implementations. The system
// prompt and the tools are never touched (Anthropic caches the prompt as one byte-identical block).
//
// shortcut: pattern-based like the TS, so an identifier in an unusual shape gets through; it reduces
// what leaves, it is not a guarantee.

// reSpace is JS `\s` (Go's is ASCII only).
const reSpace = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

// ci spells a literal case-insensitively in ASCII only, as JS /i does without the u flag (Go's (?i)
// would also fold U+212A and U+017F into k and s).
func ci(lit string) string {
	var b strings.Builder
	for _, r := range lit {
		if r >= 'a' && r <= 'z' {
			b.WriteString("[" + string(r) + string(r-32) + "]")
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var (
	tokenRE = regexp.MustCompile(`\b(?:ip|email|arn|acct|host)-[0-9a-f]{6}\b`)
	arnRE   = regexp.MustCompile(`\b` + ci("arn:aws") + `[a-zA-Z-]*:[a-zA-Z0-9-]*:[a-zA-Z0-9-]*:\d{12}:[^` + reSpace + "\"'`" + `,)\]}]+`)
	emailRE = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,24}\b`)
	// Only in a context that says it is one: a bare 12-digit number is as likely a byte count.
	acctRE = regexp.MustCompile(`\b(` + ci("account") + `[` + reSpace + `_-]*(?:` + ci("id") + `)?["'` + reSpace + `:=]{0,4})(\d{12})\b`)
	ipv4RE = regexp.MustCompile(`\b(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(?:\.(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}\b`)
)

// A real TLD, so `status.renewalTime` and `metadata.name` are never mistaken for hosts. Generic TLDs
// here; any two letters is a ccTLD except the file extensions below.
var genericTLD = setOf("com net org io dev app cloud co ai me info biz xyz tech site online store page link live team tools run systems services email digital network host space pro tv")

var fileExt = setOf("md sh py rs pl cc so tf ps mk ts js go rb")

// Not secrets, and the model reasons with them: label/annotation domains and public registries.
var allowSuffix = strings.Fields("kubernetes.io k8s.io fluxcd.io helm.sh cert-manager.io prometheus.io grafana.com " +
	"ghcr.io docker.io quay.io gcr.io fluentbit.io github.com githubusercontent.com golang.org opentelemetry.io " +
	"k3s.io coreos.com cattle.io longhorn.io")

var internalSuffix = []string{".local", ".svc", ".internal", ".cluster", ".localhost", ".lan"}

func setOf(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

func hostToken(kind, value string, rev map[string]string) string {
	sum := sha256.Sum256([]byte(value))
	t := kind + "-" + hex.EncodeToString(sum[:])[:6]
	rev[t] = value
	return t
}

func isMaskableHost(host, tld string) bool {
	t := strings.ToLower(tld)
	if !(genericTLD[t] || (len(t) == 2 && !fileExt[t])) {
		return false
	}
	h := strings.ToLower(host)
	for _, s := range internalSuffix {
		if strings.HasSuffix(h, s) {
			return false
		}
	}
	for _, s := range allowSuffix {
		if h == s || strings.HasSuffix(h, "."+s) {
			return false
		}
	}
	return true
}

// MaskText masks one string; rev collects token -> original for the response.
func MaskText(text string, rev map[string]string) string {
	text = arnRE.ReplaceAllStringFunc(text, func(m string) string { return hostToken("arn", m, rev) })
	text = emailRE.ReplaceAllStringFunc(text, func(m string) string { return hostToken("email", m, rev) })
	text = replaceGroups(acctRE, text, func(g []string) string { return g[1] + hostToken("acct", g[2], rev) })
	text = ipv4RE.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasPrefix(m, "127.") || m == "0.0.0.0" { // loopback and unspecified identify nothing
			return m
		}
		return hostToken("ip", m, rev)
	})
	return maskHosts(text, rev)
}

func replaceGroups(re *regexp.Regexp, s string, f func(groups []string) string) string {
	var b strings.Builder
	last := 0
	for _, loc := range re.FindAllStringSubmatchIndex(s, -1) {
		g := make([]string, len(loc)/2)
		for i := range g {
			if loc[2*i] >= 0 {
				g[i] = s[loc[2*i]:loc[2*i+1]]
			}
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(f(g))
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// maskHosts is the TS HOST regex, `(?<![\w.@-])((?:label\.)+(tld))(?![\w-])`, by hand: RE2 has no
// lookarounds. A match may only start where the previous byte is not [\w.@-].
func maskHosts(text string, rev map[string]string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if isAlnum(text[i]) && (i == 0 || !(isAlnum(text[i-1]) || strings.IndexByte("_.@-", text[i-1]) >= 0)) {
			if end, tld := matchHost(text, i); end > 0 {
				if m := text[i:end]; isMaskableHost(m, tld) {
					b.WriteString(hostToken("host", m, rev))
				} else {
					b.WriteString(m)
				}
				i = end
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// matchHost returns the end of the match at i and its TLD, or 0. Labels are forced by the dots; the
// regex backtracks only over how many labels it takes (most first), and a TLD run that is too long or
// followed by [\w-] cannot be shortened into a match.
func matchHost(text string, i int) (int, string) {
	var afterDot []int
	for pos := i; ; {
		j := pos
		for j < len(text) && (isAlnum(text[j]) || text[j] == '-') {
			j++
		}
		if j >= len(text) || text[j] != '.' || j == pos || j-pos > 63 || !isAlnum(text[pos]) || !isAlnum(text[j-1]) {
			break
		}
		afterDot = append(afterDot, j+1)
		pos = j + 1
	}
	for k := len(afterDot); k >= 1; k-- {
		p := afterDot[k-1]
		n := 0
		for p+n < len(text) && isLetter(text[p+n]) {
			n++
		}
		if n < 2 || n > 24 {
			continue
		}
		if e := p + n; e == len(text) || !(isAlnum(text[e]) || text[e] == '_' || text[e] == '-') {
			return e, text[p:e]
		}
	}
	return 0, ""
}

func unmaskText(text string, rev map[string]string) string {
	return tokenRE.ReplaceAllStringFunc(text, func(t string) string {
		if v, ok := rev[t]; ok {
			return v
		}
		return t
	})
}

// deep maps every string in a JSON-shaped value, copying maps and slices (the caller's are never touched).
func deep(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deep(e, f)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deep(e, f)
		}
		return out
	case nil, bool, float64, float32, int, int64, json.Number:
		return v
	}
	// A typed container (map[string]string, []string, a struct): through JSON, so nothing slips past.
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var generic any
	if json.Unmarshal(raw, &generic) != nil {
		return v
	}
	return deep(generic, f)
}

// mapBlock is TS mapBlock: text, content, reasoning and input (deep). Never thinking, signature or data.
func mapBlock(b wire.ContentBlock, f func(string) string) wire.ContentBlock {
	b.Text, b.Content, b.Reasoning = f(b.Text), f(b.Content), f(b.Reasoning)
	if b.Input != nil {
		b.Input = deep(b.Input, f).(map[string]any)
	}
	return b
}

func mapBlocks(bs []wire.ContentBlock, f func(string) string) []wire.ContentBlock {
	if bs == nil {
		return nil
	}
	out := make([]wire.ContentBlock, len(bs))
	for i, b := range bs {
		out[i] = mapBlock(b, f)
	}
	return out
}

type masking struct{ inner Client }

// Masking wraps a client: masked on the way out, restored on the way back. It never mutates its input.
func Masking(inner Client) Client { return masking{inner} }

func (m masking) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (Response, error) {
	rev := map[string]string{}
	mask := func(s string) string { return MaskText(s, rev) }
	masked := make([]wire.Message, len(msgs))
	for i, msg := range msgs {
		masked[i] = wire.Message{Role: msg.Role, Content: wire.Content{Text: mask(msg.Content.Text), Blocks: mapBlocks(msg.Content.Blocks, mask)}}
	}
	res, err := m.inner.Chat(ctx, masked, tools, system)
	if err != nil {
		return res, err
	}
	res.Content = mapBlocks(res.Content, func(s string) string { return unmaskText(s, rev) })
	return res, nil
}
