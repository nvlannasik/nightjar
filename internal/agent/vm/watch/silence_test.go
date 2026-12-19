package watch

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

type goldenFile struct {
	Silence []struct {
		Name          string
		Silent        []SilentEntry
		All           []WatchedHost
		SilentSeconds float64
		Now           time.Time
		Want          string
	}
	Recovery []struct {
		Name          string
		Host          RecoveredInfo
		All           []WatchedHost
		SilentSeconds float64
		Now           time.Time
		Want          string
	}
	Duration []struct {
		Seconds float64
		Want    string
	}
	Quorum []struct {
		Hosts         []WatchedHost
		SilentSeconds float64
		Want          string
	}
	Roles []struct {
		Snapshot map[string]any
		Want     string
	}
}

func readGolden(t *testing.T) goldenFile {
	t.Helper()
	b, err := os.ReadFile("testdata/silence.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func wantCount(t *testing.T, name string, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("%s golden has %d cases, want %d: the set was changed or truncated", name, got, want)
	}
}

func TestSilenceMessageMatchesTS(t *testing.T) {
	g := readGolden(t)
	wantCount(t, "silence", len(g.Silence), 17)
	for _, c := range g.Silence {
		if got := SilenceMessage(c.Silent, c.All, c.SilentSeconds, c.Now); got != c.Want {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, got, c.Want)
		}
	}
}

func TestRecoveryMessageMatchesTS(t *testing.T) {
	g := readGolden(t)
	wantCount(t, "recovery", len(g.Recovery), 11)
	for _, c := range g.Recovery {
		if got := RecoveryMessage(c.Host, c.All, c.SilentSeconds, c.Now); got != c.Want {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, got, c.Want)
		}
	}
}

func TestDurationMatchesTS(t *testing.T) {
	g := readGolden(t)
	wantCount(t, "duration", len(g.Duration), 20)
	for _, c := range g.Duration {
		if got := Duration(c.Seconds); got != c.Want {
			t.Errorf("Duration(%v) = %q, want %q", c.Seconds, got, c.Want)
		}
	}
}

func jsList(xs []string) string { return "[" + strings.Join(quoted(xs), ",") + "]" }

func quoted(xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		b, _ := json.Marshal(x)
		out[i] = string(b)
	}
	return out
}

func TestQuorumMatchesTS(t *testing.T) {
	g := readGolden(t)
	wantCount(t, "quorum", len(g.Quorum), 8)
	for i, c := range g.Quorum {
		got := "null"
		if q := ComputeQuorum(c.Hosts, c.SilentSeconds); q != nil {
			got = fmt.Sprintf(`{"members":%d,"alive":%s,"silent":%s,"has":%t}`, q.Members, jsList(q.Alive), jsList(q.Silent), q.Has)
		}
		if got != c.Want {
			t.Errorf("quorum case %d: got %s want %s", i, got, c.Want)
		}
	}
}

func TestHostRolesMatchesTS(t *testing.T) {
	g := readGolden(t)
	wantCount(t, "roles", len(g.Roles), 9)
	for i, c := range g.Roles {
		r := HostRoles(c.Snapshot)
		if got := fmt.Sprintf(`{"etcd":%t,"controlPlane":%t}`, r.Etcd, r.ControlPlane); got != c.Want {
			t.Errorf("roles case %d: got %s want %s", i, got, c.Want)
		}
	}
}
