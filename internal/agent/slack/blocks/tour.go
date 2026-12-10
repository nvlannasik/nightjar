package blocks

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// The cluster tour as Block Kit tables (port of utils/slack/tour-tables.ts), built from
// k8s_cluster_inventory's own result and never from the model's prose, so every name in a table is
// one the cluster returned. The model keeps what only it can write: what each workload is for.

// Tour is a tour message: Text is the same facts as mrkdwn (the notification text, the fallback
// when Slack refuses the blocks).
type Tour struct {
	Blocks []Block `json:"blocks"`
	Text   string  `json:"text"`
}

type managedBy struct {
	Type, Name, Namespace, Chart, Path string
}

type detailWorkload struct {
	Kind, Name string
	Ready      *float64
	Desired    *float64
	Images     []string
	ManagedBy  managedBy
	Schedule   string
}

type invService struct {
	Name, Type string
	Ports      []string
}

type invIngress struct {
	Name  string
	Hosts []string
}

type invNamespace struct {
	Name      string
	Workloads []json.RawMessage
	Hosts     []string
	Services  json.RawMessage // presence, not content, picks the overview shape
	Ingresses []invIngress
}

type inventory struct {
	Scanned struct {
		Namespaces float64
		Complete   bool
	}
	Namespaces []invNamespace
}

const unmanaged = "not managed by GitOps"

func code(s string) string { return "`" + s + "`" }

func tourSection(text string) Block {
	return Block{{"type", "section"}, {"text", Block{{"type", "mrkdwn"}, {"text", text}}}}
}

func num(f float64) string { return jsstr.NumberString(f) }

func ownerOf(m managedBy) string {
	suffix := func(s string) string {
		if s != "" {
			return " · " + s
		}
		return ""
	}
	switch m.Type {
	case "helmrelease":
		return "HelmRelease " + code(m.Namespace+"/"+m.Name) + suffix(m.Chart)
	case "kustomization":
		return "Kustomization " + code(m.Namespace+"/"+m.Name) + suffix(m.Path)
	case "helm":
		return "Helm" + suffix(m.Chart)
	}
	return unmanaged
}

// ownerString is owner() for an overview's "helmrelease flux-app/x" string.
func ownerString(m string) string {
	typ, ref, _ := strings.Cut(m, " ")
	if i := strings.Index(ref, " "); i >= 0 {
		ref = ref[:i] // JS split(" ") keeps only the second field
	}
	switch typ {
	case "helmrelease":
		return "HelmRelease " + code(ref)
	case "kustomization":
		return "Kustomization " + code(ref)
	case "helm":
		return "Helm"
	}
	return unmanaged
}

var overviewRE = regexp.MustCompile(`^([^` + ws + `]+) ([^` + ws + `]+) — ([^\n\r\x{2028}\x{2029}]+)$`)

// overviewLine: "Deployment storefront — helmrelease flux-app/storefront" becomes
// "`storefront` Deployment · HelmRelease `flux-app/storefront`".
func overviewLine(w string) string {
	if m := overviewRE.FindStringSubmatch(w); m != nil {
		return code(m[2]) + " " + m[1] + " · " + ownerString(m[3])
	}
	return w
}

func parseInventory(raw string) (inventory, bool) {
	var inv inventory
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if raw == "" || start < 0 || end <= start {
		return inv, false
	}
	body := raw[start : end+1]
	if json.Unmarshal([]byte(body), &inv) != nil || len(inv.Namespaces) == 0 || !strings.Contains(body, `"scanned"`) {
		return inv, false
	}
	return inv, true
}

func tables(header []string, rows [][]string, wrapped []bool) []Block {
	var out []Block
	cols := make([]Block, len(wrapped))
	for i, w := range wrapped {
		cols[i] = Block{{"is_wrapped", w}}
	}
	for i := 0; i < len(rows); i += maxRows {
		hr := make([]Block, len(header))
		for j, h := range header {
			hr[j] = head(h)
		}
		all := [][]Block{hr}
		for _, r := range rows[i:min(i+maxRows, len(rows))] {
			cs := make([]Block, len(r))
			for j, c := range r {
				cs[j] = cell(c)
			}
			all = append(all, cs)
		}
		out = append(out, Block{{"type", "table"}, {"column_settings", cols}, {"rows", all}})
	}
	return out
}

// TourBlocks is tourBlocks: ok=false for anything that is not an inventory, and the caller posts the
// reply as before. Two shapes, picked by the payload: an overview's workloads are one-line strings,
// a namespace in detail carries objects.
func TourBlocks(raw string) (Tour, bool) {
	inv, ok := parseInventory(raw)
	if !ok {
		return Tour{}, false
	}
	partial := ""
	if !inv.Scanned.Complete {
		partial = "\n_Partial inventory — the scan hit its ceiling after " + num(inv.Scanned.Namespaces) + " namespace(s); what is missing is not shown._"
	}
	anyString, noServices := false, true
	for _, n := range inv.Namespaces {
		for _, w := range n.Workloads {
			anyString = anyString || len(w) > 0 && w[0] == '"'
		}
		noServices = noServices && len(n.Services) == 0
	}
	if anyString || noServices {
		return overviewTour(inv, partial), true
	}
	return detailTour(inv, partial), true
}

func codes(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = code(s)
	}
	return out
}

func overviewTour(inv inventory, partial string) Tour {
	rows := make([][]string, len(inv.Namespaces))
	title := "*Cluster inventory* — " + num(float64(len(inv.Namespaces))) + " namespace(s), read from " + code("k8s_cluster_inventory") + partial
	lines := []string{title}
	for i, n := range inv.Namespaces {
		ws := make([]string, len(n.Workloads))
		for j, w := range n.Workloads {
			var s string
			if json.Unmarshal(w, &s) != nil {
				s = "[object Object]"
			}
			ws[j] = overviewLine(s)
		}
		rows[i] = []string{n.Name, strings.Join(ws, "\n"), strings.Join(n.Hosts, "\n")}
		line := "• *" + n.Name + "*: " + emptyCellText
		if len(ws) > 0 {
			line = "• *" + n.Name + "*: " + strings.Join(ws, "; ")
		}
		if len(n.Hosts) > 0 {
			line += " · Ingress " + strings.Join(codes(n.Hosts), ", ")
		}
		lines = append(lines, line)
	}
	bs := append([]Block{tourSection(title)}, tables([]string{"Namespace", "Workloads", "Ingress"}, rows, []bool{false, true, true})...)
	return Tour{bs, strings.Join(lines, "\n")}
}

func detailTour(inv inventory, partial string) Tour {
	var blocks []Block
	var text []string
	for _, n := range inv.Namespaces {
		b, t := namespaceTour(n, partial)
		blocks, text = append(blocks, b...), append(text, t...)
	}
	return Tour{blocks, strings.Join(text, "\n")}
}

// extraLines is the namespace's Services and Ingress lines.
func extraLines(n invNamespace) []string {
	var svcs []invService
	_ = unmarshalLoose(n.Services, &svcs)
	var svcParts, hosts []string
	for _, s := range svcs {
		svcParts = append(svcParts, code(s.Name)+" "+s.Type+" "+strings.Join(s.Ports, ", "))
	}
	for _, i := range n.Ingresses {
		hosts = append(hosts, codes(i.Hosts)...)
	}
	var extra []string
	if len(svcParts) > 0 {
		extra = append(extra, "*Services:* "+strings.Join(svcParts, " · "))
	}
	if len(hosts) > 0 {
		extra = append(extra, "*Ingress:* "+strings.Join(hosts, ", "))
	}
	return extra
}

func workloadRow(w detailWorkload) (row []string, line string) {
	kind, ready, sched, rdy := w.Kind, emptyCellText, "", ""
	if w.Schedule != "" {
		kind, sched = w.Kind+" "+code(w.Schedule), " "+code(w.Schedule)
	}
	if w.Ready != nil && w.Desired != nil {
		ready = num(*w.Ready) + "/" + num(*w.Desired)
		rdy = " " + ready
	}
	imgs, owner := codes(w.Images), ownerOf(w.ManagedBy)
	row = []string{code(w.Name), kind, ready, strings.Join(imgs, "\n"), owner}
	return row, "• " + code(w.Name) + " " + w.Kind + sched + rdy + " · " + strings.Join(imgs, ", ") + " · " + owner
}

func namespaceTour(n invNamespace, partial string) ([]Block, []string) {
	title := "*Namespace " + code(n.Name) + "* — " + num(float64(len(n.Workloads))) + " workload(s)" + partial
	blocks, text := []Block{tourSection(title)}, []string{title}
	var rows [][]string
	for _, raw := range n.Workloads {
		var w detailWorkload
		_ = json.Unmarshal(raw, &w)
		row, line := workloadRow(w)
		rows, text = append(rows, row), append(text, line)
	}
	if len(rows) > 0 {
		blocks = append(blocks, tables([]string{"Workload", "Kind", "Ready", "Image", "Managed by"}, rows, []bool{true, false, false, true, true})...)
	}
	if extra := extraLines(n); len(extra) > 0 {
		blocks = append(blocks, tourSection(strings.Join(extra, "\n")))
		text = append(text, extra...)
	}
	return blocks, text
}
