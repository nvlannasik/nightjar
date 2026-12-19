package digest

import (
	"context"
	"errors"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"reflect"
	"sort"
	"testing"
	"time"
)

type funcTools func(name string) (string, error)

func (f funcTools) CallTool(_ context.Context, name string, _ map[string]any) (string, error) {
	return f(name)
}

type fakeInc struct {
	counts func() ([]IncidentCount, error)
	open   func() (*int, error)
}

func (i fakeInc) IncidentCounts(context.Context, int, int) ([]IncidentCount, error) {
	return i.counts()
}
func (i fakeInc) OpenTotal(context.Context) (*int, error) { return i.open() }

var nowJakarta8 = time.Date(2026, 11, 21, 1, 0, 0, 0, time.UTC)

func flatWeek() []vm.StoredPoint {
	var out []vm.StoredPoint
	for m := 7 * 24 * 60; m >= 0; m -= 60 {
		out = append(out, vm.StoredPoint{At: nowJakarta8.Add(-time.Duration(m) * time.Minute),
			Point: vm.HistoryPoint{MemTotal: ptr(2000 * vm.Mib), MemAvailable: ptr(800 * vm.Mib)}})
	}
	return out
}

// TS collect.test: a failing source is listed as unread and the others still arrive.
func TestCollectFailingSourceIsUnreadOthersArrive(t *testing.T) {
	d := CollectDigest(context.Background(), Deps{
		Hosts: goldenSource{[]HostInfo{{Name: "stg.worker1", Node: "worker1"}}, map[string][]vm.StoredPoint{"stg.worker1": flatWeek()}},
		Incidents: fakeInc{
			counts: func() ([]IncidentCount, error) { return []IncidentCount{}, nil },
			open:   func() (*int, error) { return nil, errors.New("connection refused") },
		},
		Tools: funcTools(func(name string) (string, error) {
			if name == "k8s_get_custom_resources" {
				return "[]", nil
			}
			return `{"groups":[]}`, nil
		}),
		TimeZone: "Asia/Jakarta", Now: nowJakarta8,
	})
	if d.Day != "2026-11-21" {
		t.Errorf("day %s", d.Day)
	}
	if len(d.Hosts) != 1 || d.Hosts[0].Name != "worker1" {
		t.Errorf("the node name, not the token's name: %+v", d.Hosts)
	}
	if d.Firing == nil || len(d.Firing) != 0 {
		t.Errorf("firing is read and empty, got %#v", d.Firing)
	}
	if d.OpenTotal != nil {
		t.Error("open total is unread")
	}
	if want := []string{"open incidents (connection refused)"}; !reflect.DeepEqual(d.Unread, want) {
		t.Errorf("unread %v", d.Unread)
	}
}

func TestCollectNoHostAgentsAndUnexpectedAnswers(t *testing.T) {
	d := CollectDigest(context.Background(), Deps{
		Hosts:     goldenSource{},
		Incidents: fakeInc{counts: func() ([]IncidentCount, error) { return nil, nil }, open: func() (*int, error) { return nil, nil }},
		Tools:     funcTools(func(string) (string, error) { return "nope", nil }),
		TimeZone:  "UTC", Now: nowJakarta8,
	})
	if d.Hosts != nil {
		t.Error("no host agents: the section is absent")
	}
	got := append([]string(nil), d.Unread...)
	sort.Strings(got)
	if want := []string{"Alertmanager (unexpected answer)", "Flux (unexpected answer)"}; !reflect.DeepEqual(got, want) {
		t.Errorf("unread %v", got)
	}
}

// A nil HostSource is listed under Not read, and the digest says so in its text.
func TestCollectNilHostSourceIsNotRead(t *testing.T) {
	d := CollectDigest(context.Background(), Deps{
		Incidents: fakeInc{counts: func() ([]IncidentCount, error) { return nil, nil }, open: func() (*int, error) { return nil, nil }},
		Tools:     funcTools(func(string) (string, error) { return "[]", nil }),
		TimeZone:  "UTC", Now: nowJakarta8,
	})
	if d.Hosts != nil || !contains(d.Unread, "host history (no host source)") {
		t.Errorf("hosts %v unread %v", d.Hosts, d.Unread)
	}
}

func TestCollectSlowSourceTimesOutWithoutBlockingTheRest(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	d := CollectDigest(context.Background(), Deps{
		Incidents: fakeInc{counts: func() ([]IncidentCount, error) { return []IncidentCount{}, nil }, open: func() (*int, error) { return nil, nil }},
		Tools: funcTools(func(name string) (string, error) {
			if name == "alertmanager_get_alerts" {
				<-release
			}
			return "[]", nil
		}),
		TimeZone: "UTC", Now: nowJakarta8, Timeout: 50 * time.Millisecond,
	})
	if !contains(d.Unread, "Alertmanager (timed out after 0.05s)") || d.Firing != nil {
		t.Errorf("unread %v firing %v", d.Unread, d.Firing)
	}
	if d.Incidents24h == nil {
		t.Error("the other sources still arrive")
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// I4: a source that panics, on its own goroutine or on one it spawned (the two Flux reads), is unread
// with its panic. Recover reaches only its own goroutine: unguarded, either would kill the pod.
func TestCollectPanickingSourceIsUnreadNotACrash(t *testing.T) {
	d := CollectDigest(context.Background(), Deps{
		Incidents: fakeInc{counts: func() ([]IncidentCount, error) { panic("counts blew up") }, open: func() (*int, error) { return nil, nil }},
		Tools: funcTools(func(name string) (string, error) {
			if name == "k8s_get_custom_resources" {
				panic("flux blew up")
			}
			return `{"groups":[]}`, nil
		}),
		TimeZone: "UTC", Now: nowJakarta8,
	})
	for _, want := range []string{"incidents (read panicked: counts blew up)", "incidents (7 days) (read panicked: counts blew up)",
		"Flux (Flux HelmRelease read panicked: flux blew up)"} {
		if !contains(d.Unread, want) {
			t.Errorf("unread %v: want %q", d.Unread, want)
		}
	}
	if d.Firing == nil {
		t.Error("the other sources still arrive")
	}
}

func TestDigestNilSourcesAreNotRead(t *testing.T) {
	d := CollectDigest(context.Background(), Deps{TimeZone: "UTC", Now: nowJakarta8})
	for _, want := range []string{"incidents (", "incidents (7 days) (", "open incidents (", "Alertmanager (", "Flux ("} {
		found := false
		for _, u := range d.Unread {
			found = found || len(u) >= len(want) && u[:len(want)] == want
		}
		if !found {
			t.Errorf("unread %v lacks %q", d.Unread, want)
		}
	}
}
