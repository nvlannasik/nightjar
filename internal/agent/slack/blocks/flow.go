package blocks

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// ClusterModel is the onboarding model (agent/onboarding/types.ts) as far as the tour's tables read it.
type ClusterModel struct {
	Snapshot struct {
		RepoRevision string `json:"repoRevision"`
	} `json:"snapshot"`
	Nodes    []ModelNode `json:"nodes"`
	Edges    []ModelEdge `json:"edges"`
	ChangeAt ChangeAt    `json:"changeAt"`
	Unknowns []string    `json:"unknowns"`
}

// ModelNode is a host, service or workload; only the fields its kind carries are set.
type ModelNode struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Host      string `json:"host"`
}

// ModelEdge is one edge with its evidence.
type ModelEdge struct {
	From      string     `json:"from"`
	To        string     `json:"to"`
	Kind      string     `json:"kind"`
	Certainty string     `json:"certainty"`
	Role      string     `json:"role"`
	Evidence  []Evidence `json:"evidence"`
}

// Evidence is one proof of an edge: env (via), metric, or k8s (ref).
type Evidence struct {
	Type string `json:"type"`
	Ref  string `json:"ref"`
	Via  string `json:"via"`
}

// GitKey is where a value is declared in Git.
type GitKey struct {
	Path     string  `json:"path"`
	Line     float64 `json:"line"`
	Key      string  `json:"key"`
	GitValue string  `json:"gitValue"`
	Drift    bool    `json:"drift"`
}

// Change is one node's image/replicas keys.
type Change struct {
	ID              string
	Image, Replicas *GitKey
}

// ChangeAt keeps the object's key order, which a Go map would lose: the rows follow it.
type ChangeAt []Change

// UnmarshalJSON reads the object in source order.
func (c *ChangeAt) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return err
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return err
		}
		ch := Change{ID: k.(string)}
		var v struct{ Image, Replicas *GitKey }
		if err := dec.Decode(&v); err != nil {
			return err
		}
		ch.Image, ch.Replicas = v.Image, v.Replicas
		*c = append(*c, ch)
	}
	return nil
}

// FlowMessage is one of the tour's two flow messages.
type FlowMessage struct {
	Blocks []Block `json:"blocks"`
	Text   string  `json:"text"`
}

var gitUnknownRE = regexp.MustCompile(`GitOps|HelmRelease|declared|ahead|locate`)

func (m ClusterModel) node(id string) *ModelNode {
	for i := range m.Nodes {
		if m.Nodes[i].ID == id {
			return &m.Nodes[i]
		}
	}
	return nil
}

func (m ClusterModel) where(id, ns string) string {
	n := m.node(id)
	switch {
	case n == nil:
		return code(id)
	case n.Kind == "host":
		return code(n.Host)
	case n.Namespace == ns:
		return code(n.Name)
	}
	return code(n.Namespace + "/" + n.Name)
}

func evidenceOf(e ModelEdge) string {
	var parts []string
	for _, x := range e.Evidence {
		switch x.Type {
		case "env":
			parts = append(parts, "env "+x.Via)
		case "metric":
			parts = append(parts, "metric")
		default:
			parts = append(parts, x.Ref)
		}
	}
	return strings.Join(parts, ", ")
}

func bullets(ss []string) []string {
	out := make([]string, len(ss))
	for i, u := range ss {
		out[i] = "• _" + u + "_"
	}
	return out
}

// FlowMessages is flowMessages: the tour's request flow and where-to-change as TWO messages, one
// table each (a message's blocks are refused whole, so a defect in one table must not cost the
// other). Every row is an edge with evidence; an empty side says why it is empty.
func FlowMessages(m ClusterModel, ns string) []FlowMessage {
	var app []ModelEdge
	flow := 0
	for _, e := range m.Edges {
		inNS := func(id string) bool { n := m.node(id); return n != nil && n.Namespace == ns }
		if e.Kind == "routes" || !inNS(e.From) && !inNS(e.To) {
			continue
		}
		flow++
		if e.Role != "telemetry" {
			app = append(app, e)
		}
	}
	telemetry := flow - len(app)
	unknownLines := strings.Join(bullets(m.Unknowns), "\n")
	title := "*Request flow* — " + code(ns)
	if telemetry > 0 {
		plural := "ies"
		if telemetry == 1 {
			plural = "y"
		}
		title += " · " + num(float64(telemetry)) + " telemetry dependenc" + plural + " hidden"
	}
	return []FlowMessage{flowMessage(m, ns, title, app, unknownLines), whereMessage(m, ns)}
}

func flowMessage(m ClusterModel, ns, title string, app []ModelEdge, unknownLines string) FlowMessage {
	if len(app) == 0 {
		t := []string{title, "No calls observed and no dependencies configured in " + code(ns) + "."}
		if len(m.Unknowns) > 0 {
			t = append(t, unknownLines)
		}
		text := strings.Join(t, "\n")
		return FlowMessage{[]Block{tourSection(text)}, text}
	}
	rows := make([][]string, len(app))
	text := []string{title}
	for i, e := range app {
		from, to := m.where(e.From, ns), m.where(e.To, ns)
		rows[i] = []string{from, to, e.Kind + " · " + e.Certainty, evidenceOf(e)}
		text = append(text, "• "+from+" → "+to+" · "+e.Kind+" ("+e.Certainty+") · "+evidenceOf(e))
	}
	bs := append([]Block{tourSection(title)}, tables([]string{"From", "To", "Kind", "Evidence"}, rows, []bool{true, true, false, true})...)
	if len(m.Unknowns) > 0 {
		bs = append(bs, tourSection(unknownLines))
		text = append(text, unknownLines)
	}
	return FlowMessage{bs, strings.Join(text, "\n")}
}

func changeRows(m ClusterModel, ns string) [][]string {
	var rows [][]string
	for _, c := range m.ChangeAt {
		if n := m.node(c.ID); n == nil || n.Namespace != ns {
			continue
		}
		for _, w := range []struct {
			what string
			k    *GitKey
		}{{"image", c.Image}, {"replicas", c.Replicas}} {
			if w.k == nil {
				continue
			}
			key := code(w.k.Key)
			if w.k.Drift {
				key += " · drift: Git says " + code(w.k.GitValue)
			}
			rows = append(rows, []string{m.where(c.ID, ns), w.what, code(w.k.Path + ":" + num(w.k.Line)), key})
		}
	}
	return rows
}

func whereMessage(m ClusterModel, ns string) FlowMessage {
	rows := changeRows(m, ns)
	title := "*Where to change it* — Git"
	if rev := m.Snapshot.RepoRevision; rev != "" {
		title += " at " + code(jsstr.Cut16(rev, 7))
	}
	if len(rows) == 0 {
		t := []string{title, "Nothing located in Git for this namespace."}
		var git []string
		for _, u := range m.Unknowns {
			if gitUnknownRE.MatchString(u) {
				git = append(git, u)
			}
		}
		if len(git) > 0 {
			t = append(t, strings.Join(bullets(git), "\n"))
		}
		text := strings.Join(t, "\n")
		return FlowMessage{[]Block{tourSection(text)}, text}
	}
	text := []string{title}
	for _, r := range rows {
		text = append(text, "• "+r[0]+" "+r[1]+" → "+r[2]+" "+r[3])
	}
	bs := append([]Block{tourSection(title)}, tables([]string{"Workload", "What", "File", "Key"}, rows, []bool{true, false, true, true})...)
	return FlowMessage{bs, strings.Join(text, "\n")}
}
