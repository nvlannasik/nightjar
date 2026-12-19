package app

import (
	"net/http"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// healthBody is TS's `{ ok, mode, checks }`, in that key order. mode is always "socket": Build refuses
// the HTTP Mode TS fell back to.
type healthBody struct {
	OK     bool              `json:"ok"`
	Mode   string            `json:"mode"`
	Checks map[string]string `json:"checks"` // encoding/json sorts the keys: mcp, postgres, redis, TS's order
}

// health is GET /health (TS agent.healthCheck): one check per configured dependency, "up" or "down", and
// 503 when any is down so the readiness probe stops routing to a pod that cannot investigate. MCP is the
// central server only; "slack" appears only until the socket first connects (never reset by a later drop) (a remote cluster that is down must not take readiness with it).
func (a *Agent) health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead { // express router.get: GET and HEAD
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	checks := map[string]string{"mcp": upDown(a.tools.Ping(ctx))}
	if a.cfg.Incidents.Enabled {
		checks["postgres"] = upDown(a.pool.Ping(ctx))
	}
	if a.cfg.Memory.Backend == "redis" {
		checks["redis"] = upDown(a.cache.Ping(ctx))
	}
	select { // TS awaited app.start() before listening; a pod deaf to Slack must not be Ready. Sticky.
	case <-a.ext.Slack.Ready():
	default:
		checks["slack"] = "down"
	}
	body := healthBody{OK: true, Mode: "socket", Checks: checks}
	for _, s := range checks {
		body.OK = body.OK && s == "up"
	}
	code := http.StatusOK
	if !body.OK {
		code = http.StatusServiceUnavailable
	}
	b, _ := response.Marshal(body) // strings and a bool: it cannot fail
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func upDown(err error) string {
	if err != nil {
		return "down"
	}
	return "up"
}
