package capacity

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"

	"k8s.io/client-go/kubernetes"
)

// A cluster with an operator zoo serves well past maxCRDKinds; the cap keeps one tool call from
// turning into a hundred list requests. Anything past it is reported as unreadable, never silently cut.
const (
	maxCRDKinds = 80
	crdBatch    = 8
)

// crDoc is one custom resource: where it lives, how to name it, and its content.
type crDoc struct {
	namespace, source string
	obj               any
}

// strings yields every map key and every string leaf of v, except under `managedFields`: a large,
// purely mechanical audit trail that finds nothing and costs the walk on every object. Annotations
// stay in scope, because last-applied-configuration is exactly where a reference hides.
func walkStrings(v any, yield func(string)) {
	switch x := v.(type) {
	case string:
		yield(x)
	case []any:
		for _, e := range x {
			walkStrings(e, yield)
		}
	case map[string]any:
		for k, e := range x {
			if k != "managedFields" {
				yield(k)
				walkStrings(e, yield)
			}
		}
	}
}

// mentionedNames: does any custom resource mention one of these names? Matching is bare string
// equality against every key and string leaf, which is coarse on purpose: an operator's schema is
// its own, so `spec.configMapRef.name` and `spec.tls.secretName` cannot be enumerated ahead of time.
// A coincidental match keeps an object that was in fact unused: the harmless direction. The reverse,
// a missed reference, is a delete recommendation for live config.
func mentionedNames(docs []crDoc, wanted map[string]set, into map[string]string) map[string]string {
	anyNS := set{}
	for _, names := range wanted {
		for n := range names {
			anyNS[n] = struct{}{}
		}
	}
	for _, d := range docs {
		scope := anyNS
		if d.namespace != "" {
			scope = wanted[d.namespace]
		}
		if len(scope) == 0 {
			continue
		}
		walkStrings(d.obj, func(str string) {
			if _, ok := scope[str]; ok {
				d.keep(str, wanted, into)
			}
		})
	}
	return into
}

// keep records that d names str: in its own namespace, or, for a cluster-scoped CR (ClusterIssuer,
// a Prometheus rule) that can name an object anywhere, in every namespace where str is a candidate.
// Over-keeping beats over-deleting.
func (d crDoc) keep(str string, wanted map[string]set, into map[string]string) {
	put := func(ns string) {
		if _, seen := into[key(ns, str)]; !seen {
			into[key(ns, str)] = d.source
		}
	}
	if d.namespace != "" {
		put(d.namespace)
		return
	}
	for ns, names := range wanted {
		if _, ok := names[str]; ok {
			put(ns)
		}
	}
}

type crdTarget struct {
	group, version, plural string
	namespaced             bool
}

type crdList struct {
	Items []struct {
		Spec struct {
			Group string `json:"group"`
			Scope string `json:"scope"`
			Names struct {
				Plural string `json:"plural"`
			} `json:"names"`
			Versions []struct {
				Name    string `json:"name"`
				Served  bool   `json:"served"`
				Storage bool   `json:"storage"`
			} `json:"versions"`
		} `json:"spec"`
	} `json:"items"`
}

func (t crdTarget) name() string { return t.plural + "." + t.group }

// crdTargets are the first maxCRDKinds kinds with a served version, and the names past the cap.
func crdTargets(crds crdList) (targets []crdTarget, over []string) {
	for i, crd := range crds.Items {
		sp := crd.Spec
		if i >= maxCRDKinds {
			over = append(over, sp.Names.Plural+"."+sp.Group+" (past the "+strconv.Itoa(maxCRDKinds)+"-CRD cap)")
			continue
		}
		// The storage version is the one guaranteed to hold every object; fall back to any served
		// version so a CRD mid-migration is still scanned rather than skipped.
		version := ""
		for _, v := range sp.Versions {
			if v.Storage && v.Served {
				version = v.Name
				break
			}
		}
		for _, v := range sp.Versions {
			if version == "" && v.Served {
				version = v.Name
			}
		}
		if version != "" {
			targets = append(targets, crdTarget{sp.Group, version, sp.Names.Plural, sp.Scope == "Namespaced"})
		}
	}
	return targets, over
}

// crossCheckCustomResources scans every custom resource for mentions of the candidate names. A
// namespaced kind and a cluster-scoped one are listed at the same path (/apis/g/v/plural).
func crossCheckCustomResources(ctx context.Context, kc kubernetes.Interface, wanted map[string]set) (*crossCheck, error) {
	raw, err := getRaw(ctx, kc, "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", nil)
	if err != nil {
		return nil, err
	}
	var crds crdList
	if err := json.Unmarshal(raw, &crds); err != nil {
		return nil, err
	}
	targets, over := crdTargets(crds)
	cc := &crossCheck{enabled: true, crdsUnreadable: over, mentions: map[string]string{}}
	for i := 0; i < len(targets); i += crdBatch {
		batch := targets[i:min(i+crdBatch, len(targets))]
		docs := make([][]crDoc, len(batch))
		failed := make([]bool, len(batch))
		var wg sync.WaitGroup
		for j, t := range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				docs[j] = listCRs(ctx, kc, t)
				failed[j] = docs[j] == nil
			}()
		}
		wg.Wait()
		// Folded per batch, in order, rather than collected: holding every CR in the cluster in
		// memory to ask one question about each falls over on a big cluster.
		for j, t := range batch {
			if failed[j] {
				// Almost always RBAC: the ServiceAccount is granted named groups, not every group.
				cc.crdsUnreadable = append(cc.crdsUnreadable, t.name())
				continue
			}
			cc.crdsScanned++
			mentionedNames(docs[j], wanted, cc.mentions)
		}
	}
	return cc, nil
}

// listCRs is nil when the kind could not be read (and a non-nil empty slice when it has no objects).
func listCRs(ctx context.Context, kc kubernetes.Interface, t crdTarget) []crDoc {
	raw, err := getRaw(ctx, kc, "/apis/"+t.group+"/"+t.version+"/"+t.plural, nil)
	if err != nil {
		return nil
	}
	var res struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return nil
	}
	docs := make([]crDoc, 0, len(res.Items))
	for _, item := range res.Items {
		md, _ := item["metadata"].(map[string]any)
		ns, _ := md["namespace"].(string)
		name := "undefined"
		if s, ok := md["name"].(string); ok {
			name = s
		}
		src := t.name() + "/"
		if ns != "" {
			src += ns + "/"
		}
		docs = append(docs, crDoc{namespace: ns, source: src + name, obj: item})
	}
	return docs
}
