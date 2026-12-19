package vmhttp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

type beat struct {
	host, version string
	units         []string
	snap          map[string]any
	place         vm.HostPlace
}

type fakeStore struct {
	mu     sync.Mutex
	beats  []beat
	asked  []string
	claims map[string]*vm.ClaimedAction // host -> action
	owners map[int64]string             // claimed action id -> host, as the real UPDATE scopes it
	remed  map[int64]int64
	err    error
}

func (f *fakeStore) Heartbeat(_ context.Context, host string, units []string, version string, snap map[string]any, place vm.HostPlace) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beats = append(f.beats, beat{host, version, units, snap, place})
	return f.err
}

func (f *fakeStore) Claim(_ context.Context, host string) (*vm.ClaimedAction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, host)
	return f.claims[host], f.err
}

func (f *fakeStore) Finish(_ context.Context, id int64, host string, _ vm.Status, _ any) (*int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil || f.owners[id] != host {
		return nil, false, f.err
	}
	delete(f.owners, id)
	if r, ok := f.remed[id]; ok {
		return &r, true, nil
	}
	return nil, true, nil
}

type result struct {
	host string
	id   int64
	rem  *int64
	body map[string]any
}

type rig struct {
	f       *fakeStore
	srv     *httptest.Server
	results chan result
}

func newRig(t *testing.T) *rig {
	t.Helper()
	f := &fakeStore{owners: map[int64]string{}, remed: map[int64]int64{}}
	r := &rig{f: f, results: make(chan result, 8)}
	h := Routes(f, map[string]string{"vm-a": "tok-a", "vm-b": "tok-b"}, func(_ context.Context, host string, id int64, rem *int64, body map[string]any) {
		r.results <- result{host, id, rem, body}
	})
	r.srv = httptest.NewServer(h)
	t.Cleanup(r.srv.Close)
	return r
}

func (r *rig) call(t *testing.T, path, auth, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", r.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func eq[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestUnknownOrMissingTokenIs401(t *testing.T) {
	r := newRig(t)
	for _, a := range []string{"", "Bearer nope"} {
		c, b := r.call(t, "/vm/actions/claim", a, "{}")
		eq(t, c, 401)
		eq(t, b, "")
	}
}

func TestClaimAnswersForTheTokensHost(t *testing.T) {
	r := newRig(t)
	r.f.claims = map[string]*vm.ClaimedAction{"vm-a": {ID: 3, Unit: "nginx.service", Action: "restart"}}
	c, b := r.call(t, "/vm/actions/claim", "Bearer tok-a", `{"host":"vm-b"}`)
	eq(t, c, 200)
	eq(t, b, `{"id":3,"unit":"nginx.service","action":"restart"}`)
	c, b = r.call(t, "/vm/actions/claim", "Bearer tok-b", "")
	eq(t, c, 204)
	eq(t, b, "")
	eq(t, strings.Join(r.f.asked, ","), "vm-a,vm-b")
}

func TestClaimJournalCarriesParamsFirst(t *testing.T) {
	r := newRig(t)
	r.f.claims = map[string]*vm.ClaimedAction{"vm-a": {ID: 4, Unit: "x.service", Action: "journal", Params: map[string]any{"lines": float64(50), "sinceMinutes": float64(10)}}}
	_, b := r.call(t, "/vm/actions/claim", "Bearer tok-a", "{}")
	eq(t, b, `{"lines":50,"sinceMinutes":10,"id":4,"unit":"x.service","action":"journal"}`)
}

func TestHeartbeatAndResult(t *testing.T) {
	r := newRig(t)
	c, b := r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"units":["nginx.service",7,null],"version":1}`)
	eq(t, c, 204)
	eq(t, b, "")
	got := r.f.beats[0]
	eq(t, got.host, "vm-a")
	eq(t, got.version, "1")
	eq(t, strings.Join(got.units, "|"), "nginx.service")
	if got.snap != nil || got.place.Cluster != nil || got.place.Node != nil {
		t.Fatalf("expected nil snapshot and place: %+v", got)
	}
	r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"version":"3","snapshot":{"memory":{"totalBytes":1}}}`)
	r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"version":"3","snapshot":[1,2]}`)
	r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"version":"4","cluster":"stg","node":"worker1"}`)
	if r.f.beats[1].snap == nil || r.f.beats[2].snap != nil {
		t.Fatalf("snapshot: object kept, array dropped: %+v %+v", r.f.beats[1], r.f.beats[2])
	}
	if p := r.f.beats[3].place; p.Cluster == nil || *p.Cluster != "stg" || *p.Node != "worker1" {
		t.Fatalf("place: %+v", p)
	}

	r.f.owners[3], r.f.remed[3] = "vm-a", 12
	c, _ = r.call(t, "/vm/actions/3/result", "Bearer tok-a", `{"status":"succeeded","exitCode":0}`)
	eq(t, c, 204)
	select {
	case res := <-r.results:
		eq(t, res.host+"/"+res.body["status"].(string), "vm-a/succeeded")
		eq(t, res.id, 3)
		eq(t, *res.rem, 12)
	case <-time.After(2 * time.Second):
		t.Fatal("onResult not called")
	}
}

func TestResultStatusCodes(t *testing.T) {
	r := newRig(t)
	r.f.owners[3] = "vm-a"
	for _, tc := range []struct {
		path, body string
		want       int
	}{
		{"/vm/actions/3/result", `{"status":"nope"}`, 400},
		{"/vm/actions/3/result", `{}`, 400},
		{"/vm/actions/abc/result", `{"status":"failed"}`, 400},
		{"/vm/actions/1.5/result", `{"status":"failed"}`, 400},
		{"/vm/actions/9/result", `{"status":"failed"}`, 404},
		{"/vm/actions/3/result", `{"status":"refused"}`, 204},
	} {
		c, b := r.call(t, tc.path, "Bearer tok-a", tc.body)
		eq(t, c, tc.want)
		eq(t, b, "")
	}
}

func TestStoreErrorIs500NoBody(t *testing.T) {
	r := newRig(t)
	r.f.err = io.ErrUnexpectedEOF
	for _, p := range []string{"/vm/heartbeat", "/vm/actions/claim", "/vm/actions/1/result"} {
		c, b := r.call(t, p, "Bearer tok-a", `{"status":"failed"}`)
		eq(t, c, 500)
		eq(t, b, "")
	}
}

// Review Focus 3: the routes are public on the internet.
func TestVMAPIAuthAndIsolation(t *testing.T) {
	r := newRig(t)
	for _, a := range []string{"", "tok-a", "Bearer", "Bearer ", "bearer tok-a", "Basic tok-a", "Bearer tok-a x", "Bearer tok-A"} {
		for _, p := range []string{"/vm/heartbeat", "/vm/actions/claim", "/vm/actions/1/result"} {
			c, b := r.call(t, p, a, `{"status":"failed"}`)
			eq(t, c, 401)
			eq(t, b, "")
		}
	}
	if len(r.f.beats) != 0 || len(r.f.asked) != 0 {
		t.Fatal("an unauthenticated call reached the store")
	}

	// VM A's token cannot finish VM B's action, even naming it in the body.
	r.f.owners[7] = "vm-b"
	c, _ := r.call(t, "/vm/actions/7/result", "Bearer tok-a", `{"status":"succeeded","host":"vm-b"}`)
	eq(t, c, 404)
	if _, ok := r.f.owners[7]; !ok {
		t.Fatal("vm-a finished vm-b's action")
	}
	select {
	case <-r.results:
		t.Fatal("onResult ran for a refused finish")
	default:
	}
	c, _ = r.call(t, "/vm/actions/7/result", "Bearer tok-b", `{"status":"succeeded"}`)
	eq(t, c, 204)

	// express.json(): 100 kB cap -> 413, bad JSON -> 400 (both before auth, as in TS).
	c, b := r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"pad":"`+strings.Repeat("x", 101*1024)+`"}`)
	eq(t, c, 413)
	eq(t, b, "")
	c, _ = r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"units":`)
	eq(t, c, 400)
	c, _ = r.call(t, "/vm/heartbeat", "Bearer tok-a", `"str"`)
	eq(t, c, 400)

	// A snapshot over 64 KiB is dropped; the heartbeat still succeeds.
	n := len(r.f.beats)
	c, _ = r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"version":"3","snapshot":{"pad":"`+strings.Repeat("x", 70*1024)+`"}}`)
	eq(t, c, 204)
	if r.f.beats[n].snap != nil {
		t.Fatal("oversized snapshot kept")
	}

	// A bad place name reads as nil.
	r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"cluster":"../etc","node":7}`)
	r.call(t, "/vm/heartbeat", "Bearer tok-a", `{"cluster":"Stg","node":"-x"}`)
	for _, b := range r.f.beats[n+1:] {
		if b.place.Cluster != nil || b.place.Node != nil {
			t.Fatalf("bad place kept: %+v", b.place)
		}
	}
}
