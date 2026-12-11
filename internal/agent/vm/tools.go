package vm

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

// ToolStore is the part of Store the virtual tools use; *Store satisfies it and a test fakes it.
type ToolStore interface {
	Registered(ctx context.Context, host string) ([]string, bool, error)
	Enqueue(ctx context.Context, host, unit string, remediationID *int64) (int64, bool, error)
	SnapshotCandidates(ctx context.Context, node string) ([]SnapshotCandidate, error)
	History(ctx context.Context, host string, hours int) ([]StoredPoint, error)
	Hosts(ctx context.Context) ([]VMHostRow, error)
	EnqueueRead(ctx context.Context, host, unit string, p ReadParams) (int64, bool, error)
	ActionResult(ctx context.Context, id int64) (status string, result map[string]any, ok bool, err error)
	ExpireAction(ctx context.Context, id int64) error
}

// ToolOptions: Scope gives the run's bound cluster ("" unbound) and the local cluster's name;
// Sleep waits between journal polls (a test passes a no-op). Both default sensibly.
type ToolOptions struct {
	Scope func(ctx context.Context) (bound, local string)
	Sleep func(ctx context.Context, d time.Duration) error
}

// ScopeFrom is the production Scope: the bound cluster comes from ctx, the local one is fixed.
func ScopeFrom(local string) func(context.Context) (string, string) {
	return func(ctx context.Context) (string, string) {
		name, _, _ := cluster.Current(ctx)
		return name, local
	}
}

const (
	historyDefaultHours = 24
	historyMaxHours     = 168
)

type vmTools struct {
	next  mcpclient.Tools
	store ToolStore
	opts  ToolOptions
}

// WithTools adds the VM tools beside next's (TS withVmTools). The caller adds them only when
// VM_AGENT_TOKENS is set.
func WithTools(next mcpclient.Tools, store ToolStore, opts ToolOptions) mcpclient.Tools {
	if opts.Scope == nil {
		opts.Scope = func(context.Context) (string, string) { return "", "" }
	}
	if opts.Sleep == nil {
		opts.Sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return &vmTools{next, store, opts}
}

func (t *vmTools) Connect(ctx context.Context) error { return t.next.Connect(ctx) }
func (t *vmTools) Close() error                      { return t.next.Close() }
func (t *vmTools) Ping(ctx context.Context) error    { return t.next.Ping(ctx) }

func (t *vmTools) ListTools(ctx context.Context) ([]llm.ToolDefinition, error) {
	inner, err := t.next.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	return append(append([]llm.ToolDefinition(nil), inner...), toolDefinitions()...), nil
}

func (t *vmTools) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	switch name {
	case JournalTool:
		return t.journal(ctx, args)
	case BalanceTool:
		return t.balance(ctx)
	case SnapshotTool, HistoryTool:
		return t.hostView(ctx, name, args)
	case RestartTool:
		return t.restart(ctx, args)
	}
	return t.next.CallTool(ctx, name, args)
}

func (t *vmTools) restart(ctx context.Context, in map[string]any) (string, error) {
	host, unit := jsString(in["host"]), jsString(in["unit"])
	units, ok, err := t.store.Registered(ctx, host)
	if err != nil {
		return "", err
	}
	if !ok {
		return fmt.Sprintf("Error: VM `%s` is not registered — its agent has not heartbeated in the last 5 minutes, so nothing would pick the action up.", host), nil
	}
	if !contains(units, unit) {
		list := strings.Join(units, ", ")
		if list == "" {
			list = "empty"
		}
		return fmt.Sprintf("Error: `%s` is not in VM `%s`'s allowlist (%s) — the VM would refuse it.", unit, host, list), nil
	}
	if truthy(in["dry_run"]) {
		return fmt.Sprintf("validated — VM `%s` is alive and allows `%s` (nothing was queued)", host, unit), nil
	}
	// The executor passes the remediation id; a non-number is no id (TS typeof === "number").
	var rid *int64
	if n, ok := in["remediation_id"].(float64); ok {
		v := int64(n)
		rid = &v
	}
	if _, _, err := t.store.Enqueue(ctx, host, unit, rid); err != nil {
		return "", err
	}
	return fmt.Sprintf("queued for %s — the VM picks it up within its poll interval and reports back in this thread", host), nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// resolve is the host a node argument means, or the model-facing error naming why not. noneMsg and
// ambiguousTail differ per tool.
func (t *vmTools) resolve(ctx context.Context, node, asked, local string, noneMsg func() string, tail string) (*SnapshotCandidate, string, error) {
	cands, err := t.store.SnapshotCandidates(ctx, node)
	if err != nil {
		return nil, "", err
	}
	got, amb := PickHost(cands, node, asked, local)
	if got != nil {
		return got, "", nil
	}
	if amb == nil {
		return nil, noneMsg(), nil
	}
	parts := make([]string, len(amb))
	for i, c := range amb {
		place := "no cluster"
		if c.Cluster != nil {
			place = *c.Cluster
		}
		parts[i] = fmt.Sprintf("`%s` (%s)", c.Name, place)
	}
	return nil, fmt.Sprintf("Error: `%s` is reported by several hosts — %s.%s", node, strings.Join(parts, ", "), tail), nil
}

func inCluster(asked string) string {
	if asked == "" {
		return ""
	}
	return fmt.Sprintf(" in cluster `%s`", asked)
}

func (t *vmTools) hostView(ctx context.Context, name string, in map[string]any) (string, error) {
	node := nodeArg(in)
	if node == "" {
		return "Error: `node` is required — the node name, e.g. master3-vm.", nil
	}
	bound, local := t.opts.Scope(ctx)
	asked := clusterArg(in, bound)
	none := func() string {
		return fmt.Sprintf("Error: no devops-vm-agent reports as `%s`%s — it is not installed there (or the name differs), so nothing outside its pods is visible.", node, inCluster(asked))
	}
	got, msg, err := t.resolve(ctx, node, asked, local, none, " Pass `cluster` to pick one.")
	if got == nil {
		return msg, err
	}
	place := placeCluster(got, asked, local)
	if name == HistoryTool {
		hours := historyDefaultHours
		if h := jsNumber(in["hours"]); !math.IsNaN(h) && h > 0 {
			hours = int(math.Min(math.Ceil(h), historyMaxHours))
		}
		points, err := t.store.History(ctx, got.Name, hours)
		if err != nil {
			return "", err
		}
		return SummarizeHistory(node, points, hours).WithPlace(place, got.Name).JSON(), nil
	}
	if got.Snapshot == nil || got.AgeSeconds == nil {
		return fmt.Sprintf("Error: `%s` runs a devops-vm-agent too old to send host snapshots (it needs version 3) — nothing is known about its processes.", node), nil
	}
	return ShapeSnapshot(node, got.Snapshot, *got.AgeSeconds, got.Version).WithPlace(place, got.Name).JSON(), nil
}

func (t *vmTools) balance(ctx context.Context) (string, error) {
	bound, local := t.opts.Scope(ctx)
	rows, err := t.store.Hosts(ctx)
	if err != nil {
		return "", err
	}
	want := orElse(bound, local)
	memory := map[string]HostMemory{}
	var nodes []string // a Map's insertion order
	for _, h := range rows {
		hc := local
		if h.Cluster != nil {
			hc = *h.Cluster
		}
		if hc != want {
			continue
		}
		key := h.Name
		if h.Node != nil {
			key = *h.Node
		}
		if _, seen := memory[key]; !seen {
			nodes = append(nodes, key)
		}
		memory[key] = hostMemory(h.Snapshot)
	}
	report := ReadBalance(ctx, t.next, memory, nodes)
	if report == nil {
		return "Error: fewer than two control-plane nodes could be read (no leader leases or API server metrics) — nothing to compare.", nil
	}
	// The Lease objects are named here because the answer is the only tool result the RCA can
	// cite them from (2026-11-29: an RCA named `plndr-cp-lock` and the grounding check flagged it).
	leases := make([]string, len(leaderLeases))
	for i, l := range leaderLeases {
		leases[i] = l.Lease + " (" + l.Role + ")"
	}
	var out Obj
	out.Set("rows", report.Rows)
	out.Set("findings", nonNil(report.Findings))
	out.Set("unread", nonNil(report.Unread))
	out.Set("notes", []string{
		"watches = the API server's long-running requests; available = host memory now, from devops-vm-agent",
		"leader roles read from these Leases in kube-system: " + strings.Join(leases, ", "),
		"findings are computed; quote them rather than re-deriving",
	})
	return out.JSON(), nil
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// hostMemory reads the numbers the balance wants from a snapshot's memory, only where they are numbers.
func hostMemory(snap map[string]any) HostMemory {
	mem, _ := snap["memory"].(map[string]any)
	var m HostMemory
	if v, ok := mem["availableBytes"].(float64); ok {
		m.Available = &v
	}
	if v, ok := mem["totalBytes"].(float64); ok {
		m.Total = &v
	}
	return m
}
