package gitops

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

var hexSHA = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// ParseRequest decodes and validates one gitops queue message, with the rules of the worker's
// parseGitOpsRequest. An error means a poison message: drop it, never retry. The string is the
// requestId when one could be read, so the caller can still name the message in a log.
func ParseRequest(body string) (sqsgitops.Request, string, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil || m == nil {
		return sqsgitops.Request{}, "", errors.New("gitops request is not a JSON object")
	}
	id, _ := m["requestId"].(string)
	if id == "" {
		return sqsgitops.Request{}, "", errors.New("gitops request has no requestId")
	}
	if err := checkShape(m); err != nil {
		return sqsgitops.Request{}, id, err
	}
	m["incident"] = cleanIncident(m["incident"])
	clean, err := json.Marshal(m)
	if err != nil {
		return sqsgitops.Request{}, id, err
	}
	var req sqsgitops.Request
	if err := json.Unmarshal(clean, &req); err != nil {
		return sqsgitops.Request{}, id, fmt.Errorf("gitops request: %w", err)
	}
	return req, id, validate(req)
}

// validate is the op-specific part of the rules, shared with Handle (an in-process caller
// builds a Request without going through ParseRequest).
func validate(req sqsgitops.Request) error {
	if req.Op == sqsgitops.OpLocate {
		if n := len(req.Targets); n == 0 || n > MaxLocateTargets {
			return fmt.Errorf("locate takes 1 to %d targets, got %d", MaxLocateTargets, n)
		}
		return nil
	}
	if req.HelmRelease == nil {
		return errors.New("gitops request has no helmRelease")
	}
	switch req.Op {
	case sqsgitops.OpHistory:
		_, err := parseSince(req.Since)
		return err
	case sqsgitops.OpRevertPR:
		if !hexSHA.MatchString(req.SHA) {
			return fmt.Errorf("revert_pr needs a hex sha of 7 to 40 characters, got %q", req.SHA)
		}
	case sqsgitops.OpDryRun, sqsgitops.OpOpenPR:
		if req.Action != "set_image" && req.Action != "scale" && req.Action != "set_resources" {
			return fmt.Errorf("unknown action %q", req.Action)
		}
		if len(req.Changes) == 0 {
			return errors.New("gitops request has no changes")
		}
	default:
		return fmt.Errorf("unknown op %q", req.Op)
	}
	return nil
}

func isString(v any) bool { _, ok := v.(string); return ok }

// optional: an absent key passes, a present one must satisfy ok (a null does not).
func optional(m map[string]any, key string, ok func(any) bool) bool {
	v, present := m[key]
	return !present || ok(v)
}

// checkShape holds the type rules the struct decode cannot express: a missing key and an empty
// string differ, and a present key of the wrong type is poison.
func checkShape(m map[string]any) error {
	if !optional(m, "pathPrefix", isString) {
		return errors.New("pathPrefix is not a string")
	}
	if m["op"] == sqsgitops.OpLocate {
		return checkTargets(m["targets"])
	}
	hr, _ := m["helmRelease"].(map[string]any)
	if !isString(hr["name"]) || !isString(hr["namespace"]) {
		return errors.New("helmRelease needs a string name and namespace")
	}
	if _, isArr := m["changes"].([]any); !isArr && m["op"] != sqsgitops.OpHistory && m["op"] != sqsgitops.OpRevertPR {
		return errors.New("changes is not an array")
	}
	if !optional(m, "dryRun", func(v any) bool { _, ok := v.(bool); return ok }) {
		return errors.New("dryRun is not a boolean")
	}
	return nil
}

func checkTargets(v any) error {
	ts, _ := v.([]any)
	if len(ts) == 0 || len(ts) > MaxLocateTargets {
		return fmt.Errorf("locate takes 1 to %d targets, got %d", MaxLocateTargets, len(ts))
	}
	isNum := func(v any) bool { _, ok := v.(float64); return ok }
	for _, e := range ts {
		t, _ := e.(map[string]any)
		cur, _ := t["current"].(map[string]any)
		if !isString(t["name"]) || !isString(t["namespace"]) || cur == nil ||
			!optional(cur, "image", isString) || !optional(cur, "replicas", isNum) || !optional(t, "component", isString) {
			return errors.New("malformed locate target")
		}
	}
	return nil
}

// cleanIncident keeps what is well-typed: the incident only decorates a PR, so a malformed
// part is dropped and the PR still opens. Checks are re-validated again where they render.
func cleanIncident(v any) any {
	inc, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]any{}
	for _, k := range []string{"summary", "threadUrl"} {
		if isString(inc[k]) {
			out[k] = inc[k]
		}
	}
	checks, _ := inc["checks"].([]any)
	kept := []any{}
	for _, c := range checks {
		if cm, ok := c.(map[string]any); ok && isString(cm["name"]) && isString(cm["status"]) && isString(cm["detail"]) {
			kept = append(kept, cm)
		}
	}
	if len(kept) > 0 {
		out["checks"] = kept
	}
	return out
}
