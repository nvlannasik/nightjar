package capacity

import (
	"context"
	"encoding/json"
	"net/url"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"
)

// Cluster-wide scans build a REFERENCE index from these lists: a truncated page does not mean
// "fewer findings", it means a live ConfigMap is reported unused because the pod that holds it
// fell off the last page. So read to the end, or say the scan was incomplete (client.ts listAll).
const (
	pageLimit       = "500"
	maxItemsScanned = 10000
)

type listed[T any] struct {
	items    []T
	complete bool
}

// getRaw GETs one apiserver path with the client's own error (its Status message), body decoded
// by the caller. Quantities stay the strings the apiserver sent, as client-node leaves them.
func getRaw(ctx context.Context, kc kubernetes.Interface, path string, q url.Values) ([]byte, error) {
	req := kc.CoreV1().RESTClient().Get().AbsPath(path)
	for k, vs := range q {
		req = req.Param(k, vs[0])
	}
	res := req.Do(ctx)
	if err := res.Error(); err != nil { // Error, not Raw: only it reads the API's own message
		return nil, err
	}
	return res.Raw()
}

// listAll follows `continue` to the end, or to maxItemsScanned.
func listAll[T any](ctx context.Context, kc kubernetes.Interface, path string, extra url.Values) (listed[T], error) {
	out := listed[T]{complete: true}
	cont := ""
	for {
		q := url.Values{"limit": {pageLimit}}
		for k, v := range extra {
			q[k] = v
		}
		if cont != "" {
			q.Set("continue", cont)
		}
		raw, err := getRaw(ctx, kc, path, q)
		if err != nil {
			return listed[T]{}, err
		}
		var page struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []T `json:"items"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return listed[T]{}, err
		}
		out.items = append(out.items, page.Items...)
		if cont = page.Metadata.Continue; cont == "" {
			return out, nil
		}
		if len(out.items) >= maxItemsScanned {
			out.complete = false
			return out, nil
		}
	}
}

// parallel runs fns concurrently (Promise.all) and returns the first error in argument order.
func parallel(fns ...func() error) error {
	errs := make([]error, len(fns))
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = fn()
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// objMeta is the metadata every list item here is read for.
type objMeta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	CreationTimestamp time.Time         `json:"creationTimestamp"`
	Labels            map[string]string `json:"labels"`
	Annotations       map[string]string `json:"annotations"`
	OwnerReferences   []struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"ownerReferences"`
}

// resources is a container's `resources` stanza, quantities as the wire strings.
type resources struct {
	Requests map[string]string `json:"requests"`
	Limits   map[string]string `json:"limits"`
}
