package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/digest"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
)

type fakeDigests struct {
	items []digest.Entry
	err   error
}

func (f *fakeDigests) Archive(context.Context) ([]digest.Entry, error) { return f.items, f.err }

func TestListPostmortems(t *testing.T) {
	fx := newIncRig(t)
	if _, b := fx.get("/postmortems"); !strings.Contains(b, `"items":[]`) {
		t.Errorf("a list is [], never null: %s", b)
	}
	u, ns := "U1", "shop"
	at := time.Unix(1_800_000_000, 0).UTC()
	hl := "shop cannot take orders"
	fx.pm.list = []postmortem.Summary{{IncidentID: 7, Alertname: "A", Headline: &hl, Namespace: &ns, RequestedBy: &u, CreatedAt: at, Revisions: 3}, {IncidentID: 8, Alertname: "B", CreatedAt: at, Revisions: 1}}
	fx.names.names = map[string]string{"U1": "Rina"}
	code, body := fx.get("/postmortems")
	var got struct{ Items []gen.PostmortemSummary }
	if err := json.Unmarshal([]byte(body), &got); code != 200 || err != nil || len(got.Items) != 2 {
		t.Fatal(code, err, body)
	}
	a, b := got.Items[0], got.Items[1]
	if a.IncidentId != 7 || a.Revisions != 3 || a.RequestedBy.Id != "U1" || *a.RequestedBy.Name != "Rina" || *a.Namespace != "shop" || !a.CreatedAt.Equal(at) {
		t.Errorf("%+v", a)
	}
	if a.Headline == nil || *a.Headline != hl || b.Headline != nil || !strings.Contains(body, `"headline":null`) {
		t.Errorf("the headline is the incident's, and null when there is none: %s", body)
	}
	if b.RequestedBy != nil || b.Namespace != nil || b.Severity != nil || b.Backend != nil {
		t.Errorf("NULLs stay null: %+v", b)
	}
	fx.pm.failAt = "List"
	if code, body := fx.get("/postmortems"); code != 503 || !strings.Contains(body, `"unavailable"`) {
		t.Errorf("%d %s", code, body)
	}
}

func TestGetPostmortem(t *testing.T) {
	fx := newIncRig(t)
	if code, body := fx.get("/incidents/7/postmortem"); code != 404 || !strings.Contains(body, `"not_found"`) {
		t.Errorf("no draft, or no incident, is a 404: %d %s", code, body)
	}
	u, b := "U1", "heavy"
	fx.pm.draft = &postmortem.Draft{ID: 4, CreatedAt: "2026-12-01T10:20:30.123Z", RequestedBy: &u, Backend: &b, Markdown: "# <b>x</b>"}
	fx.names.names = map[string]string{"U1": "Rina"}
	code, body := fx.get("/incidents/7/postmortem")
	var p gen.Postmortem
	if err := json.Unmarshal([]byte(body), &p); code != 200 || err != nil {
		t.Fatal(code, err, body)
	}
	if p.IncidentId != 7 || p.Markdown != "# <b>x</b>" || *p.Backend != "heavy" || *p.RequestedBy.Name != "Rina" ||
		!p.CreatedAt.Equal(time.Date(2026, 12, 1, 10, 20, 30, 123_000_000, time.UTC)) {
		t.Errorf("%+v", p)
	}
	fx.pm.draft.RequestedBy = nil
	if _, body := fx.get("/incidents/7/postmortem"); !strings.Contains(body, `"requested_by":null`) {
		t.Errorf("%s", body)
	}
	fx.pm.draft.CreatedAt = "garbage"
	if code, _ := fx.get("/incidents/7/postmortem"); code != 503 {
		t.Errorf("an unreadable stored date is a read that failed: %d", code)
	}
	fx.pm.failAt = "Latest"
	if code, body := fx.get("/incidents/7/postmortem"); code != 503 || !strings.Contains(body, `"unavailable"`) {
		t.Errorf("%d %s", code, body)
	}
}

func TestListDigests(t *testing.T) {
	fd := &fakeDigests{}
	fx := newIncRig(t, func(d *Deps) { d.Digests = fd })
	if _, b := fx.get("/digests"); !strings.Contains(b, `"items":[]`) {
		t.Errorf("%s", b)
	}
	at := time.Unix(1_800_000_000, 0).UTC()
	fd.items = []digest.Entry{{Day: "2026-12-02", Text: "*two*", PostedAt: at}, {Day: "2026-12-01", Text: "one", PostedAt: at}}
	code, body := fx.get("/digests")
	var got struct{ Items []gen.Digest }
	if err := json.Unmarshal([]byte(body), &got); code != 200 || err != nil || len(got.Items) != 2 || got.Items[0].Day != "2026-12-02" || got.Items[0].Text != "*two*" || !got.Items[0].PostedAt.Equal(at) {
		t.Fatal(code, err, body)
	}
	fd.err = errBoom
	if code, body := fx.get("/digests"); code != 503 || !strings.Contains(body, `"unavailable"`) {
		t.Errorf("%d %s", code, body)
	}
}
