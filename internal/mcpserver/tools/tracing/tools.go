package tracing

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

const service = "tracing"

// now is a seam for tests.
var now = time.Now

// Tools returns tracing_search, tracing_get_trace and tracing_list_services.
func Tools(cfg mcpserver.Config, hc *http.Client) []mcpserver.Tool {
	return []mcpserver.Tool{
		mcpserver.Def("tracing_search", func(ctx context.Context, a mcpserver.Args) (any, error) {
			p, err := searchArgs(a)
			if err != nil {
				return nil, err
			}
			return with(cfg, hc, "Trace search failed", func(ad adapter) (any, error) { return ad.searchTraces(ctx, p) })
		}),
		mcpserver.Def("tracing_get_trace", func(ctx context.Context, a mcpserver.Args) (any, error) {
			id := a.Str("traceId")
			return with(cfg, hc, "Failed to get trace "+id, func(ad adapter) (any, error) { return ad.getTrace(ctx, id) })
		}),
		mcpserver.Def("tracing_list_services", func(ctx context.Context, _ mcpserver.Args) (any, error) {
			return with(cfg, hc, "Failed to list traced services", func(ad adapter) (any, error) { return ad.listServices(ctx) })
		}),
	}
}

func with(cfg mcpserver.Config, hc *http.Client, label string, fn func(adapter) (any, error)) (any, error) {
	ad, err := adapterFor(cfg, hc)
	if err != nil {
		return nil, mcpserver.WithUpstream(service, label, err)
	}
	out, err := fn(ad)
	return out, mcpserver.WithUpstream(service, label, err)
}

var digits = regexp.MustCompile(`^\d+$`)

// toSec accepts RFC3339 or Unix seconds and returns Unix seconds.
func toSec(v string, fallback int64) (int64, error) {
	if v == "" {
		return fallback, nil
	}
	if digits.MatchString(v) {
		return strconv.ParseInt(v, 10, 64)
	}
	ms := mcpserver.ParseJSDate(v)
	if math.IsNaN(ms) {
		return 0, &mcpserver.ValidationError{Msg: fmt.Sprintf(`Invalid time "%s" — use RFC3339 or Unix seconds`, v)}
	}
	return int64(math.Floor(ms / 1000)), nil
}

// positiveInt is zod's number().int().positive() for an optional argument.
func positiveInt(a mcpserver.Args, key string, def int) (int, error) {
	f, ok := a[key].(float64)
	switch {
	case !ok:
		return def, nil
	case f != math.Trunc(f):
		return 0, &mcpserver.ValidationError{Msg: key + ": Invalid input: expected int, received number"}
	case f <= 0:
		return 0, &mcpserver.ValidationError{Msg: key + ": Too small: expected number to be >0"}
	}
	return int(f), nil
}

func searchArgs(a mcpserver.Args) (searchParams, error) {
	minDur, err := positiveInt(a, "minDurationMs", 0)
	if err != nil {
		return searchParams{}, err
	}
	limit, err := positiveInt(a, "limit", 20)
	if err != nil {
		return searchParams{}, err
	}
	nowSec := now().Unix()
	endSec, err := toSec(a.Str("end"), nowSec)
	if err != nil {
		return searchParams{}, err
	}
	startSec, err := toSec(a.Str("start"), nowSec-3600)
	if err != nil {
		return searchParams{}, err
	}
	return searchParams{service: a.Str("service"), minDurationMs: minDur, startSec: startSec, endSec: endSec, limit: limit}, nil
}
