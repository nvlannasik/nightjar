package remediation

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
)

func loadProposeCases(t *testing.T) []pgCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/propose_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct{ Cases []pgCase }
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g.Cases
}

func loadProposeCase(t *testing.T, name string) pgCase {
	t.Helper()
	for _, c := range loadProposeCases(t) {
		if c.In.Name == name {
			return c
		}
	}
	t.Fatalf("no golden case %q", name)
	return pgCase{}
}

// M2: the incident id rides to the stored card unchanged; every golden case passes none.
func TestProposeStoresTheIncidentItWasGiven(t *testing.T) {
	c := loadProposeCase(t, "restart-local")
	stored := c.Out["stored"].([]any)
	stored[0].(map[string]any)["incident"] = float64(42)
	incident := int64(42)
	runProposeCase(t, c, &incident)
}

// syncBuf: a goroutine of an earlier test may still log while the default logger is swapped.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// M4: a direct card the store declines logs TS's own line, `[remediation] not stored: …`.
func TestADeclinedDirectCardLogsAsTS(t *testing.T) {
	var buf syncBuf
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	runProposeCase(t, loadProposeCase(t, "store-duplicate"), nil)
	if out := buf.String(); !strings.Contains(out, `"[remediation] not stored: an active card already exists for this incident"`) {
		t.Errorf("log = %s", out)
	}
}
