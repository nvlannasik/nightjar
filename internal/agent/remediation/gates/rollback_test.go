package gates

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
)

func undo(to float64, ns string) Proposal {
	return Proposal{Action: "k8s_rollout_undo", Namespace: ns, Name: "invoice-worker",
		ToolParams: map[string]any{"namespace": ns, "name": "invoice-worker", "kind": "deployment", "to_revision": to}}
}

func timeline(unread []string, cs ...changes.Change) *changes.ChangeTimeline {
	return &changes.ChangeTimeline{Namespace: "bench-a14", Changes: cs, Unread: unread}
}

func spec(rev, at string) changes.Change {
	return changes.Change{At: at, Source: "rollout", Kind: "spec-change", Workload: "Deployment/invoice-worker", Revision: rev}
}

func restart(rev, at string) changes.Change {
	c := spec(rev, at)
	c.Kind = "restart"
	return c
}

func TestRollbackTargetIsTheRevisionBeforeTheNewest(t *testing.T) {
	if RollbackRefusal(undo(1, "bench-a14"), timeline(nil, spec("2", "t1"))) != "" {
		t.Fatal("rev 2 newest, 1 is the target")
	}
	two := timeline(nil, spec("2", "t1"), spec("4", "t3"))
	if RollbackRefusal(undo(3, "bench-a14"), two) != "" {
		t.Fatal("rev 4 is newest, so 3")
	}
	for _, to := range []float64{1, 4} {
		if why := RollbackRefusal(undo(to, "bench-a14"), two); !strings.Contains(why, "to_revision: 3") {
			t.Fatal(to, why)
		}
	}
	// newest is the highest revision NUMBER, not the latest timestamp (a reused ReplicaSet)
	reused := timeline(nil, spec("2", "01:00"), spec("3", "02:00"), spec("4", "00:30"))
	if RollbackRefusal(undo(3, "bench-a14"), reused) != "" || !strings.Contains(RollbackRefusal(undo(2, "bench-a14"), reused), "to_revision: 3") {
		t.Fatal("highest number wins")
	}
}

func TestRollbackFailsClosed(t *testing.T) {
	other := spec("2", "t1")
	other.Workload = "Deployment/other"
	for want, tl := range map[string]*changes.ChangeTimeline{
		"no change timeline": nil,
		"could not be read":  timeline([]string{"rollout: 403 forbidden"}, spec("2", "t1")),
		"no change to":       timeline(nil, restart("2", "t1")),
		"first":              timeline(nil, spec("1", "t1")),
	} {
		if why := RollbackRefusal(undo(1, "bench-a14"), tl); !strings.Contains(why, want) {
			t.Errorf("%s: %q", want, why)
		}
	}
	if !strings.Contains(RollbackRefusal(undo(1, "bench-a14"), timeline([]string{"cluster: timeout"}, spec("2", "t1"))), "could not be read") ||
		!strings.Contains(RollbackRefusal(undo(1, "bench-a14"), timeline(nil, other)), "no change to") {
		t.Fatal("cluster source and another workload")
	}
	if RollbackRefusal(Proposal{Action: "k8s_rollout_restart"}, nil) != "" {
		t.Fatal("every other action passes")
	}
	// the proposal's namespace must match the timeline's, naming both
	why := RollbackRefusal(undo(1, "staging"), timeline(nil, spec("2", "t1")))
	if !strings.Contains(why, "staging") || !strings.Contains(why, "bench-a14") {
		t.Fatal(why)
	}
}

func TestStaleRollback(t *testing.T) {
	p := undo(3, "bench-a14")
	t4 := timeline(nil, spec("4", "t1"))
	if why := StaleRollbackRefusal(p, t4, `{"fromRevision":5}`); !strings.Contains(why, "revision 5") || !strings.Contains(why, "revision 4") {
		t.Fatal(why)
	}
	for _, ok := range []string{`{"fromRevision":4}`, "not json", `{"ok":true,"op":"dry_run"}`} {
		if StaleRollbackRefusal(p, t4, ok) != "" {
			t.Fatal(ok)
		}
	}
	if StaleRollbackRefusal(Proposal{Action: "k8s_rollout_restart"}, nil, "{}") != "" {
		t.Fatal("other actions")
	}
	// a recorded restart counts as the newest rollout entry, yet the TARGET still comes from the spec-change
	withRestart := timeline(nil, spec("4", "t1"), restart("5", "t2"))
	if RollbackRefusal(p, withRestart) != "" || StaleRollbackRefusal(p, withRestart, `{"fromRevision":5}`) != "" {
		t.Fatal("restart is not stale")
	}
	if why := StaleRollbackRefusal(p, withRestart, `{"fromRevision":6}`); !strings.Contains(why, "revision 6") || !strings.Contains(why, "revision 5") {
		t.Fatal(why)
	}
}

func TestRollbackDryRunSummary(t *testing.T) {
	got, err := RollbackDryRunSummary(`{"fromRevision":4,"toRevision":3,"diff":[{"field":"worker.env.QUEUE_MODE","from":"streaming","to":"batch"},{"field":"worker.image","from":"a:1","to":"a:2"}]}`)
	if err != nil || got != "revision 4 → 3\nworker.env.QUEUE_MODE: streaming → batch\nworker.image: a:1 → a:2" {
		t.Fatal(got, err)
	}
	got, _ = RollbackDryRunSummary(`{"fromRevision":2,"toRevision":1,"diff":[]}`)
	if got != "revision 2 → 1\nno container image/env/args/resources/probes difference — the change is elsewhere in the pod template; review the ReplicaSets before approving" {
		t.Fatal(got)
	}
	// each value is cut at 120 code points, never mid-surrogate
	long := strings.Repeat("😀", 200)
	got, _ = RollbackDryRunSummary(`{"fromRevision":2,"toRevision":1,"diff":[{"field":"f","from":"` + long + `","to":"x"}]}`)
	from, _, _ := strings.Cut(strings.TrimPrefix(strings.Split(got, "\n")[1], "f: "), " → ")
	if n := len([]rune(from)); n != 120 {
		t.Fatalf("%d code points", n)
	}
	if _, err := RollbackDryRunSummary("not json"); err == nil {
		t.Fatal("invalid JSON throws in TS")
	}
}
