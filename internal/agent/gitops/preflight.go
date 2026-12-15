package gitops

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// Pre-merge checks on a GitOps PR (agent/gitops/preflight.ts). A PR the agent opens is merged by a
// person, sometimes hours after the card was approved, and the PR said nothing about the state it
// was opened into: the workload now, what is firing on it, recent commits to the same HelmRelease,
// whether Flux will apply the merge at all, and what the PR's own change would do.
//
// INFORMATIVE ONLY — nothing here blocks the PR: a check that could refuse it now would be a second
// approval gate with no human in it. Each read has its own timeout and a failure is `unknown`.

// PreflightDeps are the sources of the checks.
type PreflightDeps struct {
	Tools mcpclient.Tools
	// Client serves the history read; nil = no GitOps bridge, so there is no git check.
	Client Client
	// Reg and the ctx's cluster guard the history read: off the local cluster an unresolved overlay
	// is never read at the worker's default prefix (OverlayRefusal).
	Reg cluster.Registry
	// ImageExists answers a registry lookup; nil = the real one over HTTP.
	ImageExists func(ctx context.Context, image string) ImageAnswer
	HTTP        *http.Client
	Timeout     time.Duration // per read; 0 = 10 s
	Now         func() time.Time
}

// Workload is what the PR changes, as the pod listing names it.
type Workload struct{ Namespace, Name string }

// PreflightCard is what the checks are about. Workload nil = the live reads are skipped. PathPrefix
// "" = the overlay did not resolve (or is the worker's default, on the local cluster). Container and
// Changes are the PR's own edit; a revert has none.
type PreflightCard struct {
	Workload    *Workload
	HelmRelease sqsgitops.HelmRef
	PathPrefix  string
	Container   string
	Changes     []sqsgitops.Change
}

// PreflightChecks runs every check in parallel, each bounded, and never fails: a source that cannot
// be read is `unknown`. The result keeps the TS order: pods, alerts, the PR's own changes, Flux, git.
func PreflightChecks(ctx context.Context, d PreflightDeps, card PreflightCard) []sqsgitops.Check {
	var jobs []func(context.Context) sqsgitops.Check
	if w := card.Workload; w != nil {
		jobs = append(jobs,
			d.tool("Workload now", "k8s_list_pods", map[string]any{"namespace": w.Namespace}, func(raw string) sqsgitops.Check { return PodsCheck(raw, w.Name) }),
			d.tool("Firing alerts", "alertmanager_get_alerts", map[string]any{}, func(raw string) sqsgitops.Check { return AlertsCheck(raw, w.Namespace, w.Name) }))
	}
	for _, ch := range card.Changes {
		if ch.Field == "limits.memory" && card.Workload != nil && card.Container != "" {
			w, container := *card.Workload, card.Container
			jobs = append(jobs, d.tool("Memory limit vs peak", "prometheus_query", map[string]any{"query": PeakQuery(w.Namespace, w.Name, container)},
				func(raw string) sqsgitops.Check { return MemoryCheck(raw, ch, container) }))
		}
		if image, isStr := ch.To.(string); ch.Field == "image" && isStr && image != "" {
			jobs = append(jobs, d.image(image))
		}
	}
	hr := card.HelmRelease
	jobs = append(jobs, d.tool("Flux release", "k8s_get_custom_resources", withArgs(FluxHelmRelease, hr), func(raw string) sqsgitops.Check { return FluxReleaseCheck(raw, hr) }))
	if d.Client != nil {
		jobs = append(jobs, d.history(card))
	}
	out := make([]sqsgitops.Check, len(jobs))
	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = job(ctx)
		}()
	}
	wg.Wait()
	return out
}

func (d PreflightDeps) timeout() time.Duration {
	if d.Timeout > 0 {
		return d.Timeout
	}
	return 10 * time.Second
}

// unread is the `unknown` a failed or silent source becomes; why is TS's `why`: the message cut to 120.
func (d PreflightDeps) unread(name string, err error) sqsgitops.Check {
	msg := err.Error()
	if errors.Is(err, safe.ErrTimeout) {
		msg = "no answer in " + strconv.FormatFloat(d.timeout().Seconds(), 'f', -1, 64) + "s"
	}
	return check(name, "unknown", "not read: "+jsstr.Cut16(msg, 120))
}

// read bounds one source and turns its failure into `unknown`. Every job is a read, so the whole
// goroutine is guarded: a panic in the source or in the check built from it is that check's `unknown`.
func read[T any](d PreflightDeps, name string, fn func(context.Context) (T, error), then func(T) sqsgitops.Check) func(context.Context) sqsgitops.Check {
	return func(ctx context.Context) (c sqsgitops.Check) {
		v, err := safe.Within(ctx, d.timeout(), fn)
		if err == nil {
			err = safe.Call(ctx, name, func() error { c = then(v); return nil })
		}
		if err != nil {
			return d.unread(name, err)
		}
		return c
	}
}

func (d PreflightDeps) tool(name, tool string, args map[string]any, then func(string) sqsgitops.Check) func(context.Context) sqsgitops.Check {
	return read(d, name, func(c context.Context) (string, error) { return d.Tools.CallTool(c, tool, args) }, then)
}

func (d PreflightDeps) image(image string) func(context.Context) sqsgitops.Check {
	ask := d.ImageExists
	if ask == nil {
		ask = func(c context.Context, img string) ImageAnswer { return ImageExists(c, d.HTTP, img) }
	}
	return read(d, "Image exists", func(c context.Context) (ImageAnswer, error) { return ask(c, image), nil },
		func(a ImageAnswer) sqsgitops.Check { return ImageCheck(a, image) })
}

func (d PreflightDeps) history(card PreflightCard) func(context.Context) sqsgitops.Check {
	return read(d, historyName, func(c context.Context) (sqsgitops.Payload, error) {
		// A refused overlay never reaches the worker's whole-repo default (Review Focus 2).
		if why := OverlayRefusal(c, d.Reg, card.HelmRelease, card.PathPrefix != ""); why != "" {
			return sqsgitops.Payload{}, errors.New(why)
		}
		now := time.Now
		if d.Now != nil {
			now = d.Now
		}
		return History(c, d.Client, card.HelmRelease, card.PathPrefix, jsstr.ISOString(now().Add(-historyHours*time.Hour)))
	}, HistoryCheck)
}
