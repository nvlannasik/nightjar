package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// Control-plane balance (TS agent/vm/balance): which master holds the leader roles, how the API's
// long-running requests spread, and whether the busiest master also has the least memory.

type leaderLease struct{ Lease, Role string }

var leaderLeases = []leaderLease{
	{"kube-controller-manager", "controller-manager"},
	{"kube-scheduler", "scheduler"},
	{"plndr-cp-lock", "API VIP (kube-vip)"},
}

// BalanceQueries are the PromQL the parts are read from.
var balanceQueries = struct{ Watches, RSS, Kubelet string }{
	Watches: `sum by (instance) (apiserver_longrunning_requests{job="kubernetes-apiservers"})`,
	RSS:     `max by (instance) (process_resident_memory_bytes{job="kubernetes-apiservers"})`,
	Kubelet: `max by (node, node_ip) (up{job="kubernetes-kubelet-monitoring"})`,
}

// Role is a leader role and the node holding it.
type Role struct{ Role, Node string }

// API is one API server's long-running requests and resident memory.
type API struct{ Watches, RSS *float64 }

// HostMemory is a node's memory from the host reports, bytes.
type HostMemory struct{ Available, Lowest, Total *float64 }

// BalanceParts are the raw reads once parsed.
type BalanceParts struct {
	Roles  []Role
	API    map[string]API
	Memory map[string]HostMemory
	Unread []string
}

// BalanceRow is one control plane's line.
type BalanceRow struct {
	Node         string   `json:"node"`
	Roles        []string `json:"roles"`
	Watches      *float64 `json:"watches,omitempty"`
	APIServerMem string   `json:"apiserverMemory,omitempty"`
	Available    string   `json:"available,omitempty"`
	Lowest24h    string   `json:"lowest24h,omitempty"`
	Total        string   `json:"total,omitempty"`
}

// BalanceReport is the control-plane section.
type BalanceReport struct {
	Rows     []BalanceRow `json:"rows"`
	Findings []string     `json:"findings"`
	Unread   []string     `json:"unread"`
}

// holderNode: `master3-vm_39d0…` or `master3-vm` → the node name.
func holderNode(holder string, nodes []string) string {
	for _, n := range nodes {
		if holder == n || strings.HasPrefix(holder, n+"_") {
			return n
		}
	}
	return trailingID.ReplaceAllString(holder, "")
}

var (
	trailingID = regexp.MustCompile(`_[^_]+$`)
	portSuffix = regexp.MustCompile(`:\d+$`)
)

type sample struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value"`
}

// vector reads a prometheus_query answer: `result` or `data.result`.
func vector(raw string) ([]sample, bool) {
	var v struct {
		Result json.RawMessage `json:"result"`
		Data   *struct {
			Result json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil, false
	}
	for _, r := range []json.RawMessage{v.Result, dataResult(v.Data)} {
		var out []sample
		if len(r) > 0 && r[0] == '[' && json.Unmarshal(r, &out) == nil {
			return out, true
		}
	}
	return nil, false
}

func dataResult(d *struct {
	Result json.RawMessage `json:"result"`
}) json.RawMessage {
	if d == nil {
		return nil
	}
	return d.Result
}

func (s sample) number() (float64, bool) {
	if len(s.Value) < 2 {
		return 0, false
	}
	switch v := s.Value[1].(type) {
	case string:
		return jsstr.ToNumber(v)
	case float64:
		return v, true
	}
	return 0, false
}

// BalanceFrom is TS balanceParts: leases[i] is k8s_get_resource's answer for leaderLeases[i] ("" when
// unread); the three PromQL answers are prometheus_query's ("" when unread).
func BalanceFrom(leases []string, watchesRaw, rssRaw, kubeletRaw string, nodes []string, memory map[string]HostMemory) BalanceParts {
	p := BalanceParts{API: map[string]API{}, Memory: memory, Unread: []string{}}
	for i, l := range leaderLeases {
		if h := holderOf(leases[i]); h != "" {
			p.Roles = append(p.Roles, Role{l.Role, holderNode(h, nodes)})
		} else {
			p.Unread = append(p.Unread, "lease "+l.Lease)
		}
	}
	ipNode := map[string]string{}
	rows, _ := vector(kubeletRaw)
	for _, r := range rows {
		if r.Metric["node_ip"] != "" && r.Metric["node"] != "" {
			ipNode[r.Metric["node_ip"]] = r.Metric["node"]
		}
	}
	for _, q := range []struct {
		raw, what string
		rss       bool
	}{{watchesRaw, "API server watches (prometheus)", false}, {rssRaw, "API server memory (prometheus)", true}} {
		rows, ok := vector(q.raw)
		if !ok {
			p.Unread = append(p.Unread, q.what)
			continue
		}
		for _, r := range rows {
			p.putAPI(ipNode, r, q.rss)
		}
	}
	return p
}

// holderOf is spec.holderIdentity of a Lease, "" when absent or not a string.
func holderOf(raw string) string {
	var v struct {
		Spec struct {
			HolderIdentity any `json:"holderIdentity"`
		} `json:"spec"`
	}
	_ = json.Unmarshal([]byte(raw), &v)
	h, _ := v.Spec.HolderIdentity.(string)
	return h
}

// putAPI files one sample under its node: the instance's IP through the kubelet job, else the IP.
func (p *BalanceParts) putAPI(ipNode map[string]string, r sample, rss bool) {
	ip := portSuffix.ReplaceAllString(r.Metric["instance"], "")
	node := ip
	if n, ok := ipNode[ip]; ok {
		node = n
	}
	n, ok := r.number()
	if node == "" || !ok || math.IsNaN(n) || math.IsInf(n, 0) {
		return
	}
	a := p.API[node]
	if rss {
		a.RSS = &n
	} else {
		a.Watches = &n
	}
	p.API[node] = a
}

// ControlPlaneBalance is TS controlPlaneBalance; nil when fewer than two control planes are known.
func ControlPlaneBalance(p BalanceParts) *BalanceReport {
	seen := map[string]bool{}
	var nodes []string
	for _, n := range append(roleNodes(p.Roles), mapKeys(p.API)...) {
		if !seen[n] {
			seen[n] = true
			nodes = append(nodes, n)
		}
	}
	if len(nodes) < 2 {
		return nil
	}
	sort.Strings(nodes) // JS default sort is by UTF-16 unit; node names are ASCII
	rows := make([]BalanceRow, len(nodes))
	for i, n := range nodes {
		rows[i] = balanceRow(p, n)
	}
	return &BalanceReport{Rows: rows, Findings: findings(p, rows, nodes), Unread: p.Unread}
}

func balanceRow(p BalanceParts, node string) BalanceRow {
	a, m := p.API[node], p.Memory[node]
	r := BalanceRow{Node: node, Roles: []string{}, Watches: a.Watches}
	for _, x := range p.Roles {
		if x.Node == node {
			r.Roles = append(r.Roles, x.Role)
		}
	}
	str := func(f *float64) string {
		if f == nil {
			return ""
		}
		return Mi(*f)
	}
	r.APIServerMem, r.Available, r.Lowest24h, r.Total = str(a.RSS), str(m.Available), str(m.Lowest), str(m.Total)
	return r
}

func roleNodes(rs []Role) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Node
	}
	return out
}

func mapKeys(m map[string]API) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out) // JS Map order is insertion; the API map has none, and nodes are re-sorted anyway
	return out
}

func findings(p BalanceParts, rows []BalanceRow, nodes []string) []string {
	out := []string{}
	busiest := rows[0]
	for _, r := range rows[1:] {
		if len(r.Roles) > len(busiest.Roles) {
			busiest = r
		}
	}
	concentrated := len(busiest.Roles) >= 2
	if concentrated {
		out = append(out, concentrationFinding(busiest))
	}
	var w []BalanceRow
	for _, r := range rows {
		if r.Watches != nil {
			w = append(w, r)
		}
	}
	sort.SliceStable(w, func(i, j int) bool { return *w[i].Watches > *w[j].Watches })
	uneven := len(w) >= 2 && *w[len(w)-1].Watches > 0 && *w[0].Watches / *w[len(w)-1].Watches >= 1.5
	if uneven {
		out = append(out, fmt.Sprintf("`%s` serves %s long-running API requests (watches) against %s on `%s` — the load does not spread",
			w[0].Node, Num(*w[0].Watches), Num(*w[len(w)-1].Watches), w[len(w)-1].Node))
	}
	// The loaded one — by roles, else by watches, and only when one of those stood out — is also the
	// one with the least memory? Evenly spread, the least memory is just the smallest machine.
	loaded := ""
	if concentrated {
		loaded = busiest.Node
	} else if uneven {
		loaded = w[0].Node
	}
	if f, ok := leastMemoryFinding(p, nodes, loaded); ok {
		out = append(out, f)
	}
	return out
}

func concentrationFinding(busiest BalanceRow) string {
	vip := ""
	for _, r := range busiest.Roles {
		if strings.HasPrefix(r, "API VIP") {
			vip = " — the API VIP alone sends it every request from outside the cluster"
		}
	}
	return fmt.Sprintf("`%s` holds %d of %d leader roles (%s)%s", busiest.Node, len(busiest.Roles), len(leaderLeases), strings.Join(busiest.Roles, ", "), vip)
}

func leastMemoryFinding(p BalanceParts, nodes []string, loaded string) (string, bool) {
	mem := func(n string) (float64, bool) {
		m := p.Memory[n]
		if m.Lowest != nil {
			return *m.Lowest, true
		}
		if m.Available != nil {
			return *m.Available, true
		}
		return 0, false
	}
	var withMem []string
	for _, n := range nodes {
		if _, ok := mem(n); ok {
			withMem = append(withMem, n)
		}
	}
	sort.SliceStable(withMem, func(i, j int) bool { a, _ := mem(withMem[i]); b, _ := mem(withMem[j]); return a < b })
	if loaded == "" || len(withMem) < 2 || withMem[0] != loaded {
		return "", false
	}
	v, _ := mem(loaded)
	return fmt.Sprintf("⚠️ and `%s` has the least memory of the control planes (%s) — expect MemoryPressure there first. "+
		"Leader roles move only when a control-plane component restarts, which is not a fix to make: more memory for that machine, "+
		"or spreading the API traffic (kube-vip, the workers' local load balancer), is.", loaded, Mi(v)), true
}

// ToolCaller is the MCP surface the balance is read through (mcpclient.Tools satisfies it).
type ToolCaller interface {
	CallTool(ctx context.Context, name string, args map[string]any) (string, error)
}

// ReadBalance reads everything through MCP tools; a source that fails is unread, never an error.
func ReadBalance(ctx context.Context, tools ToolCaller, memory map[string]HostMemory, nodes []string) *BalanceReport {
	read := func(name string, args map[string]any) (r string) {
		err := safe.Call(ctx, name+" read", func() (err error) { r, err = tools.CallTool(ctx, name, args); return err })
		if err != nil || strings.HasPrefix(r, "Error:") {
			return ""
		}
		return r
	}
	leases := make([]string, len(leaderLeases))
	var res [3]string
	var wg sync.WaitGroup
	run := func(dst *string, name string, args map[string]any) {
		wg.Add(1)
		go func() { defer wg.Done(); *dst = read(name, args) }()
	}
	for i, l := range leaderLeases {
		run(&leases[i], "k8s_get_resource", map[string]any{"api_version": "coordination.k8s.io/v1", "kind": "Lease", "namespace": "kube-system", "name": l.Lease})
	}
	for i, q := range []string{balanceQueries.Watches, balanceQueries.RSS, balanceQueries.Kubelet} {
		run(&res[i], "prometheus_query", map[string]any{"query": q})
	}
	wg.Wait()
	return ControlPlaneBalance(BalanceFrom(leases, res[0], res[1], res[2], nodes, memory))
}
