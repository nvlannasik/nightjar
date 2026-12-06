package write

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// orphanKind is one of the kinds a stored manifest fully restores, and nothing else.
//
// Secret and PersistentVolumeClaim are absent deliberately. A Secret's backup is its data, which
// would copy credentials into the agent's Postgres and a Slack thread; redacting it makes the
// backup unrestorable, so the delete would not be reversible. A PVC's manifest is not its data:
// with reclaimPolicy Delete the volume goes with the claim and re-applying returns an empty one.
// Workloads are here only at zero replicas. Service excludes default/kubernetes (orphanRefusal).
type orphanKind struct{ apiVersion, kind, prefix, resource string }

var orphanKinds = map[string]orphanKind{
	"configmap":      {"v1", "ConfigMap", "api/v1", "configmaps"},
	"service":        {"v1", "Service", "api/v1", "services"},
	"serviceaccount": {"v1", "ServiceAccount", "api/v1", "serviceaccounts"},
	"deployment":     {"apps/v1", "Deployment", "apis/apps/v1", "deployments"},
	"statefulset":    {"apps/v1", "StatefulSet", "apis/apps/v1", "statefulsets"},
}

// orphanCheck is what a live re-read says about the object.
type orphanCheck struct {
	managedBy             k8s.ManagedBy
	createdAt, owner      string
	replicas              *float64
	namespace, name, kind string
}

// orphanRefusal is every reason this object must not be deleted, or "". Pure, because each of
// these is a live object someone keeps if the check is wrong.
//
// A managedBy:none object younger than minAge days is not abandoned, it is new: somebody is
// probably mid-way through building what will reference it, and the scan cannot see an intent.
func orphanRefusal(c orphanCheck, nowMs int64, minAge int) string {
	target := fmt.Sprintf("%s `%s/%s`", c.kind, c.namespace, c.name)
	switch {
	case c.kind == "service" && c.namespace == "default" && c.name == "kubernetes":
		return "The `default/kubernetes` Service is the API server's own endpoint — it is unreferenced by construction and deleting it takes the cluster with it."
	case c.managedBy != k8s.ManagedNone:
		return fmt.Sprintf("%s is declared by %s — deleting it from the cluster is undone on the next reconcile, and something declaring it on purpose is evidence the \"unused\" finding is wrong. Remove it from the GitOps repo instead.", target, c.managedBy)
	case c.owner != "":
		return fmt.Sprintf("%s is owned by %s — its controller manages its lifecycle and Kubernetes garbage-collects it with the owner.", target, c.owner)
	case (c.kind == "deployment" || c.kind == "statefulset") && c.replicas != nil && *c.replicas != 0:
		return fmt.Sprintf("%s still runs %s replica(s) — quarantine it to zero and let it sit before proposing removal.", target, jsNum(*c.replicas))
	}
	age, ok := k8s.AgeInDays(c.createdAt, nowMs)
	if !ok {
		return fmt.Sprintf("%s has no creationTimestamp, so its age cannot be established — and age is the only evidence of abandonment available here.", target)
	}
	if age < minAge {
		return fmt.Sprintf("%s is %d day(s) old. Under %d days that is not abandoned, it is new — somebody is probably still building what will reference it.", target, age, minAge)
	}
	return ""
}

// ownerRefOf is "Certificate/api-tls" from the first ownerReference, or "".
func ownerRefOf(meta map[string]any) string {
	refs, _ := meta["ownerReferences"].([]any)
	if len(refs) == 0 {
		return ""
	}
	ref, _ := refs[0].(map[string]any)
	kind, _ := ref["kind"].(string)
	if kind == "" {
		return ""
	}
	if name, ok := ref["name"].(string); ok {
		return kind + "/" + name
	}
	return kind + "/undefined" // `${o.name}` of an unnamed reference
}

func strMap(v any) map[string]string {
	out := map[string]string{}
	m, _ := v.(map[string]any)
	for k, x := range m {
		if s, ok := x.(string); ok {
			out[k] = s
		}
	}
	return out
}

type orphanResult struct {
	Action         string        `json:"action"`
	Target         string        `json:"target"`
	ManagedBy      k8s.ManagedBy `json:"managedBy"`
	CreatedAt      string        `json:"createdAt"`
	AgeDays        int           `json:"ageDays"`
	DryRun         bool          `json:"dryRun"`
	BackupManifest object        `json:"backupManifest"`
	RestoreWith    string        `json:"restoreWith"`
	Result         string        `json:"result"`
}

// deleteOrphan removes one abandoned object that nothing declares. It re-reads the object itself:
// the agent's scan said it was unused some time ago, and what is true now is what counts. The
// manifest is captured HERE, right before the delete, not at proposal time: the object can change
// between a card being posted and someone clicking Approve, and what must be stored is what was
// actually removed. The caller keeps it. It is the entire undo.
func (e env) deleteOrphan() mcpserver.Tool {
	return mcpserver.Def("k8s_delete_orphan", func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "namespace")
		is.str(a, "name")
		ns, name, kind, dry := a.Str("namespace"), a.Str("name"), a.Str("kind"), dryOf(a)
		if err := e.admit(is, ns); err != nil {
			return nil, err
		}
		k, ok := orphanKinds[kind]
		if !ok {
			return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("kind `%s` is not one a manifest can restore", kind)}
		}
		return e.run(fmt.Sprintf("Failed to delete %s `%s/%s`", kind, ns, name), func(rc rest.Interface) (any, error) {
			var cur map[string]any
			if err := send(ctx, at(rc.Get(), k.prefix, ns, k.resource, name), &cur); err != nil {
				return nil, err
			}
			prov, msg := e.judgeOrphan(cur, kind, ns, name)
			if msg != "" {
				return nil, &mcpserver.ValidationError{Msg: msg}
			}
			manifest := restorableManifest(kind, cur)
			if err := deletePinned(ctx, rc, k, ns, name, cur, dry); err != nil {
				return nil, err
			}
			age, _ := k8s.AgeInDays(prov.CreatedAt, e.now().UnixMilli())
			out := orphanResult{"delete_orphan", kind + "/" + ns + "/" + name, prov.ManagedBy, prov.CreatedAt, age, dry, manifest,
				"kubectl apply -f - <<'EOF'\n<the manifest above, as YAML>\nEOF", "deleted; restore by re-applying backupManifest"}
			if dry {
				out.Result = "validated (nothing was deleted) — the manifest above is what would be removed"
			}
			return out, nil
		})
	})
}

// deletePinned deletes the object cur was read from only if it is still that one: uid and
// resourceVersion preconditions (a deliberate deviation from TypeScript, which sent no body, so an
// object recreated or changed since the re-read was removed unchecked).
func deletePinned(ctx context.Context, rc rest.Interface, k orphanKind, ns, name string, cur map[string]any, dry bool) error {
	del := at(rc.Delete(), k.prefix, ns, k.resource, name).Body(preconditionBody(cur))
	if dry {
		del = del.Param("dryRun", "All")
	}
	err := send(ctx, del, nil)
	if apierrors.IsConflict(err) {
		return fmt.Errorf("%s `%s/%s` changed since it was checked — re-run the scan", strings.ToLower(k.kind), ns, name)
	}
	return err
}

// preconditionBody is DeleteOptions pinning the uid and resourceVersion of the object just read.
func preconditionBody(cur map[string]any) []byte {
	meta, _ := cur["metadata"].(map[string]any)
	uid, _ := meta["uid"].(string)
	rv, _ := meta["resourceVersion"].(string)
	b, _ := json.Marshal(map[string]any{"kind": "DeleteOptions", "apiVersion": "v1",
		"preconditions": map[string]string{"uid": uid, "resourceVersion": rv}})
	return b
}

// judgeOrphan is provenance plus the refusal for the object as it is now.
func (e env) judgeOrphan(cur map[string]any, kind, ns, name string) (k8s.Provenance, string) {
	meta, _ := cur["metadata"].(map[string]any)
	var created time.Time
	if s, ok := meta["creationTimestamp"].(string); ok {
		created, _ = time.Parse(time.RFC3339, s)
	}
	prov := k8s.ProvenanceOf(strMap(meta["labels"]), strMap(meta["annotations"]), created)
	c := orphanCheck{managedBy: prov.ManagedBy, createdAt: prov.CreatedAt, owner: ownerRefOf(meta), namespace: ns, name: name, kind: kind}
	if spec, ok := cur["spec"].(map[string]any); ok {
		if r, ok := spec["replicas"].(float64); ok {
			c.replicas = &r
		}
	}
	return prov, orphanRefusal(c, e.now().UnixMilli(), e.minAge)
}
