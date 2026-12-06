package inspect

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// The whole cluster's workloads, their owners and what they expose, in ONE call: the onboarding
// counterpart of k8s_cluster_health (inventory.ts). Names, counts, images, ports and hosts. Env
// and ConfigMap VALUES are read only to find what a workload is configured to depend on
// (dependencyhosts.go) and never returned. No Secret is resolved, and no annotation text is
// returned: nothing in it is free text to inject.

const maxItemsScanned = 10000

type page[T any] struct {
	Items    []T `json:"items"`
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
}

// listAll follows `continue` to the end of a list. A truncated page does not mean "fewer
// findings": it means a live ConfigMap is reported unused because the pod holding it fell off the
// last page. So read everything, or say the scan was incomplete.
func listAll[T any](ctx context.Context, kc kubernetes.Interface, p string) ([]T, bool, error) {
	var items []T
	cont := ""
	for {
		params := map[string]string{"limit": "500"}
		if cont != "" {
			params["continue"] = cont
		}
		var pg page[T]
		if err := getJSON(ctx, kc, p, params, &pg); err != nil {
			return nil, false, err
		}
		items = append(items, pg.Items...)
		if cont = pg.Metadata.Continue; cont == "" {
			return items, true, nil
		}
		if len(items) >= maxItemsScanned {
			return items, false, nil
		}
	}
}

// scan lists a kind in one namespace, or in all of them.
func scan[T any](ctx context.Context, kc kubernetes.Interface, namespace, base, plural string) ([]T, bool, error) {
	if namespace != "" {
		return listAll[T](ctx, kc, base+"/namespaces/"+namespace+"/"+plural)
	}
	return listAll[T](ctx, kc, base+"/"+plural)
}

type inventoryReads struct {
	nsList         []objMeta
	deps, sts, dss []workloadObj
	crons          []cronObj
	svcs           []serviceObj
	ings           []ingressObj
	complete       [7]bool
}

// readAll runs the seven lists concurrently; the first failing one in list order is the error.
func readAll(ctx context.Context, kc kubernetes.Interface, namespace string) (inventoryReads, error) {
	var r inventoryReads
	var errs [7]error
	jobs := []func(){
		func() {
			if namespace != "" {
				r.nsList, r.complete[0] = []objMeta{{Name: namespace}}, true
				return
			}
			var items []struct {
				Metadata objMeta `json:"metadata"`
			}
			items, r.complete[0], errs[0] = listAll[struct {
				Metadata objMeta `json:"metadata"`
			}](ctx, kc, "/api/v1/namespaces")
			for _, i := range items {
				r.nsList = append(r.nsList, i.Metadata)
			}
		},
		func() {
			r.deps, r.complete[1], errs[1] = scan[workloadObj](ctx, kc, namespace, "/apis/apps/v1", "deployments")
		},
		func() {
			r.sts, r.complete[2], errs[2] = scan[workloadObj](ctx, kc, namespace, "/apis/apps/v1", "statefulsets")
		},
		func() {
			r.dss, r.complete[3], errs[3] = scan[workloadObj](ctx, kc, namespace, "/apis/apps/v1", "daemonsets")
		},
		func() {
			r.crons, r.complete[4], errs[4] = scan[cronObj](ctx, kc, namespace, "/apis/batch/v1", "cronjobs")
		},
		func() { r.svcs, r.complete[5], errs[5] = scan[serviceObj](ctx, kc, namespace, "/api/v1", "services") },
		func() {
			r.ings, r.complete[6], errs[6] = scan[ingressObj](ctx, kc, namespace, "/apis/networking.k8s.io/v1", "ingresses")
		},
	}
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() { defer wg.Done(); j() }()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return r, err
		}
	}
	return r, nil
}

var notFoundText = regexp.MustCompile(`(?i)404|not found`)

// readConfigMaps reads only the ConfigMaps a workload references. A refusal (RBAC) makes the whole
// read nil, said so in scanned.configMaps; a 404 is just a ConfigMap that is not there.
func readConfigMaps(ctx context.Context, kc kubernetes.Interface, refs []string) map[string]map[string]string {
	type result struct {
		data map[string]string
		ok   bool
		err  error
	}
	results := make([]result, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ns, name, _ := strings.Cut(ref, "/")
			var cm struct {
				Data map[string]string `json:"data"`
			}
			err := getJSON(ctx, kc, "/api/v1/namespaces/"+ns+"/configmaps/"+name, nil, &cm)
			if err != nil && (apierrors.IsNotFound(err) || notFoundText.MatchString(err.Error())) {
				return
			}
			results[i] = result{cm.Data, err == nil, err}
		}()
	}
	wg.Wait()
	out := map[string]map[string]string{}
	for i, r := range results {
		if r.err != nil {
			return nil
		}
		if r.ok {
			if r.data == nil {
				r.data = map[string]string{}
			}
			out[refs[i]] = r.data
		}
	}
	return out
}

func configMapRefsOf(r inventoryReads) []string {
	refs := []string{}
	add := func(ns string, t podSpecHolder) {
		for _, ref := range configMapRefs(t.containers(), ns) {
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	for _, group := range [][]workloadObj{r.deps, r.sts, r.dss} {
		for _, w := range group {
			add(w.Metadata.Namespace, w.Spec.Template)
		}
	}
	for _, c := range r.crons {
		add(c.Metadata.Namespace, c.Spec.JobTemplate.Spec.Template)
	}
	return refs
}

// bestEffortKustomizations: the ServiceAccount may not read Flux CRs. Refused = nil, no paths,
// never an error.
func bestEffortKustomizations(ctx context.Context, kc kubernetes.Interface) []kustomizationObj {
	var kust page[kustomizationObj]
	if getJSON(ctx, kc, "/apis/kustomize.toolkit.fluxcd.io/v1/kustomizations", nil, &kust) != nil {
		return nil
	}
	return append([]kustomizationObj{}, kust.Items...)
}

// serviceNames are "ns/name" of every Service cluster-wide for dependency matching, even on a
// namespace-scoped call: a dependency on `postgresql.postgresql` must resolve while only
// `sample-apps` is toured.
func serviceNames(ctx context.Context, kc kubernetes.Interface, namespace string, scoped []serviceObj) []string {
	all := scoped
	if namespace != "" {
		if l, _, err := listAll[serviceObj](ctx, kc, "/api/v1/services"); err == nil {
			all = l
		}
	}
	names := make([]string, 0, len(all))
	for _, s := range all {
		names = append(names, s.Metadata.Namespace+"/"+s.Metadata.Name)
	}
	return names
}

func namespaceNames(list []objMeta) []string {
	names := make([]string, 0, len(list))
	for _, n := range list {
		if n.Name != "" {
			names = append(names, n.Name)
		}
	}
	return names
}

func inventoryTool(c *k8s.Clients) mcpserver.Tool {
	return k8s.Def(c, "k8s_cluster_inventory", "Failed to read the cluster inventory", func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		namespace := a.Str("namespace") // "" is absent: blankToUndefined
		r, err := readAll(ctx, kc, namespace)
		if err != nil {
			return nil, err
		}
		inv := shapeInventory(inventoryInput{
			namespaces: namespaceNames(r.nsList), deployments: r.deps, statefulsets: r.sts, daemonsets: r.dss,
			cronjobs: r.crons, services: r.svcs, ingresses: r.ings, kustomizations: bestEffortKustomizations(ctx, kc),
			configMaps: readConfigMaps(ctx, kc, configMapRefsOf(r)), allServices: serviceNames(ctx, kc, namespace, r.svcs),
			complete: !slices.Contains(r.complete[:], false),
		})
		if detail, ok := a.Bool("detail"); ok && detail || !ok && namespace != "" {
			return inv, nil
		}
		return overviewOf(inv), nil
	})
}
