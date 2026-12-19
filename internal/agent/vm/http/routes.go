package vmhttp

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Store is what the routes need of vm.Store.
type Store interface {
	Heartbeat(ctx context.Context, host string, units []string, version string, snapshot map[string]any, place vm.HostPlace) error
	Claim(ctx context.Context, host string) (*vm.ClaimedAction, error)
	Finish(ctx context.Context, id int64, host string, status vm.Status, result any) (remediationID *int64, ok bool, err error)
}

// OnResult gets a VM's report after it was recorded. It runs in the background, as TS does:
// the 204 is already sent.
type OnResult func(ctx context.Context, host string, id int64, remediationID *int64, result map[string]any)

// Routes serves POST /vm/heartbeat, /vm/actions/claim and /vm/actions/{id}/result. As in TS, the
// body is parsed before the token is checked (express.json() is app-wide), and the caller is the
// token's name: a body that names another host is ignored.
func Routes(store Store, tokens map[string]string, onResult OnResult) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /vm/heartbeat", guard(tokens, func(w http.ResponseWriter, r *http.Request, vmName string, body map[string]json.RawMessage) {
		err := store.Heartbeat(r.Context(), vmName, unitsOf(body), jsstr.String(decode(body["version"])), snapshotOf(body), placeOf(body))
		reply(w, err, "heartbeat")
	}))
	mux.HandleFunc("POST /vm/actions/claim", guard(tokens, func(w http.ResponseWriter, r *http.Request, vmName string, _ map[string]json.RawMessage) {
		a, err := store.Claim(r.Context(), vmName)
		if err != nil || a == nil {
			reply(w, err, "claim")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(actionJSON(a)))
	}))
	mux.HandleFunc("POST /vm/actions/{id}/result", guard(tokens, func(w http.ResponseWriter, r *http.Request, vmName string, body map[string]json.RawMessage) {
		id, ok := idOf(r.PathValue("id"))
		status := vm.Status(jsstr.String(decode(body["status"])))
		if !ok || (status != vm.StatusSucceeded && status != vm.StatusFailed && status != vm.StatusRefused) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		result := make(map[string]any, len(body))
		for k, v := range body {
			result[k] = decode(v)
		}
		rem, found, err := store.Finish(r.Context(), id, vmName, status, result)
		if err != nil {
			reply(w, err, "result")
			return
		}
		if !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		go onResult(context.WithoutCancel(r.Context()), vmName, id, rem, result)
	}))
	return mux
}

type handler func(w http.ResponseWriter, r *http.Request, vmName string, body map[string]json.RawMessage)

// guard reads the body (413/400), then authenticates (401, empty), then calls h.
func guard(tokens map[string]string, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, code := readBody(w, r)
		if code != 0 {
			w.WriteHeader(code)
			return
		}
		name, ok := vmOf(tokens, r.Header.Get("Authorization"))
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h(w, r, name, body)
	}
}

// reply is the 204, or the 500 with a warn line.
func reply(w http.ResponseWriter, err error, what string) {
	if err != nil {
		slog.Warn("[vm] " + what + " failed: " + err.Error())
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// actionJSON is TS `{...params, id, unit, action}`. jsonb hands params back shortest key first.
func actionJSON(a *vm.ClaimedAction) string {
	var o vm.Obj
	keys := make([]string, 0, len(a.Params))
	for k := range a.Params {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) < len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		o.Set(k, a.Params[k])
	}
	o.Set("id", a.ID)
	o.Set("unit", a.Unit)
	o.Set("action", a.Action)
	return o.JSON()
}
