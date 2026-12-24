package people

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

type fakeSlack struct {
	slackx.Reader
	mu    sync.Mutex
	users map[string]slackx.User
	fail  map[string]bool
	hang  bool
	calls map[string]int
	gate  chan struct{} // when set, a lookup waits for it to close
	delay time.Duration
	cur   int
	max   int
}

func (f *fakeSlack) UserInfo(ctx context.Context, id string) (slackx.User, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[id]++
	hang, fail, u := f.hang, f.fail[id], f.users[id]
	f.cur++
	f.max = max(f.max, f.cur)
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.cur--; f.mu.Unlock() }()
	if f.gate != nil {
		<-f.gate
	}
	time.Sleep(f.delay)
	if hang {
		<-ctx.Done()
		return slackx.User{}, ctx.Err()
	}
	if fail {
		return slackx.User{}, &slackx.Error{Code: "missing_scope"}
	}
	return u, nil
}

func (f *fakeSlack) total() (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		n += c
	}
	return n
}

func TestNamesPreference(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{
		"U001": {RealName: "Real Name", DisplayName: "disp", Name: "handle"},
		"U002": {DisplayName: "disp", Name: "handle"},
		"U003": {Name: "handle"},
		"U004": {},
	}}
	got := New(f).Names(context.Background(), []string{"U001", "U002", "U003", "U004"})
	if got["U001"] != "Real Name" || got["U002"] != "disp" || got["U003"] != "handle" {
		t.Errorf("%v", got)
	}
	if _, ok := got["U004"]; ok {
		t.Error("an unnamed id is absent")
	}
}

func TestNamesOnlyRealIDsOncePerCall(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {Name: "a"}, "W123": {Name: "b"}}}
	got := New(f).Names(context.Background(), []string{"U001", "U001", "W123", "u001", "bot", "U1", "UABC DEF", "", "B001", "U001"})
	if f.calls["U001"] != 1 || f.calls["W123"] != 1 || f.total() != 2 || len(got) != 2 {
		t.Errorf("calls %v got %v", f.calls, got)
	}
}

func TestNamesCache(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {Name: "a"}, "U002": {Name: "b"}}, fail: map[string]bool{"U002": true}}
	now := time.Unix(1_800_000_000, 0)
	d := New(f)
	d.now = func() time.Time { return now }
	ctx := context.Background()
	d.Names(ctx, []string{"U001", "U002"})
	now = now.Add(4*time.Minute + 59*time.Second)
	d.Names(ctx, []string{"U001", "U002"})
	if f.calls["U001"] != 1 || f.calls["U002"] != 1 {
		t.Fatalf("inside the windows: %v", f.calls)
	}
	f.mu.Lock()
	f.fail["U002"] = false
	f.mu.Unlock()
	now = now.Add(2 * time.Second) // 5 min 1 s: the failure is retried, the name is not
	got := d.Names(ctx, []string{"U001", "U002"})
	if f.calls["U001"] != 1 || f.calls["U002"] != 2 || got["U002"] != "b" {
		t.Fatalf("after 5 min: %v %v", f.calls, got)
	}
	now = now.Add(time.Hour)
	d.Names(ctx, []string{"U001"})
	if f.calls["U001"] != 2 {
		t.Errorf("after 1 h: %v", f.calls)
	}
}

func TestNamesSlackThatNeverAnswers(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {Name: "a"}}, hang: true}
	d := New(f)
	d.timeout, d.lookupCap = 50*time.Millisecond, 100*time.Millisecond
	start := time.Now()
	got := d.Names(context.Background(), []string{"U001"})
	if time.Since(start) > time.Second || len(got) != 0 {
		t.Errorf("%v after %v", got, time.Since(start))
	}
}

func TestNamesNoSlack(t *testing.T) {
	if got := New(nil).Names(context.Background(), []string{"U001"}); got == nil || len(got) != 0 {
		t.Error(got)
	}
}

func TestNamesLateAnswerIsKept(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {Name: "a"}}, gate: make(chan struct{})}
	d := New(f)
	d.timeout = 50 * time.Millisecond
	if got := d.Names(context.Background(), []string{"U001"}); len(got) != 0 {
		t.Fatalf("first: %v", got)
	}
	close(f.gate) // Slack answers after the bound
	d.timeout = time.Second
	got := d.Names(context.Background(), []string{"U001"})
	if got["U001"] != "a" || f.calls["U001"] != 1 {
		t.Errorf("second: %v calls %v", got, f.calls)
	}
}

func TestNamesCancelledCallerDoesNotMarkFailure(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {Name: "a"}}, gate: make(chan struct{})}
	d := New(f)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	if got := d.Names(ctx, []string{"U001"}); len(got) != 0 {
		t.Fatalf("cancelled: %v", got)
	}
	close(f.gate)
	got := d.Names(context.Background(), []string{"U001"})
	if got["U001"] != "a" || f.calls["U001"] != 1 {
		t.Errorf("after: %v calls %v", got, f.calls)
	}
}

func TestNamesOneLookupPerIDAcrossCallers(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {Name: "a"}}, delay: 50 * time.Millisecond}
	d := New(f)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if d.Names(context.Background(), []string{"U001"})["U001"] != "a" {
				t.Error("no name")
			}
		}()
	}
	wg.Wait()
	if f.calls["U001"] != 1 {
		t.Errorf("%d requests", f.calls["U001"])
	}
}

func TestNamesAtMostFourLookupsOpen(t *testing.T) {
	users := map[string]slackx.User{}
	var ids []string
	for i := range 20 {
		id := "U" + strings.Repeat("0", 3) + string(rune('A'+i))
		users[id] = slackx.User{Name: id}
		ids = append(ids, id)
	}
	f := &fakeSlack{users: users, delay: 20 * time.Millisecond}
	if got := New(f).Names(context.Background(), ids); len(got) != 20 || f.max > 4 || f.max < 2 {
		t.Errorf("named %d, at most %d open at once", len(got), f.max)
	}
}

func TestProfilesCarryHandleTitleAndDeactivation(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{
		"U001": {RealName: "Real Name", Name: "legacy", DisplayName: "realname", Title: "SRE"},
		"U002": {Name: "gone", DisplayName: "gone", Deleted: true},
		"U003": {},
	}}
	got, code := New(f).Profiles(context.Background(), []string{"U001", "U002", "U003", "not-an-id"})
	if code != "" || len(got) != 3 {
		t.Fatalf("%v %q", got, code)
	}
	if got["U001"] != (Profile{Name: "Real Name", Handle: "realname", Title: "SRE"}) || !got["U002"].Deactivated || got["U002"].Name != "gone" {
		t.Errorf("%+v", got)
	}
	if p, ok := got["U003"]; !ok || p.Name != "" {
		t.Errorf("an answered id with no name still has a profile: %+v", got)
	}
}

func TestProfilesSaySlacksErrorCodeAndNothingElse(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {Name: "a"}}, fail: map[string]bool{"U002": true}}
	got, code := New(f).Profiles(context.Background(), []string{"U001", "U002"})
	if code != "missing_scope" {
		t.Errorf("code %q", code)
	}
	if _, ok := got["U002"]; ok || got["U001"].Name != "a" {
		t.Errorf("a failed id has no profile: %+v", got)
	}
	// an error that is not Slack's own is no code, and its text (it may name a URL) is never passed on
	f.fail = nil
	d := New(&plainFail{})
	if _, code := d.Profiles(context.Background(), []string{"U001"}); code != "unavailable" {
		t.Errorf("code %q", code)
	}
	if _, code := New(nil).Profiles(context.Background(), []string{"U001"}); code != "" {
		t.Errorf("no Slack is not an error: %q", code)
	}
}

type plainFail struct{ slackx.Reader }

func (plainFail) UserInfo(context.Context, string) (slackx.User, error) {
	return slackx.User{}, errors.New("Post https://slack.com/api/users.info?token=xoxb-secret: dial tcp: refused")
}

func TestProfileHandleIsTheDisplayNameOnlyWhenItDiffersFromTheName(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {RealName: "Dina", DisplayName: "Dina"}, "U002": {Name: "dina_x"}}}
	got, _ := New(f).Profiles(context.Background(), []string{"U001", "U002"})
	if got["U001"].Handle != "" || got["U002"].Handle != "" || got["U002"].Name != "dina_x" {
		t.Errorf("%+v", got)
	}
}

func TestProfilesASlackThatAnswersTooLateIsATimeoutNotASilentAllClear(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"U001": {Name: "a", Deleted: true}}, delay: 300 * time.Millisecond}
	d := New(f)
	d.timeout = 30 * time.Millisecond
	got, code := d.Profiles(context.Background(), []string{"U001"})
	if code != "timeout" || len(got) != 0 {
		t.Errorf("%v %q", got, code)
	}
	// a real Slack code outranks it, and Names still ignores the code
	f2 := &fakeSlack{users: map[string]slackx.User{"U002": {Name: "b"}}, delay: 300 * time.Millisecond, fail: map[string]bool{"U003": true}}
	d2 := New(f2)
	d2.timeout = 30 * time.Millisecond
	if names := d2.Names(context.Background(), []string{"U002", "U003"}); len(names) != 0 {
		t.Errorf("%v", names)
	}
	time.Sleep(400 * time.Millisecond) // both lookups have landed: U002 as a profile, U003 as missing_scope
	if got, code := d2.Profiles(context.Background(), []string{"U002", "U003"}); got["U002"].Name != "b" || code != "missing_scope" {
		t.Errorf("%v %q", got, code)
	}
}

type panicSlack struct{ slackx.Reader }

func (panicSlack) UserInfo(context.Context, string) (slackx.User, error) { panic("boom") }

func TestAPanickingLookupIsThatLookupsFailureNotTheProcess(t *testing.T) {
	d := New(panicSlack{})
	if got, code := d.Profiles(context.Background(), []string{"U001"}); len(got) != 0 || code != "unavailable" {
		t.Errorf("%v %q", got, code)
	}
	if got, code := d.Profiles(context.Background(), []string{"U001"}); len(got) != 0 || code != "unavailable" { // the slot and the in-flight mark were given back
		t.Errorf("again: %v %q", got, code)
	}
}

// An account of the dashboard is "dashboard:<username>" in approved_by. It is no Slack id, and Slack must never
// be asked about it, whatever the username looks like.
func TestADashboardDeciderIsNeverLookedUpInSlack(t *testing.T) {
	f := &fakeSlack{users: map[string]slackx.User{"dashboard:alice": {RealName: "Not Alice"}, "UALICE": {RealName: "Alice"}}}
	d := New(f)
	ids := []string{"dashboard:alice", "dashboard:UALICE", "dashboard:U123ABC", "dashboard:", "UALICE"}
	got, code := d.Profiles(context.Background(), ids)
	if code != "" || len(got) != 1 || got["UALICE"].Name != "Alice" {
		t.Fatalf("profiles = %v, %q", got, code)
	}
	for id, n := range f.calls {
		if strings.HasPrefix(id, "dashboard:") {
			t.Errorf("Slack was asked about %q (%d times)", id, n)
		}
	}
	if n := d.Names(context.Background(), ids); len(n) != 1 || n["UALICE"] != "Alice" {
		t.Errorf("names = %v", n)
	}
}
