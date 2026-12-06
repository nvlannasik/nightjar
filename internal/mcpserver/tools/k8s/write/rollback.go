package write

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/inspect"
)

// k8s_rollout_undo puts a Deployment's pod template back to an older ReplicaSet's, as
// `kubectl rollout undo --to-revision` does. Not k8s_set_image: every image here is :latest, so a
// bad rollout is a template change (env, args, resources, probes), not a tag. The agent's rollback
// gate decides WHICH revision (the one before the change its timeline names); this only refuses
// what cannot be done.

const (
	revisionAnnotation = "deployment.kubernetes.io/revision"
	// revisionPath is revisionAnnotation as a JSON Pointer (the "/" is written ~1).
	revisionPath = "/metadata/annotations/deployment.kubernetes.io~1revision"
)

type replicaSet struct {
	Metadata struct {
		Annotations     map[string]string `json:"annotations"`
		OwnerReferences []struct {
			Controller bool   `json:"controller"`
			Kind       string `json:"kind"`
			UID        string `json:"uid"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
	Spec struct {
		Template json.RawMessage `json:"template"`
	} `json:"spec"`
}

// ownedBy: the Deployment is the ReplicaSet's controller.
func (r replicaSet) ownedBy(uid string) bool {
	for _, o := range r.Metadata.OwnerReferences {
		if o.Controller && o.Kind == "Deployment" && o.UID == uid {
			return true
		}
	}
	return false
}

// pickRevision is the ReplicaSet the Deployment owns at `revision`, or nil: a revision garbage
// collected by revisionHistoryLimit is nil, not a guess.
func pickRevision(items []replicaSet, uid string, revision int) *replicaSet {
	for i := range items {
		if items[i].ownedBy(uid) && items[i].Metadata.Annotations[revisionAnnotation] == strconv.Itoa(revision) {
			return &items[i]
		}
	}
	return nil
}

// templateForUndo is the ReplicaSet's template minus the label its controller added, without
// mutating its input. Everything else is kept as the API sent it.
func templateForUndo(raw json.RawMessage) (map[string]any, error) {
	var t map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&t); err != nil {
		return nil, err
	}
	if md, ok := t["metadata"].(map[string]any); ok {
		if labels, ok := md["labels"].(map[string]any); ok {
			delete(labels, "pod-template-hash")
		}
	}
	return t, nil
}

// undoPatchBody is the JSON patch; its `test` op makes the API server reject it atomically when
// the live revision is no longer fromRevision (nil: no test, the patch always applies).
func undoPatchBody(template any, fromRevision *int) []any {
	replace := map[string]any{"op": "replace", "path": "/spec/template", "value": template}
	if fromRevision == nil {
		return []any{replace}
	}
	return []any{map[string]any{"op": "test", "path": revisionPath, "value": strconv.Itoa(*fromRevision)}, replace}
}

var testWord = regexp.MustCompile(`(?i)\btest\b`)

// isFailedRevisionTest: the API server answers a failed JSON-patch `test` op with 422 (409 on a
// write conflict), and its Status message names the test.
func isFailedRevisionTest(err error) bool {
	var se *apierrors.StatusError
	if !errors.As(err, &se) {
		return false
	}
	code := se.Status().Code
	return (code == 422 || code == 409) && testWord.MatchString(mcpserver.ConciseCause(err))
}

// jsNumber is Number(s) for an annotation value: NaN (false) when it is not a finite number.
func jsNumber(s string, present bool) (float64, bool) {
	if !present {
		return 0, false
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, true // Number("") is 0
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil && !math.IsInf(f, 0) && !math.IsNaN(f)
}

type rollbackPreview struct {
	preview
	ToRevision   float64 `json:"toRevision"`
	FromRevision float64 `json:"fromRevision"`
}

type undoResult struct {
	Action       string              `json:"action"`
	Workload     string              `json:"workload"`
	FromRevision float64             `json:"fromRevision"`
	ToRevision   int                 `json:"toRevision"`
	Diff         []inspect.FieldDiff `json:"diff"`
	DryRun       bool                `json:"dryRun"`
	Result       string              `json:"result"`
}

func (e env) rolloutUndo() mcpserver.Tool {
	return mcpserver.Def("k8s_rollout_undo", func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "namespace")
		is.str(a, "name")
		is.integer(a, "to_revision", 1)
		is.integer(a, "from_revision", 1) // the live revision the approval card was proposed against
		ns, name, dry := a.Str("namespace"), a.Str("name"), dryOf(a)
		to, _ := a.Int("to_revision")
		var from *int
		if v, ok := a.Int("from_revision"); ok {
			from = &v
		}
		if err := e.admit(is, ns); err != nil {
			return nil, err
		}
		label := workloadLabel("deployment", ns, name)
		return e.run("Failed to roll back "+label, func(rc rest.Interface) (any, error) {
			return undo(ctx, rc, undoCall{ns, name, label, to, from, dry})
		})
	})
}

type undoCall struct {
	ns, name, label string
	to              int
	from            *int
	dry             bool
}

func undo(ctx context.Context, rc rest.Interface, c undoCall) (any, error) {
	cur, err := readWorkload(ctx, rc, "deployment", c.ns, c.name)
	if err != nil {
		return nil, err
	}
	rev, ok := jsNumber(cur.Metadata.Annotations[revisionAnnotation], cur.Metadata.Annotations != nil && hasKey(cur.Metadata.Annotations, revisionAnnotation))
	if !ok {
		return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("`%s/%s` has no revision annotation yet — the deployment controller has not observed it; retry shortly", c.ns, c.name)}
	}
	// Flux first: a revert PR needs neither a retained ReplicaSet nor a cluster that differs, and the
	// agent's stale check reads fromRevision from this preview too.
	p, err := previewOrRefuse(cur.Metadata.Labels, c.label, c.dry, preview{Workload: workloadID("deployment", c.ns, c.name), Action: "rollback"})
	if p != nil || err != nil {
		if err != nil {
			return nil, err
		}
		return rollbackPreview{*p, float64(c.to), rev}, nil
	}
	if rev == float64(c.to) {
		return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("%s is already running revision %d — nothing to roll back to", c.label, c.to)}
	}
	var list struct {
		Items []replicaSet `json:"items"`
	}
	if err := send(ctx, workloadReqRS(rc, c.ns), &list); err != nil {
		return nil, err
	}
	target := pickRevision(list.Items, cur.Metadata.UID, c.to)
	if target == nil || len(target.Spec.Template) == 0 {
		return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("%s has no ReplicaSet at revision %d (kept: %s) — it may have been removed by revisionHistoryLimit",
			c.label, c.to, kept(list.Items, cur.Metadata.UID))}
	}
	template, err := templateForUndo(target.Spec.Template)
	if err != nil {
		return nil, err
	}
	tb, err := json.Marshal(template)
	if err != nil {
		return nil, err
	}
	diff := inspect.DiffTemplates(cur.Spec.Template, tb)
	if err := sendPatch(ctx, at(rc.Patch(types.JSONPatchType), "apis/apps/v1", c.ns, "deployments", c.name), undoPatchBody(template, c.from), c.dry, nil); err != nil {
		if c.from != nil && isFailedRevisionTest(err) {
			return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("`%s/%s` moved from revision %d since the card was proposed — re-investigate", c.ns, c.name, *c.from)}
		}
		return nil, err
	}
	out := undoResult{"rollout_undo", workloadID("deployment", c.ns, c.name), rev, c.to, diff, c.dry, fmt.Sprintf("rolled back to revision %d — rolling update in progress", c.to)}
	if c.dry {
		out.Result = "validated — the rollback patch is accepted (nothing was changed)"
	}
	return out, nil
}

func hasKey(m map[string]string, k string) bool { _, ok := m[k]; return ok }

func workloadReqRS(rc rest.Interface, ns string) *rest.Request {
	return at(rc.Get(), "apis/apps/v1", ns, "replicasets", "")
}

// kept lists the revisions the Deployment's controller still owns ("none" when there are none).
func kept(items []replicaSet, uid string) string {
	var revs []string
	for _, r := range items {
		for _, o := range r.Metadata.OwnerReferences {
			if o.Controller && o.UID == uid {
				revs = append(revs, r.Metadata.Annotations[revisionAnnotation])
				break
			}
		}
	}
	if s := strings.Join(revs, ", "); s != "" {
		return s
	}
	return "none"
}
