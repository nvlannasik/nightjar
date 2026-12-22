package api

import (
	"context"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

// historySource records the time left on the request context its history read got: that read runs outside
// the cache, under the request's own budget.
type historySource struct {
	hostsFake
	left chan time.Duration
}

func (h *historySource) History(ctx context.Context, _ string, _ int) ([]vm.StoredPoint, error) {
	dl, _ := ctx.Deadline()
	h.left <- time.Until(dl)
	return nil, nil
}

// E2: a route may state its own time budget; every other route keeps 10 s. The body limit and the requests
// in flight are the gate's own and do not change with it (TestBodyLimit and the in-flight tests pin those).
func TestRouteBudget(t *testing.T) {
	src := &historySource{hostsFake: hostsFake{hosts: []vm.VMHostRow{{Name: "vm-1", Version: ptr("4")}}}, left: make(chan time.Duration, 1)}
	fx := newHostsRig(t, src)
	if code, body := fx.get("/hosts/vm-1"); code != 200 {
		t.Fatal(code, body)
	}
	if left := <-src.left; left < 20*time.Second || left > 26*time.Second {
		t.Errorf("a hosts request has %s left, want about 26 s", left)
	}
	tok, _ := fx.signIn("root", "admin")
	fx.do(req{method: "GET", path: "/api/v1/users", token: tok})
	if left := time.Until(fx.users.listed); left > 10*time.Second || left < 5*time.Second {
		t.Errorf("/users has %s left, want about 10 s", left)
	}
	for op, want := range map[string]time.Duration{"listHosts": 26 * time.Second, "listClusterHosts": 26 * time.Second, "getHost": 26 * time.Second,
		"getClusterInventory": 11 * time.Second, "getTopology": requestBudget, "listClusters": requestBudget, "getClusterModel": requestBudget, "listUsers": requestBudget} {
		if got := budgetOf(op); got != want {
			t.Errorf("%s has %s, want %s", op, got, want)
		}
	}
}
