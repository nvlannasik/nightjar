package gitops

import (
	"context"
	"errors"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

func TestResolveOverlayPath(t *testing.T) {
	hr := sqsgitops.HelmRef{Name: "orders-api", Namespace: "flux-app"}
	const hrObj = `{"metadata":{"labels":{"kustomize.toolkit.fluxcd.io/name":"apps","kustomize.toolkit.fluxcd.io/namespace":"flux-system"}}}`
	for _, c := range []struct {
		name         string
		hr, ks       string
		hrErr, ksErr error
		want         string
		ok           bool
	}{
		{"resolved", hrObj, `{"spec":{"path":"./apps/stg/applications/"}}`, nil, nil, "apps/stg/applications", true},
		{"hr unreadable", "Error: forbidden", "", nil, nil, "", false},
		{"hr transport error", "", "", errors.New("down"), nil, "", false},
		{"hr not json", "nope", "", nil, nil, "", false},
		{"no labels", `{"metadata":{}}`, "", nil, nil, "", false},
		{"ks unreadable", hrObj, "Error: not found", nil, nil, "", false},
		{"ks no path", hrObj, `{"spec":{"path":" "}}`, nil, nil, "", false},
		{"ks not json", hrObj, "<html>", nil, nil, "", false},
	} {
		tools := &scripted{replies: []reply{{c.hr, c.hrErr}, {c.ks, c.ksErr}}}
		got, ok := ResolveOverlayPath(context.Background(), tools, hr)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %q %v, want %q %v", c.name, got, ok, c.want, c.ok)
		}
	}
	// the Kustomization is read by the labels' name and namespace, with the TS CRD coordinates
	tools := &scripted{replies: []reply{{hrObj, nil}, {`{"spec":{"path":"x"}}`, nil}}}
	ResolveOverlayPath(context.Background(), tools, hr)
	want := []map[string]any{
		{"group": "helm.toolkit.fluxcd.io", "version": "v2", "plural": "helmreleases", "namespace": "flux-app", "name": "orders-api"},
		{"group": "kustomize.toolkit.fluxcd.io", "version": "v1", "plural": "kustomizations", "namespace": "flux-system", "name": "apps"},
	}
	same(t, "flux reads", tools.args, anyOf(want))
}

func TestSummarizePods(t *testing.T) {
	h, ok := SummarizePods(`[{"name":"a-1","status":"Running","ready":true,"restarts":2},{"name":"b-1","status":"Running","ready":true}]`, "")
	if !ok || h != (PodHealth{Total: 2, Ready: 2, Restarts: 2}) {
		t.Errorf("%+v %v", h, ok)
	}
	if _, ok := SummarizePods("Error: x", "a-"); ok {
		t.Error("unreadable must not be a healthy zero")
	}
}

type reply struct {
	text string
	err  error
}

// scripted answers each call in order and records its args.
type scripted struct {
	stubTools
	replies []reply
	args    []map[string]any
	n       int
}

func (s *scripted) CallTool(_ context.Context, _ string, a map[string]any) (string, error) {
	s.args = append(s.args, a)
	r := s.replies[min(s.n, len(s.replies)-1)]
	s.n++
	return r.text, r.err
}
