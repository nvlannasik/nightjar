package hosts

import (
	"regexp"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// lease is a leader Lease the page shows: which Lease, how a card says it holds it, how the strip names it.
type lease struct{ name, label, short string }

var leases = []lease{
	{"kube-controller-manager", "controller-manager leader", "controller-manager"},
	{"kube-scheduler", "scheduler leader", "scheduler"},
	{"plndr-cp-lock", "API VIP (kube-vip)", "API VIP"},
}

var (
	holderSuffix = regexp.MustCompile(`_[^_]+$`)
	whyUnread    = regexp.MustCompile(`did not answer|k8s_list_nodes`)
	clusterLabel = regexp.MustCompile(`^[^:]+: `) // "dev: " in front of a line of ClusterRead.Unavailable
)

// unreadableClusterNote is the note of a group the agent has no registry entry for.
const unreadableClusterNote = "not in the agent's cluster registry (MCP_LOCAL_CLUSTER / MCP_*_CLUSTERS)"

// ordered is a map that remembers the order its keys first appeared in, as a JS Map does.
type ordered[V any] struct {
	keys []string
	m    map[string]V
}

func newOrdered[V any]() *ordered[V] { return &ordered[V]{m: map[string]V{}} }

func (o *ordered[V]) set(k string, v V) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *ordered[V]) delete(k string) {
	if _, ok := o.m[k]; ok {
		delete(o.m, k)
		o.keys = slices.DeleteFunc(o.keys, func(x string) bool { return x == k })
	}
}

// Build turns what was read into the model (TS buildNodesModel). A host is placed in the cluster it says
// (vm-agent 4+); one that says nothing by matching its name against each reachable cluster's nodes; else it
// is standalone, a machine outside any cluster.
func Build(in Input) Model {
	lastAction := map[string]*vm.VMActionRow{}
	for i := range in.Actions {
		if _, ok := lastAction[in.Actions[i].Host]; !ok { // newest first
			lastAction[in.Actions[i].Host] = &in.Actions[i]
		}
	}
	nodeOf := func(h *vm.VMHostRow) string {
		if h.Node != nil {
			return *h.Node
		}
		return h.Name
	}
	b := builder{in: in, lastAction: lastAction, nodeOf: nodeOf}
	placed, standaloneHosts := b.place()

	m := Model{Clusters: []Group{}, Standalone: []Card{}, Actions: in.Actions, Unavailable: in.Unavailable}
	if m.Actions == nil {
		m.Actions = []vm.VMActionRow{}
	}
	if m.Unavailable == nil {
		m.Unavailable = []string{}
	}
	for i := range in.Clusters {
		c := &in.Clusters[i]
		hosts := placed.m[c.Name]
		placed.delete(c.Name)
		m.Clusters = append(m.Clusters, b.group(c, hosts))
	}
	// Hosts naming a cluster the agent cannot read at all: their own group, host half only.
	note := unreadableClusterNote
	for _, name := range placed.keys {
		cl := name
		cards := []Card{}
		for _, h := range placed.m[name] {
			cards = append(cards, newCard(h.Name, nodeOf(h), &cl, h, nodeFacts{lastAction: lastAction[h.Name]}))
		}
		sortCards(cards)
		m.Clusters = append(m.Clusters, Group{Name: name, Note: &note, Holders: []Holder{}, Cards: cards})
	}
	for _, h := range standaloneHosts {
		m.Standalone = append(m.Standalone, newCard(h.Name, h.Name, nil, h, nodeFacts{lastAction: lastAction[h.Name]}))
	}
	sortCards(m.Standalone)
	for _, cards := range append([][]Card{m.Standalone}, groupCards(m.Clusters)...) {
		for i := range cards {
			if l, ok := in.Lowest[cards[i].ID]; ok {
				cards[i].Lowest7d = l
			}
		}
	}
	m.Summary = summarize(m)
	return m
}

func summarize(m Model) Summary {
	s := Summary{Clusters: len(m.Clusters), Standalone: len(m.Standalone), NeedLook: []string{}, Unreachable: []string{}}
	count := func(c Card) {
		s.Hosts++
		if needsLook(c) {
			s.NeedLook = append(s.NeedLook, c.Name)
		}
		if c.Host != nil && !c.Host.Stale {
			s.Reporting++
		}
	}
	for _, g := range m.Clusters {
		for _, c := range g.Cards {
			count(c)
		}
		if !g.Reachable {
			s.Unreachable = append(s.Unreachable, g.Name)
		}
	}
	for _, c := range m.Standalone {
		count(c)
	}
	return s
}

type builder struct {
	in         Input
	lastAction map[string]*vm.VMActionRow
	nodeOf     func(*vm.VMHostRow) string
}

func (c *ClusterRead) lists(node string) bool {
	for _, n := range c.Nodes {
		if jsstr.String(n["name"]) == node {
			return true
		}
	}
	return false
}

// place puts every host where it says it is, else in the one reachable cluster that lists it, else (while the
// local cluster cannot be read) in the local cluster, since every pre-version-4 host was one of its nodes,
// else standalone.
func (b builder) place() (placed *ordered[[]*vm.VMHostRow], standalone []*vm.VMHostRow) {
	placed = newOrdered[[]*vm.VMHostRow]()
	for i := range b.in.Hosts {
		h := &b.in.Hosts[i]
		where := ""
		if h.Cluster != nil {
			where = *h.Cluster
		}
		if where == "" {
			where = b.placeByName(h)
		}
		if where == "" {
			standalone = append(standalone, h)
			continue
		}
		placed.set(where, append(placed.m[where], h))
	}
	return placed, standalone
}

// placeByName places a host that names no cluster: the cluster that lists its node (the local one when
// several do), else the local cluster while it cannot be read. "" is standalone.
func (b builder) placeByName(h *vm.VMHostRow) string {
	var hits []*ClusterRead
	for j := range b.in.Clusters {
		if b.in.Clusters[j].lists(b.nodeOf(h)) {
			hits = append(hits, &b.in.Clusters[j])
		}
	}
	if len(hits) > 0 {
		for _, c := range hits {
			if c.Name == b.in.Local {
				return c.Name
			}
		}
		return hits[0].Name
	}
	// A version-4 agent that names no cluster says it is standalone; an older one cannot say.
	if l := b.localRead(); l != nil && !l.Answered && !atLeast4(h.Version) {
		return l.Name
	}
	return ""
}

func (b builder) localRead() *ClusterRead {
	for i := range b.in.Clusters {
		if b.in.Clusters[i].Name == b.in.Local {
			return &b.in.Clusters[i]
		}
	}
	if len(b.in.Clusters) == 1 {
		return &b.in.Clusters[0]
	}
	return nil
}

func atLeast4(v *string) bool {
	if v == nil {
		return false
	}
	f, ok := jsstr.ToNumber(*v)
	return ok && f >= 4
}

// holdersOf names the node holding each Lease: the first node whose name is the holder's identity or its
// prefix up to "_" (a kube-controller-manager holds "<node>_<uuid>"); a holder no node matches is named by
// its identity without the suffix.
func holdersOf(c *ClusterRead, nodeNames []string) []Holder {
	holders := []Holder{}
	for _, l := range leases {
		who := c.Leases[l.name]
		if who == "" {
			continue
		}
		node := holderSuffix.ReplaceAllString(who, "")
		for _, n := range nodeNames {
			if who == n || strings.HasPrefix(who, n+"_") {
				node = n
				break
			}
		}
		holders = append(holders, Holder{Label: l.short, Node: node})
	}
	return holders
}

// nodeNamesOf is the nodes Kubernetes lists, then the hosts that report as a node of this cluster, once each.
func nodeNamesOf(c *ClusterRead, byNode *ordered[*vm.VMHostRow]) []string {
	var out []string
	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range c.Nodes {
		if s := jsstr.String(n["name"]); s != "" {
			add(s)
		}
	}
	for _, k := range byNode.keys {
		add(k)
	}
	return out
}

// noteOf is why the Kubernetes half is missing: the line that says the cluster did not answer or that its
// node list failed, without the cluster's name in front.
func noteOf(c *ClusterRead) string {
	if i := slices.IndexFunc(c.Unavailable, whyUnread.MatchString); i >= 0 {
		return clusterLabel.ReplaceAllString(c.Unavailable[i], "")
	}
	return "the cluster did not answer"
}

func (b builder) group(c *ClusterRead, hosts []*vm.VMHostRow) Group {
	byNode := newOrdered[*vm.VMHostRow]()
	for _, h := range hosts {
		byNode.set(b.nodeOf(h), h)
	}
	nodeByName := map[string]map[string]any{}
	for _, n := range c.Nodes {
		if s, ok := n["name"].(string); ok && nodeByName[s] == nil {
			nodeByName[s] = n
		}
	}
	nodeNames := nodeNamesOf(c, byNode)
	holders := holdersOf(c, nodeNames)
	cards := []Card{}
	for _, node := range nodeNames {
		h := byNode.m[node]
		var holds []string
		for _, l := range leases {
			if slices.Contains(holders, Holder{l.short, node}) {
				holds = append(holds, l.label)
			}
		}
		id, f := node, nodeFacts{node: nodeByName[node], nodePods: c.NodePods[node], holds: holds, kubernetesKnown: c.Answered, hostsUnread: b.in.HostsUnread}
		if h != nil {
			id, f.lastAction = h.Name, b.lastAction[h.Name]
		}
		cl := c.Name
		cards = append(cards, newCard(id, node, &cl, h, f))
	}
	sortCards(cards)
	g := Group{Name: c.Name, Reachable: c.Answered, Holders: holders, Cards: cards}
	if !c.Answered {
		n := noteOf(c)
		g.Note = &n
	}
	return g
}

func groupCards(gs []Group) [][]Card {
	out := make([][]Card, len(gs))
	for i := range gs {
		out[i] = gs[i].Cards
	}
	return out
}
