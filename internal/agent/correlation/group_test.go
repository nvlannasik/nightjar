package correlation

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// testdata/group_text.json is buildGroupAlertText, commonLabels, commonAnnotationsOf,
// distinctSubjects and groupIdentity run by the TS code over the TS test fixtures and the five
// replay alert cases (whose `trigger` the TS built; the generator asserted equality). Never edited by hand.
func TestGoldenAgainstTS(t *testing.T) {
	raw, err := os.ReadFile("testdata/group_text.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name              string
		GroupLabels       map[string]string
		Alerts            []AlertItem
		CommonAnnotations map[string]string
		Text              string
		Common            map[string]string
		CommonAnn         map[string]string
		Subjects          json.RawMessage // TS's own JSON: a key Go drops or adds fails the compare
		Identity          map[string]string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 22 {
		t.Fatalf("golden has %d cases, want 22: the set was changed or truncated", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if got := BuildGroupAlertText(c.GroupLabels, c.Alerts, c.CommonAnnotations); got != c.Text {
				t.Errorf("text\n got: %q\nwant: %q", got, c.Text)
			}
			if got := CommonLabels(c.Alerts); !reflect.DeepEqual(got, c.Common) {
				t.Errorf("CommonLabels = %v, want %v", got, c.Common)
			}
			if got := CommonAnnotationsOf(c.Alerts); !reflect.DeepEqual(got, c.CommonAnn) {
				t.Errorf("CommonAnnotationsOf = %v, want %v", got, c.CommonAnn)
			}
			if got, want := asAny(t, DistinctSubjects(c.Alerts)), asAny(t, c.Subjects); !reflect.DeepEqual(got, want) {
				t.Errorf("DistinctSubjects = %v, want %v", got, want)
			}
			if got := GroupIdentity(nil, c.GroupLabels, c.Alerts); !reflect.DeepEqual(got, c.Identity) {
				t.Errorf("GroupIdentity = %v, want %v", got, c.Identity)
			}
		})
	}
}

// asAny is v as JSON decoded into any (a json.RawMessage is decoded as is): both sides compared as data.
func asAny(t *testing.T, v any) any {
	t.Helper()
	b, ok := v.(json.RawMessage)
	if !ok {
		var err error
		if b, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGoldenCoversReplayAlerts(t *testing.T) {
	raw, _ := os.ReadFile("testdata/group_text.json")
	for _, n := range []string{"replay-cert", "replay-crashloop", "replay-error-rate", "replay-latency", "replay-log-spike"} {
		if !strings.Contains(string(raw), `"`+n+`"`) {
			t.Errorf("golden lacks %s", n)
		}
	}
}

func TestGroupIdentityPrefersPayloadCommonThenGroupLabels(t *testing.T) {
	alerts := []AlertItem{{Labels: map[string]string{"alertname": "X", "namespace": "prod", "pod": "a"}}, {Labels: map[string]string{"alertname": "X", "namespace": "prod", "pod": "b"}}}
	if got := GroupIdentity(map[string]string{"alertname": "X", "namespace": "prod"}, nil, alerts); len(got) != 2 {
		t.Errorf("payload common labels lost: %v", got)
	}
	if got := GroupIdentity(map[string]string{}, map[string]string{"alertname": "X"}, alerts); len(got) != 1 || got["alertname"] != "X" {
		t.Errorf("groupLabels fallback: %v", got)
	}
	if got := GroupIdentity(nil, nil, alerts); !reflect.DeepEqual(got, map[string]string{"alertname": "X", "namespace": "prod"}) {
		t.Errorf("computed intersection: %v", got)
	}
	if got := GroupIdentity(nil, nil, []AlertItem{{Labels: map[string]string{"alertname": "Solo"}}}); got["alertname"] != "Solo" {
		t.Errorf("never empty: %v", got)
	}
	if got := GroupIdentity(nil, nil, nil); got == nil || len(got) != 0 {
		t.Errorf("no alerts: %v", got)
	}
}

func TestMalformedStartsAtNeverPanics(t *testing.T) {
	a := AlertItem{Labels: map[string]string{"alertname": "X"}, StartsAt: "not-a-date"}
	if txt := BuildGroupAlertText(nil, []AlertItem{a}, nil); strings.Contains(txt, "Firing since") {
		t.Errorf("malformed startsAt rendered: %q", txt)
	}
}
