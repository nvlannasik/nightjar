package people

import (
	"context"
	"errors"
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
}

func (f *fakeSlack) UserInfo(ctx context.Context, id string) (slackx.User, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[id]++
	hang, fail, u := f.hang, f.fail[id], f.users[id]
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return slackx.User{}, ctx.Err()
	}
	if fail {
		return slackx.User{}, errors.New("missing_scope")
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
	d.timeout = 50 * time.Millisecond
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
