package incidents

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

func newDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}

func sp(s string) *string { return &s }

// multi is the registry of a two-cluster deployment whose own cluster is dev.
var multi = cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}

// cluster0 is a single-cluster deployment: no scope, nothing keyed.
var cluster0 = cluster.Registry{}

type fxIncident struct {
	ID               int64   `json:"id"`
	CreatedAt        string  `json:"created_at"`
	Cluster          *string `json:"cluster"`
	Severity         *string `json:"severity"`
	AssessedSeverity *string `json:"assessed_severity"`
	Confidence       *string `json:"confidence"`
	RootCause        *string `json:"root_cause"`
}

type fxFeedback struct {
	IncidentID int64   `json:"incident_id"`
	CreatedAt  string  `json:"created_at"`
	Confirmed  *string `json:"confirmed_root_cause"`
	Action     *string `json:"action_taken"`
	Outcome    *string `json:"outcome"`
}

type fxSimilar struct {
	CreatedAt string  `json:"created_at"`
	Alertname string  `json:"alertname"`
	Namespace *string `json:"namespace"`
	RootCause *string `json:"root_cause"`
	Overlap   int     `json:"overlap"`
}

type fxCase struct {
	Name      string            `json:"name"`
	Labels    map[string]string `json:"labels"`
	QueryText string            `json:"queryText"`
	Cluster   *string           `json:"cluster"`
	Local     *string           `json:"local"`
}

// fixture is testdata/recall_rows.json; the *.golden files are what the TS IncidentMemory.recall
// printed for these rows (scratch generator, never committed).
type fixture struct {
	Incidents []fxIncident `json:"incidents"`
	Feedback  []fxFeedback `json:"feedback"`
	Similar   []fxSimilar  `json:"similar"`
	Cases     []fxCase     `json:"cases"`
}

func loadFixture(t *testing.T) fixture {
	t.Helper()
	b, err := os.ReadFile("testdata/recall_rows.json")
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/recall_" + name + ".golden")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// seed inserts a bare top-level incident and returns its id.
func seed(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
