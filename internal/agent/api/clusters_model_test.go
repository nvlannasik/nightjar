package api

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// --- the model

type modelFake struct {
	mu    sync.Mutex
	asked [][2]string
	model *onboarding.ClusterModel
}

func (m *modelFake) peek(_ context.Context, cluster, ns string) *onboarding.ClusterModel {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, [2]string{cluster, ns})
	return m.model
}

func sampleModel() *onboarding.ClusterModel {
	applied := "abc123"
	return &onboarding.ClusterModel{
		Snapshot: onboarding.Snapshot{At: "2026-12-01T00:00:00.000Z", AppliedRevision: &applied},
		Nodes: []onboarding.Node{
			{ID: "host/shop/shop.example.com", Kind: "host", Namespace: "shop", Host: "shop.example.com"},
			{ID: "svc/shop/web", Kind: "service", Namespace: "shop", Name: "web"},
			{ID: "wl/shop/web", Kind: "workload", Namespace: "shop", Name: "web", WorkloadKind: "Deployment"},
		},
		Edges: []onboarding.Edge{
			{From: "host/shop/shop.example.com", To: "svc/shop/web", Kind: "routes", Certainty: "declared", Evidence: []onboarding.Evidence{{Type: "k8s", Ref: "Ingress/shop/web"}}},
			{From: "wl/shop/web", To: "svc/shop/db", Kind: "depends", Certainty: "configured", Role: "app", Evidence: []onboarding.Evidence{{Type: "env", Workload: "web", Via: "DB_HOST"}, {Type: "metric", Query: "up"}}},
		},
		External: []onboarding.External{{Workload: "wl/shop/web", Host: "api.example.com", Via: "PAY_URL"}},
		ChangeAt: onboarding.ChangeAt{{ID: "wl/shop/web", Keys: onboarding.Keys{Image: &sqsgitops.GitKey{Path: "apps/web.yaml", Line: 12, Key: "image.tag", GitValue: "1.2", Drift: true}}}},
		Unknowns: []string{"the inventory is partial"},
	}
}

func modelRig(t *testing.T, m *modelFake, opts ...func(*Deps)) *rig {
	return newClustersRig(t, okFake(), append([]func(*Deps){func(d *Deps) { d.Model = m.peek }}, opts...)...)
}

func TestModelIsTheContractsShape(t *testing.T) {
	m := &modelFake{model: sampleModel()}
	fx := modelRig(t, m)
	code, body := fx.get("/clusters/stg/model")
	if code != 200 {
		t.Fatal(code, body)
	}
	if len(m.asked) != 1 || m.asked[0] != [2]string{"stg", ""} {
		t.Errorf("asked %v", m.asked)
	}
	out := sameJSON[struct {
		Model *gen.ClusterModel `json:"model"`
	}](t, body)
	cm := out.Model
	if cm == nil || len(cm.Nodes) != 3 || *cm.Nodes[2].WorkloadKind != "Deployment" || cm.Nodes[2].Name == nil || cm.Nodes[0].Name != nil || *cm.Nodes[0].Host != "shop.example.com" {
		t.Fatalf("nodes: %+v", cm)
	}
	e := cm.Edges[1]
	if e.Role == nil || *e.Role != "app" || cm.Edges[0].Role != nil || *e.Evidence[0].Via != "DB_HOST" || *e.Evidence[1].Query != "up" || e.Evidence[1].Ref != nil {
		t.Errorf("edge: %+v", e)
	}
	k := cm.ChangeAt["wl/shop/web"]
	if k.Image == nil || k.Image.GitValue != "1.2" || !k.Image.Drift || k.Image.Line != 12 || k.Replicas != nil {
		t.Errorf("change_at: %+v", k)
	}
	if cm.Snapshot.AppliedRevision == nil || cm.Snapshot.RepoRevision != nil || cm.External[0].Via != "PAY_URL" || cm.Unknowns[0] != "the inventory is partial" {
		t.Errorf("snapshot/external/unknowns: %+v", cm)
	}
}

func TestAnEmptyModelHasEmptyListsNotNull(t *testing.T) {
	fx := modelRig(t, &modelFake{model: &onboarding.ClusterModel{}})
	_, body := fx.get("/clusters/dev/model")
	for _, want := range []string{`"nodes":[]`, `"edges":[]`, `"external":[]`, `"unknowns":[]`, `"change_at":{}`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s is not in %s", want, body)
		}
	}
}

// Null while it is being built; the request never waits for the build.
func TestModelIsNullWhileItIsBeingBuilt(t *testing.T) {
	m := &modelFake{}
	fx := modelRig(t, m)
	if code, body := fx.get("/clusters/dev/model"); code != 200 || strings.TrimSpace(body) != `{"model":null}` {
		t.Fatal(code, body)
	}
	if m.asked[0] != [2]string{"dev", ""} {
		t.Errorf("asked %v", m.asked)
	}
	nobody := newClustersRig(t, okFake())
	if code, body := nobody.get("/clusters/dev/model"); code != 200 || strings.TrimSpace(body) != `{"model":null}` {
		t.Errorf("no cache yet: %d %s", code, body)
	}
}

// The Slack tour keys a single-cluster agent's models by "", and the page must read the same entry.
func TestAnAgentWithoutARegistryReadsTheModelUnderTheEmptyName(t *testing.T) {
	m := &modelFake{}
	fx := newRig(t, func(d *Deps) { d.Hosts, d.Model = okFake(), m.peek })
	fx.get("/clusters/local/model")
	if len(m.asked) != 1 || m.asked[0] != [2]string{"", ""} {
		t.Errorf("asked %v", m.asked)
	}
}

// The model is the whole cluster's: a namespace in the query starts no build of its own, however many are invented.
func TestAQueryNamespaceIsIgnored(t *testing.T) {
	m := &modelFake{}
	fx := modelRig(t, m)
	for _, q := range []string{"?ns=shop", "?ns=invented-1", "?ns=Not%20A%20Name"} {
		if code, body := fx.get("/clusters/dev/model" + q); code != 200 || strings.TrimSpace(body) != `{"model":null}` {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	for _, a := range m.asked {
		if a != [2]string{"dev", ""} {
			t.Errorf("asked %v", m.asked)
		}
	}
}
