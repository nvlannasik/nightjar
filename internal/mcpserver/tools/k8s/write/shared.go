// Package write ports the write tools (handlers/remediation/{shared,workload,rollback,flux,orphan,node}.ts):
// rollout restart, set image / resources, scale, delete pod, rollout undo, flux reconcile, delete
// orphan, cordon, uncordon and drain. They
// change a live cluster and run only after a human approved a card, after a dry run. They are
// registered only under MCP_ENABLE_WRITE_TOOLS (the catalog marks them write).
//
// Every request goes through the REST client with the verb, path, patch content type and query
// the TypeScript handler sent (testdata/*.requests.json), so a write is the same call to the
// apiserver. Namespace and name are path segments the client validates: a name holding "/" or ".."
// is refused before any request, never read as another path.
package write

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// env is what every write tool needs: the clients, the guardrails and a clock.
type env struct {
	c      *k8s.Clients
	guard  k8s.Guard
	now    func() time.Time
	minAge int // MIN_ORPHAN_AGE_DAYS
}

// Tools returns the write tools; the registry lists them only when write tools are enabled.
func Tools(c *k8s.Clients, cfg mcpserver.Config) []mcpserver.Tool { return toolsAt(c, cfg, time.Now) }

func toolsAt(c *k8s.Clients, cfg mcpserver.Config, now func() time.Time) []mcpserver.Tool {
	e := env{c, k8s.NewGuard(cfg), now, cfg.MinOrphanAgeDays}
	return []mcpserver.Tool{e.rolloutRestart(), e.rolloutUndo(), e.setImage(), e.setResources(), e.scale(), e.deletePod(), e.fluxReconcile(), e.deleteOrphan(), e.cordon(), e.uncordon(), e.drain()}
}

// run is withUpstream("kubernetes", label, fn): the client is built lazily in TypeScript, so a
// server with no kubeconfig failed here, per call, after the arguments were checked.
func (e env) run(label string, fn func(rc rest.Interface) (any, error)) (any, error) {
	err := e.c.Ready()
	if err == nil {
		var out any
		if out, err = fn(e.c.Raw()); err == nil {
			return out, nil
		}
	}
	return nil, mcpserver.WithUpstream(k8s.Service, label, err)
}

// isoNow is new Date().toISOString().
func (e env) isoNow() string { return e.now().UTC().Format("2006-01-02T15:04:05.000Z") }

// kindPlural names the workload kinds the tools accept.
var kindPlural = map[string]string{"deployment": "deployments", "statefulset": "statefulsets", "daemonset": "daemonsets"}

func kindOf(a mcpserver.Args) string {
	if k := a.Str("kind"); k != "" {
		return k
	}
	return "deployment" // zod: .optional().default("deployment")
}

func dryOf(a mcpserver.Args) bool { d, _ := a.Bool("dry_run"); return d }

// at addresses an object: prefix is "apis/apps/v1" or "api/v1"; ns and name are validated path
// segments (an empty ns or name is left out: a cluster-scoped object, or a list).
func at(r *rest.Request, prefix, ns, resource, name string) *rest.Request {
	r = r.AbsPath(prefix)
	if ns != "" {
		r = r.Namespace(ns)
	}
	r = r.Resource(resource)
	if name != "" {
		r = r.Name(name)
	}
	return r
}

func workloadReq(r *rest.Request, kind, ns, name string) *rest.Request {
	return at(r, "apis/apps/v1", ns, kindPlural[kind], name)
}

// send runs r and decodes the answer into out (nil: ignore it).
func send(ctx context.Context, r *rest.Request, out any) error {
	res := r.MaxRetries(0).Do(ctx)
	if err := res.Error(); err != nil { // Error, not Raw: only it reads the API's own Status message
		return err
	}
	raw, err := res.Raw()
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// sendPatch sends body as the patch r was built for; dry is the server-side dry run (validated,
// nothing persists).
func sendPatch(ctx context.Context, r *rest.Request, body any, dry bool, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	r = r.Body(b)
	if dry {
		r = r.Param("dryRun", "All")
	}
	return send(ctx, r, out)
}

// ---- the workload as the tools read it ----

type container struct {
	Name      string          `json:"name"`
	Image     *string         `json:"image"`
	Resources json.RawMessage `json:"resources"`
}

type workload struct {
	Metadata struct {
		UID         string            `json:"uid"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Replicas *float64        `json:"replicas"`
		Template json.RawMessage `json:"template"`
	} `json:"spec"`
}

func (w workload) containers() []container {
	var t struct {
		Spec struct {
			Containers []container `json:"containers"`
		} `json:"spec"`
	}
	_ = json.Unmarshal(w.Spec.Template, &t)
	return t.Spec.Containers
}

func readWorkload(ctx context.Context, rc rest.Interface, kind, ns, name string) (workload, error) {
	var w workload
	return w, send(ctx, workloadReq(rc.Get(), kind, ns, name), &w)
}

// findContainer resolves `container`; omitted, it resolves only when unambiguous (one container).
func findContainer(cs []container, name, label string) (container, error) {
	names := make([]string, len(cs))
	for i, c := range cs {
		names[i] = c.Name
	}
	if name == "" {
		if len(cs) == 1 {
			return cs[0], nil
		}
		return container{}, fmt.Errorf("%s has %d containers (%s) — specify \"container\"", label, len(cs), strings.Join(names, ", "))
	}
	for _, c := range cs {
		if c.Name == name {
			return c, nil
		}
	}
	return container{}, fmt.Errorf("container \"%s\" not found in %s (has: %s)", name, label, strings.Join(names, ", "))
}

func workloadLabel(kind, ns, name string) string { return fmt.Sprintf("%s `%s/%s`", kind, ns, name) }

// ---- the GitOps PR-flow preview (DESIGN_gitops_pr_remediation.md §4.1) ----

type gitOpsChange struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

type helmRef struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type preview struct {
	GitOpsPrEligible bool           `json:"gitOpsPrEligible"`
	Source           string         `json:"source"`
	HelmRelease      helmRef        `json:"helmRelease"`
	Workload         string         `json:"workload"`
	Action           string         `json:"action"`
	Container        string         `json:"container,omitempty"`
	Component        string         `json:"component,omitempty"`
	Changes          []gitOpsChange `json:"changes"`
	Message          string         `json:"message"`
}

// previewOrRefuse: when the workload is a Flux HelmRelease AND this is a dry run, the structured
// PR preview the agent routes over SQS to the private-network GitOps handler; otherwise a refusal
// (the execute path never patches a GitOps-managed workload directly, and Kustomize / plain Helm
// are not PR-eligible). nil, nil means the workload is not GitOps-managed: proceed.
func previewOrRefuse(labels map[string]string, target string, dry bool, p preview) (*preview, error) {
	v := k8s.GitOpsVerdictOf(labels, target)
	if !v.Managed {
		return nil, nil
	}
	if !v.PREligible || !dry {
		return nil, &mcpserver.ValidationError{Msg: v.RefuseMessage}
	}
	p.GitOpsPrEligible, p.Source = true, v.Source
	p.HelmRelease = helmRef{v.HelmRelease.Name, v.HelmRelease.Namespace}
	p.Component = labels["app.kubernetes.io/component"] // disambiguates the values sub-tree of a multi-component chart
	p.Message = v.RefuseMessage
	if p.Changes == nil {
		p.Changes = []gitOpsChange{}
	}
	return &p, nil
}

// ---- zod's refusals, printed as a ZodError's message is: its issues, pretty-printed ----

type zodIssue struct {
	Origin    string   `json:"origin,omitempty"`
	Expected  string   `json:"expected,omitempty"`
	Format    string   `json:"format,omitempty"`
	Code      string   `json:"code"`
	Minimum   *int     `json:"minimum,omitempty"`
	Inclusive *bool    `json:"inclusive,omitempty"`
	Path      []string `json:"path"`
	Message   string   `json:"message"`
}

type issues []zodIssue

// str is z.string().min(1).
func (is *issues) str(a mcpserver.Args, key string) {
	if a.Str(key) == "" {
		one, yes := 1, true
		*is = append(*is, zodIssue{Origin: "string", Code: "too_small", Minimum: &one, Inclusive: &yes, Path: []string{key},
			Message: "Too small: expected string to have >=1 characters"})
	}
}

// integer is z.number().int().min(minimum), for a key present in the arguments.
func (is *issues) integer(a mcpserver.Args, key string, minimum int) {
	v, ok := a[key].(float64)
	if !ok {
		return
	}
	switch {
	case v != math.Trunc(v):
		*is = append(*is, zodIssue{Expected: "int", Format: "safeint", Code: "invalid_type", Path: []string{key},
			Message: "Invalid input: expected int, received number"})
	case v < float64(minimum):
		yes := true
		*is = append(*is, zodIssue{Origin: "number", Code: "too_small", Minimum: &minimum, Inclusive: &yes, Path: []string{key},
			Message: fmt.Sprintf("Too small: expected number to be >=%d", minimum)})
	}
}

func (is *issues) custom(msg string) {
	*is = append(*is, zodIssue{Code: "custom", Path: []string{}, Message: msg})
}

func (is issues) err() error {
	if len(is) == 0 {
		return nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode([]zodIssue(is)); err != nil {
		return errors.New("invalid arguments")
	}
	return &mcpserver.ValidationError{Msg: strings.TrimSuffix(b.String(), "\n")}
}
