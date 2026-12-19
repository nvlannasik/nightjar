package digest

import (
	"context"
	"errors"
	"fmt"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

const (
	defaultTimeout = 20 * time.Second
	historyHours   = 168
)

// ToolCaller is the MCP surface the digest reads Alertmanager, Flux and the control plane through
// (mcpclient.Tools satisfies it), on the local cluster: one definition, vm's.
type ToolCaller = vm.ToolCaller

// HostInfo is a registered host agent. Node is the Kubernetes node name (empty on a standalone
// host); the digest names a host by it, not by the token's name. Kubernetes is true when its snapshot
// shows the kubepods cgroup: the kubelet manages that host's disk.
type HostInfo struct {
	Name       string
	Node       string
	Kubernetes bool
}

// HostSource is the host history (TS VmStore.hosts/history). The real vm_host_history source is 3f's.
type HostSource interface {
	Hosts(ctx context.Context) ([]HostInfo, error)
	// History is the host's stored points of the last `hours`, oldest first.
	History(ctx context.Context, name string, hours int) ([]vm.StoredPoint, error)
}

// IncidentSource is the Postgres side: the incident counts and the open total. A nil result is
// "not readable" (no pool).
type IncidentSource interface {
	IncidentCounts(ctx context.Context, hours, minCount int) ([]IncidentCount, error)
	OpenTotal(ctx context.Context) (*int, error)
}

// Deps is what CollectDigest reads.
type Deps struct {
	Hosts     HostSource // nil: the host section is listed as not read
	Incidents IncidentSource
	Tools     ToolCaller
	TimeZone  string
	Now       time.Time     // zero = time.Now()
	Timeout   time.Duration // per source; zero = 20 s
}

// within is safe.Within with the digest's words: a source that outlives d, or the digest itself, is
// abandoned, never waited for, and "timed out"; one that panics is unread with its panic.
func within[T any](ctx context.Context, d time.Duration, f func(context.Context) (T, error)) (T, error) {
	v, err := safe.Within(ctx, d, f)
	if errors.Is(err, safe.ErrTimeout) || (err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err())) {
		return v, fmt.Errorf("timed out after %s", vm.Num(d.Seconds())+"s")
	}
	return v, err
}

// source is one read: its label in Unread, and a function that fills its slot of the digest.
type source struct {
	label string
	err   error
	run   func(ctx context.Context) error
}

// CollectDigest reads every source in parallel, each under its own deadline; one that fails is
// listed in Unread, never shown as empty. Unread keeps the sources' order.
func CollectDigest(ctx context.Context, deps Deps) DigestData {
	now := deps.Now
	if now.IsZero() {
		now = time.Now()
	}
	tmo := deps.Timeout
	if tmo == 0 {
		tmo = defaultTimeout
	}
	d := DigestData{Now: now}
	d.Day, _, _ = LocalClock(now, deps.TimeZone)
	srcs := []*source{
		slot("host history", tmo, &d.Hosts, func(c context.Context) ([]HostDigest, error) { return readHosts(c, deps.Hosts, now) }),
		slot("incidents", tmo, &d.Incidents24h, counts(deps.Incidents, 24, 1)),
		slot("incidents (7 days)", tmo, &d.Repeat7d, counts(deps.Incidents, historyHours, 3)),
		slot("open incidents", tmo, &d.OpenTotal, func(c context.Context) (*int, error) {
			if deps.Incidents == nil {
				return nil, errNoSource
			}
			return deps.Incidents.OpenTotal(c)
		}),
		slot("Alertmanager", tmo, &d.Firing, func(c context.Context) ([]FiringAlert, error) { return readFiring(c, deps.Tools) }),
		slot("Flux", tmo, &d.Gitops, func(c context.Context) (*FluxDigest, error) { return readFlux(c, deps.Tools) }),
	}
	var wg sync.WaitGroup
	for _, s := range srcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.err = safe.Call(ctx, "digest source "+s.label, func() error { return s.run(ctx) })
		}()
	}
	wg.Wait()
	unread := []string{}
	for _, s := range srcs {
		if s.err != nil {
			unread = append(unread, fmt.Sprintf("%s (%s)", s.label, why(s.err)))
		}
	}
	// The control plane after the hosts: it reads their memory. Leases and API load through MCP.
	memory, nodes := hostMemory(d.Hosts)
	cp, err := within(ctx, tmo, func(c context.Context) (*vm.BalanceReport, error) {
		return vm.ReadBalance(c, deps.Tools, memory, nodes), nil
	})
	if err != nil {
		unread = append(unread, fmt.Sprintf("control plane (%s)", why(err)))
	} else if cp != nil {
		for _, u := range cp.Unread {
			unread = append(unread, "control plane: "+u)
		}
	}
	d.ControlPlane, d.Unread = cp, unread
	return d
}

// slot reads f under its own deadline into *dst.
func slot[T any](label string, tmo time.Duration, dst *T, f func(context.Context) (T, error)) *source {
	return &source{label: label, run: func(ctx context.Context) error {
		v, err := within(ctx, tmo, f)
		if err == nil {
			*dst = v
		}
		return err
	}}
}

// hostMemory is what the control-plane read takes from the hosts: memory by name, names in order.
func hostMemory(hosts []HostDigest) (map[string]vm.HostMemory, []string) {
	memory, nodes := map[string]vm.HostMemory{}, []string{}
	for _, h := range hosts {
		m := vm.HostMemory{Available: h.AvailableNow, Total: h.Total}
		if h.Lowest24h != nil {
			m.Lowest = &h.Lowest24h.Available
		}
		if _, dup := memory[h.Name]; !dup {
			nodes = append(nodes, h.Name)
		}
		memory[h.Name] = m
	}
	return memory, nodes
}

// why is an error's message cut to 120 UTF-16 units.
func why(err error) string { return jsstr.Cut16(err.Error(), 120) }

// readHosts: nil with no error when there are no host agents (the section is absent, not unread).
func readHosts(ctx context.Context, src HostSource, now time.Time) ([]HostDigest, error) {
	if src == nil {
		return nil, errors.New("no host source")
	}
	list, err := src.Hosts(ctx)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	out := make([]HostDigest, len(list))
	for i, h := range list {
		pts, err := src.History(ctx, h.Name, historyHours)
		if err != nil {
			return nil, err
		}
		name := h.Node
		if name == "" {
			name = h.Name
		}
		out[i] = BuildHost(name, pts, now, h.Kubernetes)
	}
	return out, nil
}

var errNoSource = errors.New("no source")

// counts reads the incident counts; a nil source is unread, never a panic.
func counts(src IncidentSource, hours, minCount int) func(context.Context) ([]IncidentCount, error) {
	return func(c context.Context) ([]IncidentCount, error) {
		if src == nil {
			return nil, errNoSource
		}
		return src.IncidentCounts(c, hours, minCount)
	}
}

func readFiring(ctx context.Context, t ToolCaller) ([]FiringAlert, error) {
	if t == nil {
		return nil, errNoSource
	}
	raw, err := t.CallTool(ctx, "alertmanager_get_alerts", map[string]any{})
	if err != nil {
		return nil, err
	}
	f, ok := FiringFrom(raw)
	if !ok {
		return nil, errors.New("unexpected answer")
	}
	return f, nil
}

func readFlux(ctx context.Context, t ToolCaller) (*FluxDigest, error) {
	if t == nil {
		return nil, errNoSource
	}
	var hr, ks string
	var herr, kerr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		herr = safe.Call(ctx, "Flux HelmRelease read", func() (err error) {
			hr, err = t.CallTool(ctx, "k8s_get_custom_resources", map[string]any{"group": "helm.toolkit.fluxcd.io", "version": "v2", "plural": "helmreleases"})
			return err
		})
	}()
	go func() {
		defer wg.Done()
		kerr = safe.Call(ctx, "Flux Kustomization read", func() (err error) {
			ks, err = t.CallTool(ctx, "k8s_get_custom_resources", map[string]any{"group": "kustomize.toolkit.fluxcd.io", "version": "v1", "plural": "kustomizations"})
			return err
		})
	}()
	wg.Wait()
	if herr != nil {
		return nil, herr
	}
	if kerr != nil {
		return nil, kerr
	}
	g, ok := FluxFrom(hr, ks)
	if !ok {
		return nil, errors.New("unexpected answer")
	}
	return g, nil
}
