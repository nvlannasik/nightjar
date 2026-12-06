package write

import (
	"context"
	"encoding/json"
	"fmt"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// admit is the zod parse then assertNamespaceAllowed, both before any client is touched.
func (e env) admit(is issues, ns string) error {
	if err := is.err(); err != nil {
		return err
	}
	return e.guard.AllowedNamespace(ns)
}

func workloadID(kind, ns, name string) string { return fmt.Sprintf("%s/%s/%s", kind, ns, name) }

// ---- k8s_rollout_restart ----

type restartResult struct {
	Action      string   `json:"action"`
	Workload    string   `json:"workload"`
	DryRun      bool     `json:"dryRun"`
	Result      string   `json:"result"`
	RestartedAt string   `json:"restartedAt"`
	Replicas    *float64 `json:"replicas,omitempty"` // a DaemonSet has none
}

// rolloutRestart is kubectl rollout restart: patch the pod template's restartedAt annotation, and
// the workload controller performs its normal rolling update. It reads nothing first and is
// reconcile-safe, so a GitOps-managed workload is patched too.
func (e env) rolloutRestart() mcpserver.Tool {
	return mcpserver.Def("k8s_rollout_restart", func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "namespace")
		is.str(a, "name")
		ns, name, kind, dry := a.Str("namespace"), a.Str("name"), kindOf(a), dryOf(a)
		if err := e.admit(is, ns); err != nil {
			return nil, err
		}
		return e.run("Failed to rollout-restart "+workloadLabel(kind, ns, name), func(rc rest.Interface) (any, error) {
			restartedAt := e.isoNow()
			body := map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
				"annotations": map[string]string{"kubectl.kubernetes.io/restartedAt": restartedAt}}}}}
			var res workload
			if err := sendPatch(ctx, workloadReq(rc.Patch(types.StrategicMergePatchType), kind, ns, name), body, dry, &res); err != nil {
				return nil, err
			}
			out := restartResult{"rollout_restart", workloadID(kind, ns, name), dry, "rolling restart triggered", restartedAt, res.Spec.Replicas}
			if dry {
				out.Result = "validated — workload exists and the restart patch is accepted (nothing was changed)"
			}
			return out, nil
		})
	})
}

// ---- k8s_set_image ----

type setImageResult struct {
	Action        string  `json:"action"`
	Workload      string  `json:"workload"`
	Container     string  `json:"container"`
	PreviousImage *string `json:"previousImage,omitempty"`
	NewImage      string  `json:"newImage"`
	DryRun        bool    `json:"dryRun"`
	Result        string  `json:"result"`
}

func orUnset(s *string) string {
	if s == nil {
		return "(unset)"
	}
	return *s
}

func (e env) setImage() mcpserver.Tool {
	return mcpserver.Def("k8s_set_image", func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "namespace")
		is.str(a, "name")
		is.str(a, "image")
		ns, name, kind, dry, image := a.Str("namespace"), a.Str("name"), a.Str("kind"), dryOf(a), a.Str("image")
		if err := e.admit(is, ns); err != nil {
			return nil, err
		}
		label := workloadLabel(kind, ns, name)
		return e.run("Failed to set image on "+label, func(rc rest.Interface) (any, error) {
			current, err := readWorkload(ctx, rc, kind, ns, name)
			if err != nil {
				return nil, err
			}
			target, err := findContainer(current.containers(), a.Str("container"), label)
			if err != nil {
				return nil, err
			}
			if p, err := previewOrRefuse(current.Metadata.Labels, label, dry, preview{Workload: workloadID(kind, ns, name), Action: "set_image", Container: target.Name,
				Changes: []gitOpsChange{{"image", orUnset(target.Image), image}}}); p != nil || err != nil {
				return refusedOr(p, err)
			}
			// a strategic merge patch merges the containers array by name: only this container changes
			body := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
				"containers": []any{map[string]string{"name": target.Name, "image": image}}}}}}
			if err := sendPatch(ctx, workloadReq(rc.Patch(types.StrategicMergePatchType), kind, ns, name), body, dry, nil); err != nil {
				return nil, err
			}
			out := setImageResult{"set_image", workloadID(kind, ns, name), target.Name, target.Image, image, dry, "image updated — rolling update in progress"}
			if dry {
				out.Result = "validated (nothing was changed)"
			}
			return out, nil
		})
	})
}

// refusedOr returns the preview, or the refusal.
func refusedOr(p *preview, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return *p, nil
}

// ---- k8s_set_resources ----

// resourceFields are the four quantities, in the order zod's output (and so `newValues`) has them.
type resourceFields struct {
	CPURequest    string `json:"cpu_request,omitempty"`
	MemoryRequest string `json:"memory_request,omitempty"`
	CPULimit      string `json:"cpu_limit,omitempty"`
	MemoryLimit   string `json:"memory_limit,omitempty"`
}

func (f resourceFields) any() bool {
	return f.CPURequest != "" || f.MemoryRequest != "" || f.CPULimit != "" || f.MemoryLimit != ""
}

// resourceChanges maps the provided fields to {field, from, to}, `from` being the container's
// current value or "(unset)", for the GitOps PR preview.
func resourceChanges(cur resources, f resourceFields) []gitOpsChange {
	from := func(m map[string]string, k string) any {
		if v, ok := m[k]; ok {
			return v
		}
		return "(unset)"
	}
	var out []gitOpsChange
	for _, c := range []struct {
		field, to string
		m         map[string]string
		key       string
	}{
		{"requests.cpu", f.CPURequest, cur.Requests, "cpu"}, {"requests.memory", f.MemoryRequest, cur.Requests, "memory"},
		{"limits.cpu", f.CPULimit, cur.Limits, "cpu"}, {"limits.memory", f.MemoryLimit, cur.Limits, "memory"},
	} {
		if c.to != "" {
			out = append(out, gitOpsChange{c.field, from(c.m, c.key), c.to})
		}
	}
	return out
}

// resourcesPatch holds ONLY the provided values.
func resourcesPatch(container string, f resourceFields) map[string]any {
	requests, limits := map[string]string{}, map[string]string{}
	for _, v := range []struct {
		to string
		m  map[string]string
		k  string
	}{{f.CPURequest, requests, "cpu"}, {f.MemoryRequest, requests, "memory"}, {f.CPULimit, limits, "cpu"}, {f.MemoryLimit, limits, "memory"}} {
		if v.to != "" {
			v.m[v.k] = v.to
		}
	}
	res := map[string]any{}
	if len(requests) > 0 {
		res["requests"] = requests
	}
	if len(limits) > 0 {
		res["limits"] = limits
	}
	return map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
		"containers": []any{map[string]any{"name": container, "resources": res}}}}}}
}

// resources is the part of a container's resources a preview reads.
type resources = struct {
	Limits   map[string]string `json:"limits"`
	Requests map[string]string `json:"requests"`
}

// suppliedFields are the keys the caller sent, blank ones included (zod keeps what is present).
type suppliedFields struct {
	CPURequest    *string `json:"cpu_request,omitempty"`
	MemoryRequest *string `json:"memory_request,omitempty"`
	CPULimit      *string `json:"cpu_limit,omitempty"`
	MemoryLimit   *string `json:"memory_limit,omitempty"`
}

func supplied(a mcpserver.Args) suppliedFields {
	p := func(k string) *string {
		if s, ok := a[k].(string); ok {
			return &s
		}
		return nil
	}
	return suppliedFields{p("cpu_request"), p("memory_request"), p("cpu_limit"), p("memory_limit")}
}

type setResourcesResult struct {
	Action            string          `json:"action"`
	Workload          string          `json:"workload"`
	Container         string          `json:"container"`
	PreviousResources json.RawMessage `json:"previousResources"`
	NewValues         suppliedFields  `json:"newValues"`
	DryRun            bool            `json:"dryRun"`
	Result            string          `json:"result"`
}

type resourcesCall struct {
	kind, ns, name, container, label string
	fields                           resourceFields
	shown                            suppliedFields
	dry                              bool
}

func (e env) setResources() mcpserver.Tool {
	return mcpserver.Def("k8s_set_resources", func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "namespace")
		is.str(a, "name")
		c := resourcesCall{kind: a.Str("kind"), ns: a.Str("namespace"), name: a.Str("name"), container: a.Str("container"), dry: dryOf(a),
			shown:  supplied(a),
			fields: resourceFields{a.Str("cpu_request"), a.Str("memory_request"), a.Str("cpu_limit"), a.Str("memory_limit")}}
		if len(is) == 0 && !c.fields.any() {
			is.custom("at least one of cpu_request/memory_request/cpu_limit/memory_limit is required")
		}
		if err := e.admit(is, c.ns); err != nil {
			return nil, err
		}
		c.label = workloadLabel(c.kind, c.ns, c.name)
		return e.run("Failed to set resources on "+c.label, func(rc rest.Interface) (any, error) { return setResourcesOn(ctx, rc, c) })
	})
}

func setResourcesOn(ctx context.Context, rc rest.Interface, c resourcesCall) (any, error) {
	current, err := readWorkload(ctx, rc, c.kind, c.ns, c.name)
	if err != nil {
		return nil, err
	}
	target, err := findContainer(current.containers(), c.container, c.label)
	if err != nil {
		return nil, err
	}
	id := workloadID(c.kind, c.ns, c.name)
	if p, err := previewOrRefuse(current.Metadata.Labels, c.label, c.dry, preview{Workload: id, Action: "set_resources",
		Container: target.Name, Changes: resourceChanges(parseResources(target.Resources), c.fields)}); p != nil || err != nil {
		return refusedOr(p, err)
	}
	if err := sendPatch(ctx, workloadReq(rc.Patch(types.StrategicMergePatchType), c.kind, c.ns, c.name), resourcesPatch(target.Name, c.fields), c.dry, nil); err != nil {
		return nil, err
	}
	out := setResourcesResult{"set_resources", id, target.Name, previousResources(target.Resources), c.shown, c.dry, "resources updated — rolling update in progress"}
	if c.dry {
		out.Result = "validated (nothing was changed)"
	}
	return out, nil
}

func parseResources(raw json.RawMessage) resources {
	var r struct {
		Limits   map[string]string `json:"limits"`
		Requests map[string]string `json:"requests"`
	}
	_ = json.Unmarshal(raw, &r)
	return r
}

// previousResources is `target.resources ?? {}`.
func previousResources(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage("{}")
	}
	return raw
}
