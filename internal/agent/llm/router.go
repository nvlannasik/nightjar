package llm

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/llm/backend"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Router holds several backends and picks one per call. Failover is up-only for QUALITY: light may
// escalate into heavy, and heavy never descends because a backend answered badly (a weak model
// fails by answering confidently). It descends for one reason only: every heavy failure is
// credit or a refused key (descend=credit). A backend may sit in both lanes; the chain is deduped.
type Router struct {
	backends     map[string]backend.Backend
	heavy, light []string
	models       map[string]string
	health       *Health
	descend      bool

	mu          sync.Mutex
	lastFailure map[string]BackendFailure
}

// NewRouter validates the chains. descend is "credit" (or "") or "never"; a nil health gets the
// defaults (2 failures, 120 s).
func NewRouter(backends map[string]backend.Backend, heavy, light []string, models map[string]string, h *Health, descend string) (*Router, error) {
	if len(heavy) == 0 {
		return nil, fmt.Errorf("router needs a non-empty heavy chain")
	}
	for _, n := range slices.Concat(heavy, light) {
		if backends[n] == nil {
			return nil, fmt.Errorf(`router route references unknown backend "%s"`, n)
		}
	}
	if descend != "" && descend != "credit" && descend != "never" {
		return nil, fmt.Errorf(`router descend must be credit or never, got "%s"`, descend)
	}
	if h == nil {
		h = NewHealth(2, 120*time.Second, time.Now)
	}
	return &Router{backends: backends, heavy: heavy, light: light, models: models, health: h,
		descend: descend != "never", lastFailure: map[string]BackendFailure{}}, nil
}

// chain: no route context means heavy.
func (r *Router) chain(rc *RouteContext) ([]string, string) {
	if rc == nil || rc.Route != RouteLight || rc.Escalated() { // anything but "light" fails safe to heavy
		return r.heavy, RouteHeavy
	}
	names := slices.Clone(r.light)
	for _, n := range r.heavy {
		if !slices.Contains(r.light, n) {
			names = append(names, n)
		}
	}
	return names, RouteLight
}

// descent is the light backends a heavy chain may go on to when the heavy ones cannot be paid or authorised.
func (r *Router) descent(primary []string, route string) []string {
	if route != RouteHeavy || !r.descend {
		return nil
	}
	var out []string
	for _, n := range r.light {
		if !slices.Contains(primary, n) {
			out = append(out, n)
		}
	}
	return out
}

// descentReason is non-empty only when EVERY heavy failure was money or a key: a heavy backend
// that timed out or answered badly says nothing about whether a weaker model should answer.
func descentReason(failures []BackendFailure) string {
	if len(failures) == 0 {
		return ""
	}
	credit, auth := false, false
	for _, f := range failures {
		switch f.Kind {
		case KindCredit:
			credit = true
		case KindAuth:
			auth = true
		default:
			return ""
		}
	}
	switch {
	case credit && auth:
		return "heavy out of credit / key refused"
	case auth:
		return "heavy key refused"
	}
	return "heavy out of credit"
}

type run struct {
	msgs   []wire.Message
	tools  []wire.ToolDefinition
	system string
	log    *slog.Logger
	usable map[string]bool
}

// ask calls one backend; a malformed ANSWER (never a thrown error: a timeout already cost its full
// wait, a dead backend answers the same way twice) from the last usable backend in its lane gets
// one more ask before the investigation is thrown away.
func (r *Router) ask(ctx context.Context, name string, rest []string, u *run) (wire.Response, *answerFailure, error) {
	b := r.backends[name]
	res, err := b.Chat(ctx, u.msgs, u.tools, u.system)
	if err != nil {
		return res, nil, err
	}
	f := failureOf(res, u.tools)
	if f != nil && !slices.ContainsFunc(rest, func(n string) bool { return u.usable[n] }) {
		u.log.Warn(fmt.Sprintf("[llm-router] backend=%s: %s — nothing left to fail over to, asking it once more", name, f.reason))
		if res, err = b.Chat(ctx, u.msgs, u.tools, u.system); err != nil {
			return res, nil, err
		}
		f = failureOf(res, u.tools)
	}
	return res, f, nil
}

// Chat implements Client.
func (r *Router) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (Response, error) {
	rc := RouteOf(ctx)
	primary, route := r.chain(rc)
	fallback := r.descent(primary, route)
	names := slices.Concat(primary, fallback)
	u := &run{msgs: msgs, tools: tools, system: system, log: logger.FromContext(ctx), usable: r.health.Usable(names)}
	var failures []BackendFailure
	var last error
	descended := ""
	for i, name := range names {
		if i >= len(primary) && descended == "" {
			if descended = descentReason(failures); descended == "" {
				break
			}
			u.log.Warn(fmt.Sprintf("[llm-router] every heavy backend is %s — descending to the light backends (%s)",
				strings.TrimPrefix(descended, "heavy "), strings.Join(fallback, ", ")))
		}
		if !u.usable[name] {
			u.log.Info(fmt.Sprintf("[llm-router] skipping backend=%s — cooling off after repeated failures", name))
			failures = append(failures, r.skipped(name))
			continue
		}
		u.log.Info(fmt.Sprintf("[llm-router] route=%s backend=%s attempt=%d/%d", route, name, i+1, len(names)))
		lane := names
		if i < len(primary) {
			lane = primary
		}
		res, af, err := r.ask(ctx, name, lane[i+1:], u)
		if err == nil && af == nil {
			r.health.Succeeded(name)
			// sticky only when we actually crossed into the heavy tier, not on a lateral hop
			if route == RouteLight && i >= len(r.light) && rc != nil {
				rc.escalate()
			}
			return r.answer(res, name, route, descended), nil
		}
		var f BackendFailure
		f, last = r.fail(ctx, name, err, af, u.log)
		failures = append(failures, f)
		if ctx.Err() != nil { // the caller gave up: the rest of the chain would be asked for nothing
			break
		}
		r.noteFailure(name, f.reasonOf(err, af), u.log)
	}
	u.log.Error("[llm-router] all backends failed on the " + route + " chain")
	return Response{}, &AllBackendsFailedError{Route: route, Failures: failures, Cause: last}
}

func (f BackendFailure) reasonOf(err error, af *answerFailure) string {
	if err != nil {
		return err.Error()
	}
	return af.reason
}

func (r *Router) answer(res wire.Response, name, route, descended string) Response {
	out := Response{Response: res, Backend: name, Route: route, Model: r.models[name]}
	if descended != "" {
		out.Route, out.Descended = RouteLight, descended
	}
	return out
}

// fail logs and records one failed attempt (thrown error or malformed answer).
func (r *Router) fail(ctx context.Context, name string, err error, af *answerFailure, log *slog.Logger) (BackendFailure, error) {
	var f BackendFailure
	var cause error
	switch {
	case err != nil:
		log.Warn(fmt.Sprintf("[llm-router] backend=%s threw: %s", name, err))
		f, cause = BackendFailure{name, ClassifyFailure(err.Error()), OneLine(err, defaultOneLine)}, err
	case af.toolChannelDead:
		log.Warn(fmt.Sprintf("[llm-router] backend=%s: %s — its tool-call channel is not working. Check the backend's tool-call parser (vLLM: --enable-auto-tool-choice --tool-call-parser) and toOpenAIMessages", name, af.reason))
		f, cause = BackendFailure{name, ClassifyFailure(af.reason), OneLine(fmt.Errorf("%s", af.reason), defaultOneLine)}, fmt.Errorf("%s: %s", name, af.reason)
	default:
		log.Warn(fmt.Sprintf("[llm-router] backend=%s failed: %s", name, af.reason))
		f, cause = BackendFailure{name, ClassifyFailure(af.reason), OneLine(fmt.Errorf("%s", af.reason), defaultOneLine)}, fmt.Errorf("%s: %s", name, af.reason)
	}
	if ctx.Err() == nil { // a caller's cancel says nothing about the backend: keep its real last failure
		r.mu.Lock()
		r.lastFailure[name] = f
		r.mu.Unlock()
	}
	return f, cause
}

// skipped says WHY a cooling backend was not asked, or a person reads "all backends failed" with nothing after it.
func (r *Router) skipped(name string) BackendFailure {
	r.mu.Lock()
	prev, ok := r.lastFailure[name]
	r.mu.Unlock()
	if !ok {
		return BackendFailure{name, KindUnavailable, "cooling off after repeated failures"}
	}
	prev.Summary += " (not retried yet)"
	return prev
}

func (r *Router) noteFailure(name, reason string, log *slog.Logger) {
	terminal := IsTerminalFailure(reason)
	cooloff := r.health.Failed(name, terminal)
	if cooloff <= 0 {
		return
	}
	why := fmt.Sprintf("%d consecutive failures", r.health.Threshold())
	if terminal {
		why = "credentials or quota, which a retry cannot fix"
	}
	log.Warn(fmt.Sprintf("[llm-router] backend=%s benched for %ds — %s", name, int(cooloff.Seconds()+0.5), why))
}
