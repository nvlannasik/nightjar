package api

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
)

// Go's url.Error hides only a password: a token in the query or as the user name stays in the text of a
// transport error, and that text reaches a read_only viewer. The long one puts the cut to 300 inside the user info.
var transportErrors = map[string]error{
	"query token": errors.New(`Post "http://127.0.0.1:41099/mcp?token=QUERYSECRET": EOF`),
	"user token":  errors.New(`Post "http://USERSECRET1234@127.0.0.1:41099/mcp": EOF`),
	"cut in user": errors.New(strings.Repeat("x", 270) + ` Post "http://CUTSECRET0123456789ABCDEF@h.test/mcp": EOF`),
}

var secrets = []string{"QUERYSECRET", "USERSECRET", "CUTSECRET", "CUTSEC"}

func TestInventoryReasonRedactsTheURLsOfATransportError(t *testing.T) {
	for name, terr := range transportErrors {
		fx := newClustersRig(t, &toolFake{err: map[string]error{"": terr}})
		code, body := fx.get("/clusters/dev/inventory")
		if code != 503 || !strings.Contains(body, "cluster_unreachable") {
			t.Fatalf("%s: %d %s", name, code, body)
		}
		for _, s := range secrets {
			if strings.Contains(body, s) {
				t.Errorf("%s: %s reached %s", name, s, body)
			}
		}
		if !strings.Contains(fx.logs.String(), `"level":"WARN"`) || !strings.Contains(fx.logs.String(), "SECRET") {
			t.Errorf("%s: the raw error belongs in the log: %s", name, fx.logs.String())
		}
	}
}

func TestToolsErrorRedactsTheURLsOfATransportError(t *testing.T) {
	for name, terr := range transportErrors {
		fx := topoRig(t, &toolList{err: terr}, fullConfig())
		code, body := fx.get("/topology")
		top := sameJSON[gen.Topology](t, body)
		if code != 200 || top.ToolsError == nil {
			t.Fatalf("%s: %d %s", name, code, body)
		}
		for _, s := range secrets {
			if strings.Contains(body, s) {
				t.Errorf("%s: %s reached %s", name, s, body)
			}
		}
	}
}

// A request that waited behind another viewer's hung read gets that read's reason, not "unavailable", and is
// not held for a second full read.
func TestAWaiterGetsTheLoadersFailureWithoutAnotherRead(t *testing.T) {
	old := inventoryWait
	inventoryWait = 300 * time.Millisecond
	defer func() { inventoryWait = old }()
	f := &toolFake{hang: true}
	fx := newClustersRig(t, f)
	type res struct {
		code int
		body string
	}
	tok, _ := fx.signIn("reader", "read_only") // once: concurrent sign-ins of one user are throttled
	out := make(chan res, 2)
	var wg sync.WaitGroup
	start := time.Now()
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := fx.do(req{method: "GET", path: "/api/v1/clusters/stg/inventory", token: tok})
			out <- res{rec.Code, rec.Body.String()}
		}()
		time.Sleep(50 * time.Millisecond) // the first is the loader
	}
	wg.Wait()
	close(out)
	for r := range out {
		if r.code != 503 || !strings.Contains(r.body, "cluster_unreachable") || !strings.Contains(r.body, "stg did not answer within") {
			t.Errorf("%d %s", r.code, r.body)
		}
	}
	if f.count() != 1 || time.Since(start) > 600*time.Millisecond {
		t.Errorf("%d reads in %s", f.count(), time.Since(start))
	}
}

// The inventory of a cluster with nothing in it, and of a scan that stopped at its ceiling.
func TestInventoryOfNoNamespacesAndOfAPartialScan(t *testing.T) {
	for name, tc := range map[string]struct {
		raw      string
		complete bool
		n        int
	}{
		"none":    {`{"scanned":{"namespaces":0,"complete":true,"configMaps":true},"namespaces":[],"fluxRevisions":[]}`, true, 0},
		"partial": {`{"scanned":{"namespaces":1,"complete":false},"namespaces":[{"name":"shop","system":false,"workloads":[],"services":[],"ingresses":[]}]}`, false, 1},
	} {
		fx := newClustersRig(t, &toolFake{reply: map[string]string{"": tc.raw}})
		code, body := fx.get("/clusters/dev/inventory")
		inv := sameJSON[gen.Inventory](t, body)
		if code != 200 || inv.Scanned.Complete != tc.complete || len(inv.Namespaces) != tc.n || inv.Namespaces == nil {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}
