package skills_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
)

const alertTag = "[mode:alert]\n"

func has(ss []*skills.Skill, name string) bool { return slices.Contains(nameList(ss), name) }

func count(ss []string, name string) int {
	n := 0
	for _, s := range ss {
		if s == name {
			n++
		}
	}
	return n
}

func TestThreadAccumulatesAndNeverReAdds(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	first := th.SelectForThread(r, "T1", alertTag+"pod api-7f is OOMKilled")
	if !has(first, "oomkilled") || !has(first, "rca-format") {
		t.Fatal(nameList(first))
	}
	second := nameList(th.SelectForThread(r, "T1", "still OOMKilled, and now CrashLoopBackOff"))
	if count(second, "oomkilled") != 1 || !slices.Contains(second, "crashloopbackoff") {
		t.Fatal(second)
	}
}

func TestThreadsAreTrackedIndependently(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	th.SelectForThread(r, "T1", "OOMKilled")
	other := th.SelectForThread(r, "T2", "PersistentVolumeClaim is Pending")
	if !has(other, "pvc-pending") || has(other, "oomkilled") {
		t.Fatal(nameList(other))
	}
}

func TestThreadMapIsBoundedAndEvictsOldest(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	for i := 0; i < skills.MaxTrackedThreads+5; i++ {
		th.SelectForThread(r, fmt.Sprintf("T%d", i), "OOMKilled")
	}
	if th.Len() != skills.MaxTrackedThreads || th.Has("T0") || !th.Has(fmt.Sprintf("T%d", skills.MaxTrackedThreads+4)) {
		t.Fatal(th.Len())
	}
}

func TestGenericAlertSelectsNoPlaybookAndEvidenceSuppliesIt(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	alert := alertTag + "🚨 KubernetesPodNotHealthy\n*Severity:* `critical`\n*Summary:* Pod has been in a non-ready state for longer than 15 minutes\n*Namespace:* `sarang-tani`"
	if got := nameList(th.SelectForThread(r, "T1", alert)); !slices.Equal(got, []string{"rca-format"}) {
		t.Fatal(got)
	}
	events := "Warning  Failed  kubelet  Failed to pull image \"ghcr.io/acme/web:v9\": manifest unknown\nWarning  Failed  kubelet  Error: ImagePullBackOff"
	got := th.SelectForThread(r, "T1", events)
	for _, n := range []string{"imagepullbackoff", "gitops-drift", "rca-format"} {
		if !has(got, n) {
			t.Errorf("%s missing: %v", n, nameList(got))
		}
	}
}

var drift = []string{"ImagePullBackOff", "PersistentVolumeClaim is Pending", "503 service unavailable", "p99 latency", "rollout not progressing"}

func TestPerThreadCapEarliestWins(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	first := nameList(th.SelectForThread(r, "T1", "OOMKilled"))
	for _, s := range drift {
		th.SelectForThread(r, "T1", s)
	}
	final := th.Names("T1")
	if len(final) != skills.MaxThreadSkills || !slices.Equal(final[:len(first)], first) {
		t.Fatal(first, final)
	}
}

func TestOutputFormatRidesOutsideTheCap(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	th.SelectForThread(r, "T1", alertTag+"pod api-7f is OOMKilled")
	for _, s := range drift {
		th.SelectForThread(r, "T1", s)
	}
	names := th.Names("T1")
	if !slices.Contains(names, "rca-format") || len(names)-count(names, "rca-format") != skills.MaxThreadSkills {
		t.Fatal(names)
	}
}

func TestResolveSkillNamesInStoredOrderAndDropsUnknown(t *testing.T) {
	r := shipped(t)
	got := skills.ResolveSkillNames(r, []string{"rca-format", "oomkilled"})
	if !slices.Equal(nameList(got), []string{"rca-format", "oomkilled"}) || got[0].Body == "" {
		t.Fatal(nameList(got))
	}
	if got := skills.ResolveSkillNames(r, []string{"rca-format", "playbook-deleted-last-week"}); !slices.Equal(nameList(got), []string{"rca-format"}) {
		t.Fatal(nameList(got))
	}
	if len(skills.ResolveSkillNames(r, []string{"playbook-deleted-last-week"})) != 0 || len(skills.ResolveSkillNames(r, nil)) != 0 {
		t.Fatal("dangling names were carried")
	}
}

func TestRehydratedThreadKeepsAndAdds(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	th.Set("T-restart", skills.ResolveSkillNames(r, []string{"rca-format", "high-latency"}))
	names := nameList(th.SelectForThread(r, "T-restart", "now the pod is OOMKilled too"))
	if !slices.Contains(names, "high-latency") || !slices.Contains(names, "oomkilled") || count(names, "rca-format") != 1 {
		t.Fatal(names)
	}
}

func fillFour(r *skills.Registry, th *skills.Threads) {
	for _, s := range []string{"OOMKilled", "ImagePullBackOff", "PersistentVolumeClaim is Pending", "p99 latency"} {
		th.SelectForThread(r, "T1", alertTag+s)
	}
}

func TestNewTurnAgesOutAllButTheMostRecent(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	fillFour(r, th)
	before := th.Names("T1")
	if len(before)-count(before, "rca-format") != skills.MaxThreadSkills {
		t.Fatal("the cap was not reached", before)
	}
	dropped := th.DecayThreadSkills("T1", skills.CarriedSkills)
	kept := th.Names("T1")
	if !slices.Equal(kept, before[len(before)-skills.CarriedSkills:]) || !slices.Equal(dropped, before[:len(before)-skills.CarriedSkills]) {
		t.Fatal(kept, dropped)
	}
	next := th.SelectForThread(r, "T1", alertTag+"pod is stuck Terminating with a finalizer")
	if !has(next, "pod-terminating") {
		t.Fatal(nameList(next))
	}
}

func TestDecayIsANoOpWithinTheKeepLimit(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	th.SelectForThread(r, "T1", "[mode:conversation]\np99 latency is up")
	before := th.Names("T1")
	if len(before) > skills.CarriedSkills || len(th.DecayThreadSkills("T1", skills.CarriedSkills)) != 0 || !slices.Equal(th.Names("T1"), before) || len(th.DecayThreadSkills("never-seen", 2)) != 0 {
		t.Fatal(before)
	}
}

func TestOutputFormatReturnsOnNextAlertTurnNotConversation(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	fillFour(r, th)
	if !slices.Contains(th.DecayThreadSkills("T1", skills.CarriedSkills), "rca-format") {
		t.Fatal("expected the fixture to age it out")
	}
	if next := th.SelectForThread(r, "T1", alertTag+"pod is not ready"); !has(next, "rca-format") {
		t.Fatal(nameList(next))
	}
	// A mode-keyed skill is never inherited into a conversation turn.
	th.DecayThreadSkills("T1", skills.CarriedSkills)
	if casual := th.SelectForThread(r, "T1", "[mode:conversation]\nberapa pod yang jalan?"); has(casual, "rca-format") {
		t.Fatal(nameList(casual))
	}
}

// JS `slice(-0)` keeps everything: keep=0 drops nothing but mode-keyed skills.
func TestDecayKeepZeroMirrorsJSSliceMinusZero(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	fillFour(r, th)
	n := len(th.Names("T1"))
	dropped := th.DecayThreadSkills("T1", 0)
	if !slices.Equal(dropped, []string{"rca-format"}) || len(th.Names("T1")) != n-1 {
		t.Fatal(dropped, th.Names("T1"))
	}
}

func TestThreadsAreRaceFree(t *testing.T) {
	r, th := shipped(t), skills.NewThreads()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("T%d", i%3)
			for j := 0; j < 50; j++ {
				th.SelectForThread(r, id, alertTag+drift[j%len(drift)])
				th.Names(id)
				th.DecayThreadSkills(id, 2)
			}
		}(i)
	}
	wg.Wait()
}

func TestDeleteForgetsAThread(t *testing.T) {
	th := skills.NewThreads()
	th.Set("a", nil)
	th.Set("b", nil)
	th.Delete("a")
	th.Delete("missing")
	if th.Has("a") || !th.Has("b") || th.Len() != 1 {
		t.Error("Delete must drop exactly the named thread")
	}
}
