package inspect

import (
	"context"
	"encoding/json"
	"path"

	"k8s.io/client-go/kubernetes"
)

// getJSON GETs an apiserver path and decodes the answer into out. It goes through the REST client
// because the readers here want exactly the fields they name, and a typed client would invent
// the ones the wire never sent. A path with an empty segment is cleaned the way the apiserver
// cleans it: client-node built `/namespaces//x` for namespace "" and the apiserver answered
// that, so the same request is sent and its own error returned.
func getJSON(ctx context.Context, kc kubernetes.Interface, p string, params map[string]string, out any) error {
	req := kc.CoreV1().RESTClient().Get().AbsPath(path.Clean(p))
	for k, v := range params {
		req = req.Param(k, v)
	}
	res := req.Do(ctx)
	if err := res.Error(); err != nil { // Error, not Raw: only it reads the API's own Status message
		return err
	}
	raw, err := res.Raw()
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
