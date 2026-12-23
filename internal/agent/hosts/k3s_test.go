package hosts

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

// k3s runs one server on SQLite: the kubeadm Leases do not exist there, and "not found" says nobody holds them.
func TestLoadALeaseThatDoesNotExistIsNoLineAndNoHolder(t *testing.T) {
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		if name == "k8s_get_resource" && args["name"] != "kube-scheduler" {
			return `Error: Failed to get Lease: leases.coordination.k8s.io "` + args["name"].(string) + `" not found`, nil
		}
		return healthy(ctx, cluster, name, args)
	}}
	r := read(t, Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second), "dev")
	if len(r.Unavailable) != 0 || len(r.Leases) != 1 || r.Leases["kube-scheduler"] == "" {
		t.Errorf("%q %v", r.Unavailable, r.Leases)
	}
}

func TestTheBudgetOfAK3sServerHasAK3sPartAndStillAddsUp(t *testing.T) {
	m := &Machine{TotalMi: 8000, AvailableMi: 3000, Services: []Service{{"k3s.service", 1500}, {"sshd.service", 10}}}
	b := budgetOf(m, &Pods{WorkingSetMi: 1200, AllocatableMi: 7000})
	sum, keys := 0, []string{}
	for _, p := range b.Parts {
		sum += p.Mi
		keys = append(keys, p.Key)
	}
	if sum != 8000 || !strings.Contains(strings.Join(keys, " "), "k3s") {
		t.Errorf("sum %d parts %+v", sum, b.Parts)
	}
	for _, p := range b.Parts {
		if p.Key == "k3s" && (p.Mi != 1500 || !strings.Contains(p.Label, "scheduler") || !strings.Contains(p.Label, "datastore")) {
			t.Errorf("%+v", p)
		}
	}
}

func TestNoNodeSaysNoAgentReportsWhenTheHostRowsWereNotRead(t *testing.T) {
	cl := ClusterRead{Name: "dev", Answered: true, Nodes: []map[string]any{{"name": "n1", "status": "True", "roles": []any{"control-plane"}}}}
	flagged := func(in Input) bool {
		g := Build(in).Clusters[0]
		for _, f := range g.Cards[0].Flags {
			if strings.Contains(f.Text, "no devops-vm-agent") {
				return true
			}
		}
		return false
	}
	read := Input{Clusters: []ClusterRead{cl}, Local: "dev", Hosts: []vm.VMHostRow{}}
	if !flagged(read) {
		t.Error("rows read and none for this node: flag")
	}
	unread := read
	unread.HostsUnread = true
	if flagged(unread) {
		t.Error("rows not read: the unread list says it, the node is not flagged")
	}
}

// A 403 whose text happens to end in "not found" (the RBAC role it names) is a Lease the agent could not read, not a
// Lease that does not exist.
func TestAForbiddenLeaseReadIsUnavailableEvenIfItsTextEndsInNotFound(t *testing.T) {
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		if name == "k8s_get_resource" && args["name"] != "kube-scheduler" {
			return `Error: Failed to get Lease: leases.coordination.k8s.io "` + args["name"].(string) +
				`" is forbidden: User "agent" cannot get resource "leases": RBAC: clusterrole "lease-reader" not found`, nil
		}
		return healthy(ctx, cluster, name, args)
	}}
	r := read(t, Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second), "dev")
	if len(r.Unavailable) == 0 {
		t.Errorf("a forbidden read reads as a Lease nobody holds: %v", r.Leases)
	}
}
