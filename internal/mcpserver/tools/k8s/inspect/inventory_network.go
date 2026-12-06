package inspect

type labelled struct {
	name   string
	labels map[string]string
}

// shapeNetwork fills each namespace's Services (with what their selector can reach) and Ingresses.
func shapeNetwork(in inventoryInput, byNs map[string]*nsRow) {
	// What a Service's selector can reach: pod-template labels of the namespace's long-running
	// workloads. A CronJob's pods are not a Service backend, so they are not candidates.
	podLabels := map[string][]labelled{}
	for _, group := range [][]workloadObj{in.deployments, in.statefulsets, in.daemonsets} {
		for _, w := range group {
			podLabels[w.Metadata.Namespace] = append(podLabels[w.Metadata.Namespace], labelled{w.Metadata.Name, w.Spec.Template.Metadata.Labels})
		}
	}
	for _, s := range in.services {
		if ns := byNs[s.Metadata.Namespace]; ns != nil {
			ns.Services = append(ns.Services, serviceRowOf(s, podLabels[s.Metadata.Namespace]))
		}
	}
	for _, i := range in.ingresses {
		if ns := byNs[i.Metadata.Namespace]; ns != nil {
			ns.Ingresses = append(ns.Ingresses, ingressRow{i.Metadata.Name, ingressHosts(i), ingressBackends(i)})
		}
	}
}

func matchesAll(selector, labels map[string]string) bool {
	for k, v := range selector {
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}

func ingressHosts(i ingressObj) []string {
	hosts := []string{}
	for _, r := range i.Spec.Rules {
		if r.Host != "" {
			hosts = append(hosts, r.Host)
		}
	}
	return hosts
}

func ingressBackends(i ingressObj) []backend {
	out := []backend{}
	seen := map[string]bool{}
	add := func(host string, ref backendRef) {
		if ref.Service == nil || ref.Service.Name == "" || seen[host+"\x00"+ref.Service.Name] {
			return
		}
		seen[host+"\x00"+ref.Service.Name] = true
		out = append(out, backend{host, ref.Service.Name})
	}
	add("*", i.Spec.DefaultBackend)
	for _, r := range i.Spec.Rules {
		host := r.Host
		if host == "" { // `r.host ?? "*"`: an absent host
			host = "*"
		}
		for _, p := range r.HTTP.Paths {
			add(host, p.Backend)
		}
	}
	return out
}

// overview is the whole-cluster answer: one line per workload, owner included, Ingress hosts, no
// images, replicas or ports. The agent compacts every tool result to 8000 chars and the full
// inventory of the live 21-namespace cluster was 16 379: an overview cut there loses namespaces
// from its middle and still reads as complete.
type overview struct {
	Scanned    invScanned   `json:"scanned"`
	Detail     string       `json:"detail"`
	Namespaces []overviewNs `json:"namespaces"`
}

type overviewNs struct {
	Name      string   `json:"name"`
	System    bool     `json:"system"`
	Workloads []string `json:"workloads"`
	Hosts     []string `json:"hosts"`
}

func ownerText(m ownerRef) string {
	if m.Type == "helmrelease" || m.Type == "kustomization" {
		return m.Type + " " + *m.Namespace + "/" + m.Name
	}
	return m.Type
}

// overviewOf: ponytail, ~200 workloads before it reaches the cap too; page by namespace then.
func overviewOf(inv inventory) overview {
	out := overview{inv.Scanned, "Overview only. Call again with `namespace` for images, ready/desired, Services and ports, CronJob schedules.", []overviewNs{}}
	for _, n := range inv.Namespaces {
		row := overviewNs{n.Name, n.System, []string{}, []string{}}
		for _, w := range n.Workloads {
			row.Workloads = append(row.Workloads, w.Kind+" "+w.Name+" — "+ownerText(w.Managed))
		}
		for _, i := range n.Ingresses {
			row.Hosts = append(row.Hosts, i.Hosts...)
		}
		out.Namespaces = append(out.Namespaces, row)
	}
	return out
}

func serviceRowOf(s serviceObj, candidates []labelled) serviceRow {
	serves := []string{}
	if len(s.Spec.Selector) > 0 { // no selector (ExternalName, hand-managed Endpoints): no edge, rather than a guessed one
		for _, w := range candidates {
			if matchesAll(s.Spec.Selector, w.labels) {
				serves = append(serves, w.name)
			}
		}
	}
	typ := s.Spec.Type
	if typ == "" {
		typ = "ClusterIP"
	}
	ports := []string{}
	for _, p := range s.Spec.Ports {
		ports = append(ports, portText(p.Port, p.Protocol, p.TargetPort))
	}
	return serviceRow{s.Metadata.Name, typ, serves, ports}
}
