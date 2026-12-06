package k8stest

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

// The mock answers an object body sent as a JSON Patch as the real apiserver does (400), so the
// request TypeScript's cordon sent fails any test that makes it.
func TestMockRejectsObjectJSONPatch(t *testing.T) {
	c, _ := serve(t, nil)
	body := []byte(`{"spec":{"unschedulable":true}}`)
	err := c.Raw().Patch(types.JSONPatchType).AbsPath("api/v1/nodes/w").Body(body).Do(t.Context()).Error()
	if err == nil || !strings.Contains(err.Error(), "cannot unmarshal object into Go value of type []handlers.jsonPatchOp") {
		t.Errorf("json patch with an object: %v", err)
	}
	err = c.Raw().Patch(types.StrategicMergePatchType).AbsPath("api/v1/nodes/w").Body(body).Do(t.Context()).Error()
	if err != nil && strings.Contains(err.Error(), "jsonPatchOp") {
		t.Errorf("strategic merge rejected: %v", err)
	}
}
