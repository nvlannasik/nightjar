package inspect

import "encoding/json"

// FieldDiff is one changed field of a pod template: {field, from, to}.
type FieldDiff = fieldDiff

// DiffTemplates is diffPodTemplates over two pod templates as the API sent them (typed models in
// client-node, hence typed=true): what k8s_rollout_undo shows an approver before it replaces one
// with the other. An absent template reads as an empty one.
func DiffTemplates(prev, next json.RawMessage) []FieldDiff {
	return diffPodTemplates(parseTemplate(prev, true), parseTemplate(next, true))
}
