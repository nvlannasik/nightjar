package k8s

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/response"
)

func compact(t *testing.T, typed bool, items ...string) []CompactRow {
	t.Helper()
	raw := make([]json.RawMessage, len(items))
	for i, s := range items {
		raw[i] = json.RawMessage(s)
	}
	rows, err := CompactCustomResources(raw, typed)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestCompactRowsCarryTheReadyConditionAndCapItsMessage(t *testing.T) {
	rows := compact(t, false,
		`{"metadata":{"name":"devops-ai-agent","namespace":"devops-tools","creationTimestamp":"2026-07-10T10:00:00Z"},
		  "status":{"conditions":[{"type":"Released","status":"True","message":"ok"},{"type":"Ready","status":"False","message":"`+strings.Repeat("M", 300)+`"}]}}`,
		`{"metadata":{"name":"bare"}}`) // no status at all
	if *rows[0].Ready != "False" || len(*rows[0].Message) != 200 {
		t.Errorf("%+v", rows[0])
	}
	if b, _ := response.Marshal(rows[1]); string(b) != `{"name":"bare"}` {
		t.Errorf("%s", b)
	}
}

func TestCompactRowsSaySinceWhenReadyIsWhatItIsAndMarkASuspendedFluxObject(t *testing.T) {
	rows := compact(t, false,
		`{"metadata":{"name":"checkout-gateway","namespace":"flux-app"},"status":{"conditions":[{"type":"Ready","status":"False","message":"Failed to install after 4 attempt(s)","lastTransitionTime":"2026-11-09T17:09:18Z"}]}}`,
		`{"metadata":{"name":"loadgen","namespace":"flux-app"},"spec":{"suspend":true},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`,
		`{"metadata":{"name":"x"},"spec":{"suspend":false}}`)
	stalled, paused, plain := rows[0], rows[1], rows[2]
	if *stalled.Since != "2026-11-09T17:09:18Z" || paused.Suspended == nil || !*paused.Suspended {
		t.Errorf("%+v %+v", stalled, paused)
	}
	if paused.Since != nil { // no transition time, no field
		t.Errorf("since on %+v", paused)
	}
	if plain.Suspended != nil { // suspend: false is not worth a field
		t.Errorf("suspended on %+v", plain)
	}
	if b, _ := response.Marshal(paused); string(b) != `{"name":"loadgen","namespace":"flux-app","ready":"True","suspended":true}` {
		t.Errorf("%s", b)
	}
}
