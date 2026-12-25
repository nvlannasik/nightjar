package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/overview"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
)

type fakeOverview struct {
	mu    sync.Mutex
	asked []overview.Range
	zones []string
	o     overview.Overview
	err   error
}

func (f *fakeOverview) Load(_ context.Context, r overview.Range, loc *time.Location) (overview.Overview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, r)
	f.zones = append(f.zones, loc.String())
	o := f.o
	o.Range = r
	return o, f.err
}

func newOverviewRig(t *testing.T) (*incFx, *fakeOverview) {
	t.Helper()
	fo := &fakeOverview{}
	return newIncRig(t, func(d *Deps) {
		d.Overview = fo
		d.Prices = map[string]llm.Price{"heavy": {Input: 3, Output: 15}}
	}), fo
}

func TestOverviewValidatesRange(t *testing.T) {
	fx, fo := newOverviewRig(t)
	for _, q := range []string{"range=90d", "range=", "range=24H", "range=%00"} {
		code, body := fx.get("/overview?" + q)
		if code != 422 || !strings.Contains(body, `"invalid_filter"`) {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	if len(fo.asked) != 0 {
		t.Error("an invalid range reached the store")
	}
}

func TestOverviewDefaultsTo30dAndCachesPerRange(t *testing.T) {
	fx, fo := newOverviewRig(t)
	for _, p := range []string{"/overview", "/overview?range=30d", "/overview?range=24h", "/overview?range=24h", "/overview?range=7d"} {
		if c, b := fx.get(p); c != 200 {
			t.Fatal(p, c, b)
		}
	}
	if got := len(fo.asked); got != 3 || fo.asked[0] != "30d" || fo.asked[1] != "24h" || fo.asked[2] != "7d" {
		t.Errorf("one load per range: %v", fo.asked)
	}
	fx.now = fx.now.Add(61 * time.Second)
	fx.get("/overview?range=24h")
	if len(fo.asked) != 4 {
		t.Errorf("a minute later it loads again: %v", fo.asked)
	}
}

func TestOverviewShapeAndCost(t *testing.T) {
	fx, fo := newOverviewRig(t)
	ns, mttr := "shop", 1500.0
	fo.o = overview.Overview{Bucket: "day", Series: []overview.Point{{At: time.Unix(1_800_000_000, 0).UTC(), Count: 2}}, Total: 2, Resolved: 1, MTTRMs: &mttr,
		Severity:  []overview.SeverityCount{{Severity: "unknown", Count: 2}},
		Recurring: []overview.Recurring{{Alertname: "A", Namespace: &ns, Count: 2, LastSeen: time.Unix(1_800_000_000, 0).UTC()}},
		Tokens: overview.Tokens{Calls: 3, Input: 2_000_000, ByBackend: []usage.Line{
			{Backend: "heavy", Model: "m", Calls: 2, Input: 1_000_000, Output: 100_000}, {Backend: "free", Model: "m", Calls: 1, Input: 1}}}}
	fo.o.Verdicts.Pending = 4
	fo.o.Previous.Open = 5
	code, body := fx.get("/overview?range=7d")
	if code != 200 {
		t.Fatal(code, body)
	}
	var o gen.Overview
	if err := json.Unmarshal([]byte(body), &o); err != nil {
		t.Fatal(err, body)
	}
	if o.Range != "7d" || o.Bucket != "day" || o.Total != 2 || *o.MttrMs != 1500 || o.Verdicts.Pending != 4 || o.Previous.Open != 5 ||
		len(o.Series) != 1 || o.Series[0].Count != 2 || *o.Recurring[0].Namespace != "shop" || o.Severity[0].Severity != "unknown" {
		t.Errorf("%+v", o)
	}
	bb := o.Tokens.ByBackend
	if o.Tokens.Calls != 3 || o.Tokens.Input != 2_000_000 || len(bb) != 2 || bb[0].CostUsd == nil || *bb[0].CostUsd != 4.5 || bb[1].CostUsd != nil {
		t.Errorf("tokens %+v", o.Tokens)
	}
	for _, want := range []string{`"mttr_ms":1500`, `"remediations":{"failed":0,"succeeded":0}`, `"cost_usd":null`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing from %s", want, body)
		}
	}
}

func TestOverviewFailureIs503AndNotCached(t *testing.T) {
	fx, fo := newOverviewRig(t)
	fo.err = errBoom
	code, body := fx.get("/overview")
	if code != 503 || !strings.Contains(body, `"unavailable"`) || strings.Contains(body, "boom") {
		t.Fatal(code, body)
	}
	fo.err = nil
	if c, b := fx.get("/overview"); c != 200 {
		t.Fatal("a failure was kept", c, b)
	}
}

func TestOverviewZone(t *testing.T) {
	fx, fo := newOverviewRig(t)
	for _, q := range []string{"tz=Mars/Base", "tz=Local", "tz=" + strings.Repeat("a", 65), "tz=%00", "tz=UTC%00"} {
		if code, body := fx.get("/overview?range=7d&" + q); code != 422 || !strings.Contains(body, `"invalid_filter"`) {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	if len(fo.asked) != 0 {
		t.Error("an invalid zone reached the store")
	}
	for _, p := range []string{"/overview?range=7d", "/overview?range=7d&tz=", "/overview?range=7d&tz=UTC", "/overview?range=7d&tz=Asia/Jakarta",
		"/overview?range=24h&tz=Asia/Jakarta", "/overview?range=24h&tz=Europe/Paris", "/overview?range=24h"} {
		if c, b := fx.get(p); c != 200 {
			t.Fatal(p, c, b)
		}
	}
	// 7d: UTC (absent, empty and named alike) and Jakarta; the 24h answer is the same in every zone: one load (it was asked in Jakarta first)
	if fmt.Sprint(fo.zones) != "[UTC Asia/Jakarta Asia/Jakarta]" || fmt.Sprint(fo.asked) != "[7d 7d 24h]" {
		t.Errorf("loads: %v %v", fo.asked, fo.zones)
	}
}

func TestOverviewSeriesCost(t *testing.T) {
	fx, fo := newOverviewRig(t)
	fo.o = overview.Overview{Bucket: "day", Series: []overview.Point{
		{Backends: []overview.BackendTokens{{Backend: "heavy", Input: 1_000_000, Output: 100_000}, {Backend: "free", Input: 5}}, Tokens: 1_100_005},
		{Backends: []overview.BackendTokens{{Backend: "free", Input: 5}}, Tokens: 5},
		{Backends: []overview.BackendTokens{}},
	}}
	_, body := fx.get("/overview?range=7d")
	var o gen.Overview
	if err := json.Unmarshal([]byte(body), &o); err != nil {
		t.Fatal(err, body)
	}
	s := o.Series
	if s[0].CostUsd == nil || *s[0].CostUsd != 4.5 || s[1].CostUsd != nil || s[2].CostUsd != nil || s[0].Tokens != 1_100_005 {
		t.Errorf("cost: %s", body)
	}
}

func TestOverviewCauses(t *testing.T) {
	fx, fo := newOverviewRig(t)
	at := time.Unix(1_800_000_000, 0).UTC()
	fo.o = overview.Overview{Bucket: "day", Total: 5, WithoutCause: 2,
		Causes: []overview.Cause{{ID: 3, Label: "memory", Incidents: 3, Alerts: 2, LastSeen: at}}}
	code, body := fx.get("/overview?range=7d")
	var o gen.Overview
	if err := json.Unmarshal([]byte(body), &o); code != 200 || err != nil {
		t.Fatal(code, err, body)
	}
	if o.WithoutCause != 2 || len(o.Causes) != 1 || o.Causes[0].Id != 3 || o.Causes[0].Label != "memory" || o.Causes[0].Incidents != 3 ||
		o.Causes[0].Alerts != 2 || !o.Causes[0].LastSeen.Equal(at) {
		t.Errorf("%+v", o)
	}
	fo.o.Causes = nil
	if _, body = fx.get("/overview?range=24h"); !strings.Contains(body, `"causes":[]`) {
		t.Errorf("no causes is an empty list: %s", body)
	}
}
