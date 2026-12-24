package llm

import (
	"errors"
	"fmt"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm/backend"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

const maxBackends = 20

// Kinds a backend may declare.
const (
	KindClaude  = "claude"
	KindOpenAI  = "openai-compatible"
	KindPrivate = "private-llm"
)

var kinds = []string{KindClaude, KindOpenAI, KindPrivate}

// Spec is one LLM_BACKEND_<N>_* group. ContextTokens and MaxTokens are 0 when unset.
type Spec struct {
	Name, Kind, Model, BaseURL, APIKey, RequestQueue string
	ContextTokens, MaxTokens                         int
}

// Registry is the parsed backends plus the heavy and light routes (backend names).
type Registry struct {
	Backends     []Spec
	Heavy, Light []string
}

// RouterRegistry is the registry when the provider is router, else nil.
func RouterRegistry(provider string, getenv func(string) string) (*Registry, error) {
	if provider != "router" {
		return nil, nil
	}
	r, err := ParseRegistry(getenv)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// UsesWorker reports whether anything sends work to the llm-worker: a private-llm backend (the single
// provider or one in the router) or GitOps in worker mode. The agent builds its SQS dispatcher on this, and the
// topology page shows the worker as configured on it: one predicate, so the page cannot disagree.
func UsesWorker(cfg config.Config, routes *Registry) bool {
	if cfg.LLM.Provider == KindPrivate || (cfg.Gitops.Enabled && cfg.Gitops.Mode != "in-process") {
		return true
	}
	if routes != nil {
		for _, b := range routes.Backends {
			if b.Kind == KindPrivate {
				return true
			}
		}
	}
	return false
}

func splitNames(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = jsstr.Trim(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// positiveInt: unset is 0; anything but a positive safe integer is an error, never a silent default.
func positiveInt(getenv func(string) string, i int, field string) (int, error) {
	k := "LLM_BACKEND_" + strconv.Itoa(i) + "_" + field
	raw := jsstr.Trim(getenv(k))
	if raw == "" {
		return 0, nil
	}
	n, ok := jsNumber(raw)
	if !ok || n != math.Trunc(n) || n <= 0 || n > 1<<53-1 {
		return 0, fmt.Errorf("%s must be a positive integer, got %s", k, jsQuote(raw))
	}
	return int(n), nil
}

func assertFields(s Spec, i int) error {
	var missing []string
	if s.Kind == KindClaude || s.Kind == KindOpenAI {
		if s.Model == "" {
			missing = append(missing, "MODEL")
		}
		if s.APIKey == "" {
			missing = append(missing, "KEY")
		}
	}
	if s.Kind == KindOpenAI && s.BaseURL == "" {
		missing = append(missing, "BASE_URL")
	}
	if len(missing) == 0 {
		return nil
	}
	for j, m := range missing {
		missing[j] = "LLM_BACKEND_" + strconv.Itoa(i) + "_" + m
	}
	return fmt.Errorf("LLM backend %d (kind=%s) is missing %s", i, s.Kind, strings.Join(missing, ", "))
}

// ParseRegistry fails at boot on every misconfiguration, so an env typo is a pod that refuses to
// start rather than the first alert of the day failing. Texts are the TS ones.
func ParseRegistry(getenv func(string) string) (Registry, error) {
	var backends []Spec
	last := 0
	for i := 1; i <= maxBackends; i++ {
		s, set, err := parseSpec(getenv, i, last, backends)
		if err != nil {
			return Registry{}, err
		}
		if set {
			backends = append(backends, s)
			last = i
		}
	}
	if len(backends) == 0 {
		return Registry{}, fmt.Errorf("LLM_PROVIDER=router requires at least LLM_BACKEND_1_NAME")
	}
	heavy, light := splitNames(getenv("LLM_ROUTE_HEAVY")), splitNames(getenv("LLM_ROUTE_LIGHT"))
	if err := checkRoutes(backends, heavy, light); err != nil {
		return Registry{}, err
	}
	if err := checkPrivateQueues(backends); err != nil {
		return Registry{}, err
	}
	return Registry{Backends: backends, Heavy: heavy, Light: light}, nil
}

func parseSpec(getenv func(string) string, i, last int, have []Spec) (Spec, bool, error) {
	n := strconv.Itoa(i)
	get := func(f string) string { return jsstr.Trim(getenv("LLM_BACKEND_" + n + "_" + f)) }
	name := get("NAME")
	if name == "" {
		return Spec{}, false, nil
	}
	if i > last+1 {
		return Spec{}, false, fmt.Errorf("LLM_BACKEND_%d_NAME is set but LLM_BACKEND_%d_NAME is missing — backend indices must be contiguous starting at 1", i, last+1)
	}
	kind := get("KIND")
	if !slices.Contains(kinds, kind) {
		// TS prints "unset" only for an unset var; getenv cannot tell unset from blank, so both print it.
		if kind == "" {
			kind = "unset"
		}
		return Spec{}, false, fmt.Errorf("LLM_BACKEND_%d_KIND must be one of %s (got %s)", i, strings.Join(kinds, ", "), kind)
	}
	if slices.ContainsFunc(have, func(b Spec) bool { return b.Name == name }) {
		return Spec{}, false, fmt.Errorf("duplicate LLM backend name \"%s\" at index %d", name, i)
	}
	s := Spec{Name: name, Kind: kind, Model: get("MODEL"), BaseURL: get("BASE_URL"), APIKey: get("KEY"), RequestQueue: get("REQUEST_QUEUE")}
	var err error
	if s.ContextTokens, err = positiveInt(getenv, i, "CONTEXT_TOKENS"); err != nil {
		return Spec{}, false, err
	}
	if s.MaxTokens, err = positiveInt(getenv, i, "MAX_TOKENS"); err != nil {
		return Spec{}, false, err
	}
	if err := assertFields(s, i); err != nil {
		return Spec{}, false, err
	}
	return s, true, nil
}

func checkRoutes(backends []Spec, heavy, light []string) error {
	if len(heavy) == 0 {
		return fmt.Errorf("LLM_ROUTE_HEAVY is required when LLM_PROVIDER=router")
	}
	for _, n := range slices.Concat(heavy, light) {
		if !slices.ContainsFunc(backends, func(b Spec) bool { return b.Name == n }) {
			return fmt.Errorf("LLM_ROUTE_* references unknown backend \"%s\"", n)
		}
	}
	// A backend may serve both lanes (the router dedupes the chain); a repeat inside one lane is a mistake.
	if n, ok := firstRepeat(heavy); ok {
		return fmt.Errorf("backend \"%s\" is repeated in LLM_ROUTE_HEAVY", n)
	}
	if n, ok := firstRepeat(light); ok {
		return fmt.Errorf("backend \"%s\" is repeated in LLM_ROUTE_LIGHT", n)
	}
	return nil
}

func firstRepeat(names []string) (string, bool) {
	for i, n := range names {
		if slices.Contains(names[i+1:], n) { // the first name, in order, that repeats
			return n, true
		}
	}
	return "", false
}

// checkPrivateQueues: with two or more private-llm backends each names its own FIFO queue, or the
// route is a coin flip between workers and the symptom reads as a bad answer.
func checkPrivateQueues(backends []Spec) error {
	var priv []Spec
	for _, b := range backends {
		if b.Kind == KindPrivate {
			priv = append(priv, b)
		}
	}
	if len(priv) < 2 {
		return nil
	}
	owner := map[string]string{}
	for _, b := range priv {
		i := slices.IndexFunc(backends, func(x Spec) bool { return x.Name == b.Name }) + 1
		if b.RequestQueue == "" {
			names := make([]string, len(priv))
			for j, p := range priv {
				names[j] = p.Name
			}
			return fmt.Errorf("LLM_BACKEND_%d_REQUEST_QUEUE is required: %d private-llm backends (%s) each need their own SQS request queue, one per worker. With one private-llm the global SQS_REQUEST_QUEUE_NAME is enough.", i, len(priv), strings.Join(names, ", "))
		}
		if !strings.HasSuffix(b.RequestQueue, ".fifo") {
			return fmt.Errorf("LLM_BACKEND_%d_REQUEST_QUEUE must be a FIFO queue name ending in \".fifo\", got %s", i, jsQuote(b.RequestQueue))
		}
		if taken, ok := owner[b.RequestQueue]; ok {
			return fmt.Errorf("LLM backends \"%s\" and \"%s\" both read SQS request queue \"%s\" — one queue per model, or the router cannot choose between them", taken, b.Name, b.RequestQueue)
		}
		owner[b.RequestQueue] = b.Name
	}
	return nil
}

// BuildDeps is what the backend clients share.
type BuildDeps struct {
	HTTP             *http.Client
	Dispatcher       *sqsrpc.Dispatcher
	SQS              config.LLMSQS
	DefaultMaxTokens int                 // MAX_TOKENS, for a backend with none of its own
	Effort           string              // LLM_EFFORT, Claude only
	Getenv           func(string) string // reads the router's LLM_BACKEND_* registry; nil is os.Getenv
	DirectOnly       bool                // leave out private-llm backends (a command that runs beside the live agent)
}

// BuildBackends builds one client per spec, keyed by name.
func BuildBackends(specs []Spec, d BuildDeps) map[string]backend.Backend {
	out := make(map[string]backend.Backend, len(specs))
	for _, s := range specs {
		max := s.MaxTokens
		if max == 0 {
			max = d.DefaultMaxTokens
		}
		switch s.Kind {
		case KindClaude:
			out[s.Name] = scrub(backend.NewClaude(backend.ClaudeOptions{APIKey: s.APIKey, Model: s.Model, MaxTokens: max, Effort: d.Effort, HTTP: d.HTTP}), s.APIKey, "", "")
		case KindOpenAI:
			out[s.Name] = scrub(backend.NewOpenAI(backend.OpenAIOptions{BaseURL: s.BaseURL, APIKey: s.APIKey, Model: s.Model, MaxTokens: max, HTTP: d.HTTP}), s.APIKey, s.BaseURL, "")
		default:
			q := s.RequestQueue
			if q == "" {
				q = d.SQS.RequestQueue
			}
			out[s.Name] = scrub(backend.NewPrivate(d.Dispatcher, q, d.SQS.Timeout, max), "", "", q)
		}
	}
	return out
}

// ErrNoDirectBackend is a registry with nothing but private-llm backends.
var ErrNoDirectBackend = errors.New("no backend answers directly: every configured backend is private-llm, which needs the live agent's SQS response queue")

// Direct is the registry without its private-llm backends and their names in the routes. The light lane
// that has none left is empty (its calls then run the heavy chain); a heavy lane left empty takes the
// light one. ErrNoDirectBackend when nothing is left.
func (r Registry) Direct() (Registry, error) {
	var out Registry
	for _, b := range r.Backends {
		if b.Kind != KindPrivate {
			out.Backends = append(out.Backends, b)
		}
	}
	keep := func(names []string) (kept []string) {
		for _, n := range names {
			if slices.ContainsFunc(out.Backends, func(b Spec) bool { return b.Name == n }) {
				kept = append(kept, n)
			}
		}
		return kept
	}
	out.Heavy, out.Light = keep(r.Heavy), keep(r.Light)
	if len(out.Heavy) == 0 {
		out.Heavy, out.Light = out.Light, nil
	}
	if len(out.Heavy) == 0 {
		return Registry{}, ErrNoDirectBackend
	}
	return out, nil
}
