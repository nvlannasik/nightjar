package hosts

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/redact"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// Source is what the page reads: rows and history from Postgres, and MCP tools per cluster.
type Source interface {
	Hosts(ctx context.Context) ([]vm.VMHostRow, error)
	RecentActions(ctx context.Context, limit int) ([]vm.VMActionRow, error)
	History(ctx context.Context, host string, hours int) ([]vm.StoredPoint, error)
	// LowestWeek is every named host's lowest free memory of the last week, in one read (vm.Store.LowestWeek).
	LowestWeek(ctx context.Context, names []string, now time.Time) (map[string][]*int, error)
	// Tool answers a tool's text, read against cluster (bound with cluster.WithCluster). A tool-side failure
	// is text starting "Error:", not a Go error.
	Tool(ctx context.Context, cluster, name string, args map[string]any) (string, error)
}

// LocalName is the one cluster of an agent that has no cluster registry (E3).
const LocalName = "local"

// Clusters are the clusters to read; Names empty is one cluster, LocalName.
type Clusters struct {
	Names []string
	Local string
}

// ClusterRead is one cluster as read. Answered is false when the cluster did not answer k8s_list_nodes.
type ClusterRead struct {
	Name     string
	Answered bool
	Nodes    []map[string]any
	NodePods map[string]map[string]any
	// Leases is Lease name to holderIdentity.
	Leases      map[string]string
	Unavailable []string
}

// Input is everything the model needs, as read; Unavailable lists what could not be.
type Input struct {
	Hosts       []vm.VMHostRow
	Actions     []vm.VMActionRow
	Clusters    []ClusterRead
	Local       string
	Unavailable []string
	// HostsUnread: the host rows could not be read (not: there are none).
	HostsUnread bool
	// Lowest is each host's week of lowest free memory by host name; a host with no points, or a failed read, is absent.
	Lowest map[string][]*int
}

const (
	recentActions = 30
	// maxNodePods bounds k8s_node_pods calls in flight per cluster: each one is a Prometheus query.
	maxNodePods = 6
	// reasonCap bounds the tool text carried into a line of Unavailable (TS: 160 UTF-16 units).
	reasonCap = 160
)

// Load reads the hosts, the actions and every cluster in parallel, each cluster under perCluster. It never
// fails: what could not be read is in Input.Unavailable, and a cluster that does not answer in time is
// unreachable while the others stay whole.
//
// A read that has timed out may still be running when Load returns. It writes only to its own locals and to
// a buffered channel nobody reads any more, so it shares nothing with the Input Load returns, and it ends
// when its Source call returns (the ctx it was given is cancelled).
func Load(ctx context.Context, s Source, c Clusters, perCluster time.Duration) Input {
	names, local := c.Names, c.Local
	if len(names) == 0 {
		names, local = []string{LocalName}, LocalName
	}
	in := Input{Local: local, Hosts: []vm.VMHostRow{}, Actions: []vm.VMActionRow{}, Clusters: make([]ClusterRead, len(names)), Unavailable: []string{}, Lowest: map[string][]*int{}}
	var wg sync.WaitGroup
	var hostsLine, actionsLine string
	wg.Go(func() {
		in.Hosts, hostsLine = soft(ctx, perCluster, "host snapshots", in.Hosts, s.Hosts)
	})
	wg.Go(func() {
		in.Actions, actionsLine = soft(ctx, perCluster, "host actions", in.Actions,
			func(ctx context.Context) ([]vm.VMActionRow, error) { return s.RecentActions(ctx, recentActions) })
	})
	for i, name := range names {
		wg.Go(func() { in.Clusters[i] = readBounded(ctx, s, name, perCluster) })
	}
	wg.Wait()
	var lowestLine string
	if len(in.Hosts) > 0 {
		names := make([]string, len(in.Hosts))
		for i, h := range in.Hosts {
			names[i] = h.Name
		}
		in.Lowest, lowestLine = soft(ctx, perCluster, "host memory history", in.Lowest,
			func(ctx context.Context) (map[string][]*int, error) { return s.LowestWeek(ctx, names, time.Now()) })
	}
	if in.Hosts == nil { // a store with no pool answers nil
		in.Hosts = []vm.VMHostRow{}
	}
	if in.Actions == nil {
		in.Actions = []vm.VMActionRow{}
	}
	in.HostsUnread = hostsLine != ""
	for _, line := range []string{hostsLine, actionsLine, lowestLine} {
		if line != "" {
			in.Unavailable = append(in.Unavailable, line)
		}
	}
	for _, cr := range in.Clusters {
		in.Unavailable = append(in.Unavailable, cr.Unavailable...)
	}
	return in
}

// within runs fn under d and returns its result, or false when d (or ctx) ends first, whether or not fn has
// noticed. fn's result travels over a channel with room for it, so an fn that outlives the wait has nobody to
// write to and nothing to race with.
func within[T any](ctx context.Context, d time.Duration, fn func(context.Context) T) (T, bool) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	type res struct {
		v  T
		ok bool
	}
	ch := make(chan res, 1)
	go func() {
		var v T
		err := safe.Call(ctx, "hosts read", func() error { v = fn(ctx); return nil }) // a panic is that read's failure, not the process's
		ch <- res{v, err == nil}
	}()
	select {
	case r := <-ch:
		return r.v, r.ok
	case <-ctx.Done():
		var zero T
		return zero, false
	}
}

// soft is a database read that must not fail the page: the fallback and a line for Unavailable. The error
// itself goes to the log only (a connection error names the database server).
func soft[T any](ctx context.Context, d time.Duration, what string, fallback T, fn func(context.Context) (T, error)) (T, string) {
	type result struct {
		v   T
		err error
	}
	r, ok := within(ctx, d, func(ctx context.Context) (r result) {
		r.err = safe.Call(ctx, "hosts "+what, func() (err error) { r.v, err = fn(ctx); return err })
		return r
	})
	switch {
	case !ok:
		slog.WarnContext(ctx, "hosts: read did not finish", "what", what)
		return fallback, fmt.Sprintf("%s: did not answer within %ss", what, seconds(d))
	case r.err != nil:
		slog.WarnContext(ctx, "hosts: read failed", "what", what, "err", r.err)
		return fallback, what + ": could not be read"
	}
	return r.v, ""
}

func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) }

// readBounded reads one cluster; one that does not answer in d is unreachable, with nothing of what it did say.
func readBounded(ctx context.Context, s Source, name string, d time.Duration) ClusterRead {
	if r, ok := within(ctx, d, func(ctx context.Context) ClusterRead { return readCluster(ctx, s, name) }); ok {
		return r
	}
	return ClusterRead{Name: name, NodePods: map[string]map[string]any{}, Leases: map[string]string{},
		Unavailable: []string{fmt.Sprintf("%s: did not answer within %ss", name, seconds(d))}}
}

// reading is a tool's decoded answer, or why there is none (empty: nothing to say, as for an empty answer).
type reading struct {
	v       any
	problem string
	// notFound: the tool said the object does not exist (an "Error:" text), which for a Lease is not a failure.
	notFound bool
}

var notFoundText = regexp.MustCompile(`(?i)^Error:.*\bleases\.coordination\.k8s\.io "[^"]+" not found\s*$`) // the API's NotFound about the lease itself

// toolJSON is one MCP read decoded; a failure or text that is not JSON becomes a problem line.
func toolJSON(ctx context.Context, s Source, cluster, what, tool string, args map[string]any) reading {
	var raw string
	err := safe.Call(ctx, "hosts "+what, func() (err error) { raw, err = s.Tool(ctx, cluster, tool, args); return err })
	if err != nil {
		slog.WarnContext(ctx, "hosts: tool read failed", "cluster", cluster, "read", what, "err", err)
		// redacted before the cut: a transport error names the URL it called, and a cut inside its user info would keep part of it
		return reading{problem: fmt.Sprintf("%s: %s: %s", cluster, what, jsstr.Cut16(redact.URLs(err.Error()), reasonCap))}
	}
	if raw == "" {
		return reading{}
	}
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil || v == nil {
		return reading{notFound: notFoundText.MatchString(raw), problem: fmt.Sprintf("%s: %s: %s", cluster, what, jsstr.Cut16(redact.URLs(raw), reasonCap))}
	}
	return reading{v: v}
}

// readCluster is TS readCluster: the node list and the three Leases at once, then each node's pods. The
// lines of Unavailable come out in a fixed order.
func readCluster(ctx context.Context, s Source, name string) ClusterRead {
	first := readFirst(ctx, s, name)
	r := ClusterRead{Name: name, NodePods: map[string]map[string]any{}, Leases: map[string]string{}, Unavailable: []string{}}
	var names []string
	if list, ok := first[0].v.([]any); ok {
		r.Answered = true
		for _, e := range list {
			n, _ := e.(map[string]any)
			r.Nodes = append(r.Nodes, n)
			if s := jsstr.String(n["name"]); s != "" {
				names = append(names, s)
			}
		}
	}
	pods := readPods(ctx, s, name, names)
	for i, x := range append(first, pods...) {
		// a Lease that does not exist is held by nobody (k3s has no kube-scheduler or kube-vip lock)
		if x.problem != "" && !(i >= 1 && i <= len(leases) && x.notFound) {
			r.Unavailable = append(r.Unavailable, x.problem)
		}
	}
	for i, x := range pods {
		if m, ok := x.v.(map[string]any); ok {
			r.NodePods[names[i]] = m
		}
	}
	for i, l := range leases {
		spec := asMap(asMap(first[1+i].v)["spec"])
		if holder, ok := spec["holderIdentity"].(string); ok && holder != "" {
			r.Leases[l.name] = holder
		}
	}
	return r
}

// readFirst reads the node list and the three Leases at once: the list, then the Leases in order.
func readFirst(ctx context.Context, s Source, cluster string) []reading {
	out := make([]reading, 1+len(leases))
	var wg sync.WaitGroup
	wg.Go(func() { out[0] = toolJSON(ctx, s, cluster, "k8s_list_nodes", "k8s_list_nodes", nil) })
	for i, l := range leases {
		wg.Go(func() {
			out[1+i] = toolJSON(ctx, s, cluster, "Lease "+l.name, "k8s_get_resource",
				map[string]any{"api_version": "coordination.k8s.io/v1", "kind": "Lease", "namespace": "kube-system", "name": l.name})
		})
	}
	wg.Wait()
	return out
}

// readPods reads each node's pods, at most maxNodePods at a time, in the order of names.
func readPods(ctx context.Context, s Source, cluster string, names []string) []reading {
	out := make([]reading, len(names))
	slots := make(chan struct{}, maxNodePods)
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return // the cluster's budget is over; its result is thrown away
			}
			out[i] = toolJSON(ctx, s, cluster, "k8s_node_pods "+n, "k8s_node_pods", map[string]any{"name": n})
		})
	}
	wg.Wait()
	return out
}
