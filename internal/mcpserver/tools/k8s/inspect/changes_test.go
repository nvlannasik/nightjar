package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

var testWindow = window{time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)}

type tplOpts struct {
	image, restartedAt string
	secret             []string
	probe              string
}

// tpl is a pod template as the wire carries it: one container "api" with the given env.
func tpl(t *testing.T, env [][2]string, o tplOpts) podTemplate {
	t.Helper()
	image := o.image
	if image == "" {
		image = "app:latest"
	}
	envs := []map[string]any{}
	for _, e := range env {
		envs = append(envs, map[string]any{"name": e[0], "value": e[1]})
	}
	if o.secret != nil {
		envs = append(envs, map[string]any{"name": "DB_PASSWORD", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": o.secret[0], "key": o.secret[1]}}})
	}
	c := map[string]any{"name": "api", "image": image, "env": envs, "envFrom": []any{map[string]any{"configMapRef": map[string]any{"name": "cfg"}}}}
	if o.probe != "" {
		c["readinessProbe"] = json.RawMessage(o.probe)
	}
	meta := map[string]any{"annotations": map[string]string{}}
	if o.restartedAt != "" {
		meta = map[string]any{"annotations": map[string]string{restartedAt: o.restartedAt}}
	}
	raw, _ := json.Marshal(map[string]any{"metadata": meta, "spec": map[string]any{"containers": []any{c}}})
	return parseTemplate(raw, true)
}

func TestAnEnvValueChangeIsAFieldDiffKeyedByContainer(t *testing.T) {
	got := diffPodTemplates(tpl(t, [][2]string{{"TIMEOUT_MS", "2000"}}, tplOpts{}), tpl(t, [][2]string{{"TIMEOUT_MS", "50"}}, tplOpts{}))
	if want := []fieldDiff{{"api.env.TIMEOUT_MS", "2000", "50"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestAnImageChangeAndAnAddedEnvVarBothShowAnAbsentSideReadsNone(t *testing.T) {
	got := diffPodTemplates(tpl(t, nil, tplOpts{}), tpl(t, [][2]string{{"NEW", "1"}}, tplOpts{image: "app:v2"}))
	want := []fieldDiff{{"api.image", "app:latest", "app:v2"}, {"api.env.NEW", "(none)", "1"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestASecretKeyRefIsRenderedAsItsReferenceNeverAValue(t *testing.T) {
	got := diffPodTemplates(tpl(t, nil, tplOpts{secret: []string{"db", "old"}}), tpl(t, nil, tplOpts{secret: []string{"db", "new"}}))
	if want := []fieldDiff{{"api.env.DB_PASSWORD", "secret:db/old", "secret:db/new"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestAProbeChangeShowsAsOneSerializedField(t *testing.T) {
	got := diffPodTemplates(tpl(t, nil, tplOpts{}), tpl(t, nil, tplOpts{probe: `{"httpGet":{"path":"/ready","port":8081}}`}))
	if len(got) == 0 || got[0].Field != "api.readinessProbe" {
		t.Fatalf("%+v", got)
	}
	// A ReplicaSet's template is a typed model: keys in the model's order, not the wire's.
	if want := `{"httpGet":{"path":"/ready","port":8081}}`; got[0].To != want {
		t.Errorf("to %q", got[0].To)
	}
}

func TestRolloutChangesRestartOnlyIsRestartRevisionOneIsCreatedOutsideTheWindowIsDropped(t *testing.T) {
	revs := []revision{
		{1, "2026-10-08T01:00:00Z", tpl(t, [][2]string{{"A", "1"}}, tplOpts{})},
		{2, "2026-10-08T02:00:00Z", tpl(t, [][2]string{{"A", "1"}}, tplOpts{restartedAt: "2026-10-08T02:00:00Z"})},
		{3, "2026-10-08T03:00:00Z", tpl(t, [][2]string{{"A", "2"}}, tplOpts{restartedAt: "2026-10-08T02:00:00Z"})},
	}
	c := rolloutChanges("Deployment/api", revs, testWindow)
	var got [][2]string
	for _, x := range c {
		got = append(got, [2]string{x.Revision, x.Kind})
	}
	if want := [][2]string{{"3", "spec-change"}, {"2", "restart"}, {"1", "created"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
	if want := []fieldDiff{{"api.env.A", "1", "2"}}; !reflect.DeepEqual(c[0].Diff, want) {
		t.Errorf("%+v", c[0].Diff)
	}
	late := window{time.Date(2026, 10, 8, 2, 30, 0, 0, time.UTC), testWindow.to}
	if n := len(rolloutChanges("Deployment/api", revs, late)); n != 1 {
		t.Errorf("%d", n)
	}
}

func TestARevisionWhosePredecessorIsGoneIsASpecChangeWithNoDiff(t *testing.T) {
	c := rolloutChanges("Deployment/api", []revision{{7, "2026-10-08T05:00:00Z", tpl(t, nil, tplOpts{})}}, testWindow)
	b, _ := json.Marshal(c)
	if want := `[{"at":"2026-10-08T05:00:00Z","source":"rollout","workload":"Deployment/api","revision":"7","kind":"spec-change"}]`; string(b) != want {
		t.Errorf("%s", b)
	}
}

func str(s string) *string   { return &s }
func num(f float64) *float64 { return &f }

func TestHelmChangesChartVersionIsAnUpgradeDigestOnlyIsValuesIdenticalIsSkipped(t *testing.T) {
	h := []helmEntry{
		{num(9), str("1.1.0"), str("b"), str("2026-10-08T06:00:00Z")},
		{num(8), str("1.0.1"), str("b"), str("2026-10-08T05:00:00Z")},
		{num(7), str("1.0.1"), str("a"), str("2026-10-08T04:00:00Z")},
		{num(6), str("1.0.1"), str("a"), str("2026-10-08T03:00:00Z")},
		{num(5), str("1.0.0"), str("a"), str("2026-10-01T00:00:00Z")},
	}
	c := helmChanges("checkout-gateway", h, testWindow)
	var got [][2]string
	for _, x := range c {
		got = append(got, [2]string{x.Revision, x.Kind})
	}
	if want := [][2]string{{"9", "chart-upgrade"}, {"8", "values-changed"}, {"6", "chart-upgrade"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
	if want := []fieldDiff{{"chart", "1.0.1", "1.1.0"}}; !reflect.DeepEqual(c[0].Diff, want) || c[0].Workload != "HelmRelease/checkout-gateway" {
		t.Errorf("%+v", c[0])
	}
}

// Flux keeps only a few snapshots: version 34 with no older sibling is a deploy we can SEE
// happened, but we cannot see what changed, never "created".
func TestHelmOldestRetainedEntryIsCreatedOnlyAtVersionOne(t *testing.T) {
	kind := func(v float64) string {
		return helmChanges("x", []helmEntry{{num(v), str("1.0.0"), str("a"), str("2026-10-08T06:00:00Z")}}, testWindow)[0].Kind
	}
	if kind(1) != "created" || kind(34) != "deployed" {
		t.Errorf("%s %s", kind(1), kind(34))
	}
}

func TestReferencedConfigMapsReadsEnvRefsEnvFromAndVolumes(t *testing.T) {
	raw := `{"spec":{"containers":[{"name":"a","env":[{"name":"X","valueFrom":{"configMapKeyRef":{"name":"one","key":"k"}}}],"envFrom":[{"configMapRef":{"name":"two"}}]}],
		"volumes":[{"name":"v","configMap":{"name":"three"}},{"name":"p","projected":{"sources":[{"configMap":{"name":"four"}}]}}]}}`
	got := referencedConfigMaps([]podTemplate{parseTemplate(json.RawMessage(raw), true)})
	if len(got) != 4 || !got["one"] || !got["two"] || !got["three"] || !got["four"] {
		t.Errorf("%v", got)
	}
}

func TestConfigChangesOnlyReferencedConfigMapsUpdatedInTheWindowNilMeansAll(t *testing.T) {
	cms := []configMapMeta{
		{"one", []string{"2026-09-01T00:00:00Z", "2026-10-08T07:00:00Z"}},
		{"two", []string{"2026-09-01T00:00:00Z"}},
		{"other", []string{"2026-10-08T08:00:00Z"}},
	}
	got := configChanges(cms, map[string]bool{"one": true, "two": true}, testWindow)
	b, _ := json.Marshal(got)
	if want := `[{"at":"2026-10-08T07:00:00Z","source":"config","kind":"config-updated","workload":"ConfigMap/one"}]`; string(b) != want {
		t.Errorf("%s", b)
	}
	if n := len(configChanges(cms, nil, testWindow)); n != 2 {
		t.Errorf("%d", n)
	}
}

// ---- the timeline (changes-handler.test.ts) ----

var timelineNow = time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)

type fakeSources struct {
	ro  func() ([]rolloutGroup, error)
	hr  func() ([]helmRelease, error)
	cms func() ([]configMapMeta, error)
}

func (f fakeSources) rollouts(context.Context, string) ([]rolloutGroup, error)    { return f.ro() }
func (f fakeSources) helmReleases(context.Context, string) ([]helmRelease, error) { return f.hr() }
func (f fakeSources) configMaps(context.Context, string) ([]configMapMeta, error) { return f.cms() }

func okSources(t *testing.T) fakeSources {
	v := func(a string) podTemplate { return tpl(t, [][2]string{{"A", a}}, tplOpts{}) }
	return fakeSources{
		ro: func() ([]rolloutGroup, error) {
			return []rolloutGroup{{"Deployment/api", []revision{{1, "2026-10-01T00:00:00Z", v("1")}, {2, "2026-10-08T10:00:00Z", v("2")}}}}, nil
		},
		hr: func() ([]helmRelease, error) {
			return []helmRelease{{"api", "flux-app", []helmEntry{
				{num(2), str("1"), str("b"), str("2026-10-08T09:59:00Z")}, {num(1), str("1"), str("a"), str("2026-10-01T00:00:00Z")}}}}, nil
		},
		cms: func() ([]configMapMeta, error) {
			return []configMapMeta{{"cfg", []string{"2026-10-08T09:58:00Z"}}, {"unrelated", []string{"2026-10-08T09:00:00Z"}}}, nil
		},
	}
}

func build(f fakeSources) timeline {
	return buildTimeline(context.Background(), f, "apps", 24, timelineNow)
}

func workloads(r timeline) []string {
	var out []string
	for _, c := range r.Changes {
		out = append(out, c.Workload)
	}
	return out
}

func TestAllSourcesReadMergedNewestFirstHelmReleasesListedNothingUnread(t *testing.T) {
	r := build(okSources(t))
	if want := []string{"Deployment/api", "HelmRelease/api", "ConfigMap/cfg"}; !reflect.DeepEqual(workloads(r), want) {
		t.Errorf("%v", workloads(r))
	}
	if !reflect.DeepEqual(r.HelmReleases, []helmReleaseRef{{"api", "flux-app"}}) || len(r.Unread) != 0 || r.Unread == nil || r.Window.From != "2026-10-08T00:00:00.000Z" {
		t.Errorf("%+v", r)
	}
}

func TestAFailingSourceIsUnreadWithItsErrorTheOthersStillReturn(t *testing.T) {
	f := okSources(t)
	f.hr = func() ([]helmRelease, error) { return nil, errors.New("403 forbidden") }
	r := build(f)
	if !reflect.DeepEqual(r.Unread, []string{"helm: 403 forbidden"}) || len(r.HelmReleases) != 0 || !contains(workloads(r), "Deployment/api") {
		t.Errorf("%+v", r)
	}
}

func TestRolloutsUnreadEveryConfigMapUpdatedInTheWindowCounts(t *testing.T) {
	f := okSources(t)
	f.ro = func() ([]rolloutGroup, error) { return nil, errors.New("timeout") }
	r := build(f)
	var cms []string
	for _, w := range workloads(r) {
		if strings.HasPrefix(w, "ConfigMap/") {
			cms = append(cms, w)
		}
	}
	if !reflect.DeepEqual(r.Unread, []string{"rollout: timeout"}) || len(cms) != 2 {
		t.Errorf("%+v %v", r.Unread, cms)
	}
}

// The shape of a client-node ApiException: a huge multi-line .message dump plus the API's real
// reason nested in the raw-JSON .body.
func TestAnApiExceptionShapedFailureIsReducedToItsConciseReason(t *testing.T) {
	f := okSources(t)
	f.hr = func() ([]helmRelease, error) {
		return nil, &mcpserver.BodyError{
			Msg:  "HTTP-Code: 403\nMessage: Unknown API Status Code!\nBody: \"{\\\"kind\\\":\\\"Status\\\"}\"\nHeaders: {\"audit-id\":\"x\"}",
			Body: `{"kind":"Status","status":"Failure","message":"helmreleases.helm.toolkit.fluxcd.io is forbidden","code":403}`,
		}
	}
	r := build(f)
	if len(r.Unread) != 1 || !strings.Contains(r.Unread[0], "forbidden") || strings.Contains(r.Unread[0], "Headers") || strings.Contains(r.Unread[0], "HTTP-Code") {
		t.Errorf("%v", r.Unread)
	}
}

func TestCappedAt50Changes(t *testing.T) {
	var many []configMapMeta
	for i := range 60 {
		many = append(many, configMapMeta{fmt.Sprintf("cm%d", i), []string{fmt.Sprintf("2026-10-08T%02d:00:00Z", i%24)}})
	}
	f := okSources(t)
	f.cms = func() ([]configMapMeta, error) { return many, nil }
	f.ro = func() ([]rolloutGroup, error) { return nil, errors.New("x") } // unread: every ConfigMap counts, so all 60 are candidates
	if n := len(build(f).Changes); n != 50 {
		t.Errorf("%d", n)
	}
}

func TestSinceHoursIsAnIntegerFromOneToAWeek(t *testing.T) {
	for in, want := range map[float64]string{0: "sinceHours: Too small: expected number to be >=1", 169: "sinceHours: Too big: expected number to be <=168", 1.5: "sinceHours: Invalid input: expected int, received number"} {
		if _, err := sinceHoursArg(mcpserver.Args{"sinceHours": in}); err == nil || err.Error() != want {
			t.Errorf("%v: %v", in, err)
		}
	}
	if h, err := sinceHoursArg(mcpserver.Args{}); err != nil || h != 24 {
		t.Errorf("default %v %v", h, err)
	}
}

func sp(s string) *string { return &s }

func withContainer(c tmplContainer) podTemplate {
	c.name = "api"
	return podTemplate{containers: []tmplContainer{c}}
}

func TestALiteralSecretEnvIsHiddenButAChangeIsStillListed(t *testing.T) {
	env := func(n, v string) tmplEnv { return tmplEnv{name: n, value: sp(v)} }
	a := withContainer(tmplContainer{env: []tmplEnv{env("DB_PASSWORD", "hunter2"), env("API-KEY", "k1"), env("SAME_TOKEN", "t"), env("URL", "postgres://u:pw@h/db")}})
	b := withContainer(tmplContainer{env: []tmplEnv{env("DB_PASSWORD", "hunter3"), env("API-KEY", "k2"), env("SAME_TOKEN", "t"), env("URL", "postgres://u:pw2@h/db")}})
	want := []fieldDiff{{"api.env.DB_PASSWORD", "(hidden)", "(hidden)"}, {"api.env.API-KEY", "(hidden)", "(hidden)"}, {"api.env.URL", "postgres://u:[REDACTED]@h/db", "postgres://u:[REDACTED]@h/db"}}
	if got := diffPodTemplates(a, b); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestASecretFlagInArgsAndCommandIsHiddenInBothForms(t *testing.T) {
	a := withContainer(tmplContainer{args: sp(`["--port=80","--password=x","--db-token","t1"]`), command: sp(`["run","--api-key","k1"]`)})
	b := withContainer(tmplContainer{args: sp(`["--port=81","--password=y","--db-token","t2"]`), command: sp(`["run","--api-key","k2"]`)})
	want := []fieldDiff{
		{"api.command", `["run","--api-key","(hidden)"]`, `["run","--api-key","(hidden)"]`},
		{"api.args", `["--port=80","--password=(hidden)","--db-token","(hidden)"]`, `["--port=81","--password=(hidden)","--db-token","(hidden)"]`},
	}
	if got := diffPodTemplates(a, b); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}
