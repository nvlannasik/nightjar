package guards

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Grounding: which resource names an answer asserts that no tool result ever showed. The dry-run
// guards the action; this guards the claim. Deliberately deterministic: the model invented the
// name, so it is the wrong witness to check it. A false positive posts an unsolicited warning into
// an incident thread nobody can silence, so every rule here is biased towards missing an invention.

// DNS-1123-ish, optionally namespace-qualified: what a Kubernetes object can be called. Queries,
// metrics, selectors, quantities and reason strings each fail this on a character they contain.
var k8sName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(?:/[a-z0-9][a-z0-9.-]*)?$`)

const minNameLength = 4

// notAName: an elided name (`payments-api-...`), an API group or a dotted field path (`requests.cpu`,
// dots without a hyphen), a manifest field path whose leaf has a hyphen (`resources.limits.ephemeral-storage`).
var (
	notAName     = regexp.MustCompile(`\.\.|\.(io|com|org|net|dev)$|^[^-]*\.[^-]*$|^(spec|status|metadata|resources|requests|limits|containers|template|env)\.`)
	threeLetters = regexp.MustCompile(`[a-z]{3}`)
)

// scopeLabels are labels our own RCA format writes; k8sVocabulary is Kubernetes' own words shaped
// like a name (`docker-registry` is a Secret type). Add a word only when it has been observed.
var (
	scopeLabels   = map[string]bool{"cluster-wide": true}
	k8sVocabulary = map[string]bool{"docker-registry": true}
)

func looksLikeIdentifier(name string) bool {
	return len(name) >= minNameLength && threeLetters.MatchString(name) && strings.ContainsAny(name, "-./") &&
		!notAName.MatchString(name) && !scopeLabels[name] && !k8sVocabulary[name]
}

// backtickSpans is JS matchAll(/`([^`\n]{1,120})`/g): the window is 120 UTF-16 units. A span over
// it fails at that opener, and the scan resumes one character on, so its closer opens the next.
func backtickSpans(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		j := i + 1
		for j < len(s) && s[j] != '`' && s[j] != '\n' {
			j++
		}
		if j < len(s) && s[j] == '`' && j > i+1 && jsstr.Len16(s[i+1:j]) <= 120 {
			out = append(out, s[i+1:j])
			i = j + 1
		} else {
			i++
		}
	}
	return out
}

// CitedNames is the names the answer asserts, namespace-qualified ones split into their parts, each
// once, in cited order. Names, not pairs: a workload seen in namespace A grounds one in namespace B.
func CitedNames(answer string) []string {
	var out []string
	seen := map[string]bool{}
	for _, inner := range backtickSpans(answer) {
		token := jsstr.Trim(inner)
		if !k8sName.MatchString(token) {
			continue
		}
		for _, part := range strings.Split(token, "/") {
			if looksLikeIdentifier(part) && !seen[part] {
				seen[part] = true
				out = append(out, part)
			}
		}
	}
	return out
}

// ObservedText is what the investigation went and looked at, lowercased: every tool RESULT and
// every tool ARGUMENT (a tool scoped to a namespace does not repeat it in its body), plus the alert
// payload `trigger` (Alertmanager wrote it, so it is evidence). Assistant text is excluded: prose
// is where the invention lands, and letting it count would let one hallucination confirm the next.
func ObservedText(history []wire.Message, trigger string) string {
	parts := []string{trigger}
	for _, m := range history {
		if m.Content.Blocks == nil {
			continue
		}
		for _, b := range m.Content.Blocks {
			switch b.Type {
			case "tool_result":
				parts = append(parts, b.Content)
			case "tool_use":
				if b.Input != nil {
					j, _ := response.Marshal(b.Input)
					parts = append(parts, string(j))
				}
			}
		}
	}
	return strings.ToLower(strings.Join(parts, "\n"))
}

// isGrounded: the name appears as its own identifier. A trailing `-` is allowed (a Deployment is
// only ever seen as its pods' prefix, `checkout-gateway-6b747db7c9-zwdcv`); a trailing letter or
// digit is not (`order-service` is a plain prefix of `order-services-svc`). This is the JS
// (?<![a-z0-9.-])name(?![a-z0-9.]) as two boundary checks.
func isGrounded(name, observed string) bool {
	for from := 0; from < len(observed); {
		i := strings.Index(observed[from:], name)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(name)
		before := i == 0 || !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789.-", rune(observed[i-1]))
		after := end == len(observed) || !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789.", rune(observed[end]))
		if before && after {
			return true
		}
		from = i + 1
	}
	return false
}

// GroundingGaps is the names asserted in answer that no tool result in history ever returned, in
// cited order.
func GroundingGaps(answer string, history []wire.Message, trigger string) []string {
	names := CitedNames(answer)
	if len(names) == 0 {
		return nil
	}
	observed := ObservedText(history, trigger)
	var gaps []string
	for _, n := range names {
		if !isGrounded(n, observed) {
			gaps = append(gaps, n)
		}
	}
	return gaps
}
