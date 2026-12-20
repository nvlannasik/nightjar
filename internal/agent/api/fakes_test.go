package api

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/users"
)

// fakeUsers is the users table in memory; ByUsername and ByID return the hash, as the real store does.
type fakeUsers struct {
	UserStore
	mu       sync.Mutex
	nextID   int64
	byID     map[int64]*users.User
	err      error
	deadline time.Time // of the last ByUsername call
}

func newFakeUsers() *fakeUsers { return &fakeUsers{byID: map[int64]*users.User{}} }

func (f *fakeUsers) add(name, role, hash string) users.User {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	u := &users.User{ID: f.nextID, Username: name, DisplayName: name, Role: role, PasswordHash: hash, CreatedAt: time.Unix(1, 0)}
	f.byID[u.ID] = u
	return *u
}

func (f *fakeUsers) find(match func(*users.User) bool) (users.User, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return users.User{}, false, f.err
	}
	for _, u := range f.byID {
		if match(u) {
			return *u, true, nil
		}
	}
	return users.User{}, false, nil
}

func (f *fakeUsers) ByUsername(ctx context.Context, n string) (users.User, bool, error) {
	f.mu.Lock()
	f.deadline, _ = ctx.Deadline()
	f.mu.Unlock()
	return f.find(func(u *users.User) bool { return u.Username == n })
}

func (f *fakeUsers) ByID(_ context.Context, id int64) (users.User, bool, error) {
	return f.find(func(u *users.User) bool { return u.ID == id })
}

func (f *fakeUsers) SetPassword(_ context.Context, id int64, h string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byID[id].PasswordHash = h
	return nil
}

func (f *fakeUsers) TouchLogin(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := time.Unix(2, 0)
	f.byID[id].LastLoginAt = &t
	return nil
}

func (f *fakeUsers) disable(id int64) { f.mu.Lock(); f.byID[id].Disabled = true; f.mu.Unlock() }

type fakeSess struct {
	token, csrf string
	userID      int64
	created     time.Time
	lastSeen    time.Time
	ua, ip      string
}

// fakeSessions keeps the real Lookup rules: 7 d absolute, 12 h idle, disabled user refused, no hash returned.
type fakeSessions struct {
	mu     sync.Mutex
	users  *fakeUsers
	rows   map[string]*fakeSess
	n      int
	err    error
	lastUA string
	lastIP string
}

func newFakeSessions(u *fakeUsers) *fakeSessions {
	return &fakeSessions{users: u, rows: map[string]*fakeSess{}}
}

func (f *fakeSessions) Create(_ context.Context, uid int64, ua, ip string, now time.Time) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", "", f.err
	}
	f.n++
	s := &fakeSess{token: "tok" + strconv.Itoa(f.n), csrf: "csrf" + strconv.Itoa(f.n), userID: uid, created: now, lastSeen: now, ua: ua, ip: ip}
	f.rows[s.token] = s
	f.lastUA, f.lastIP = ua, ip
	return s.token, s.csrf, nil
}

func (f *fakeSessions) Lookup(ctx context.Context, token string, now time.Time) (users.Session, users.User, bool, error) {
	f.mu.Lock()
	s, ok := f.rows[token]
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return users.Session{}, users.User{}, false, err
	}
	if !ok {
		return users.Session{}, users.User{}, false, nil
	}
	u, _, _ := f.users.ByID(ctx, s.userID)
	if u.Disabled || now.Sub(s.created) >= 7*24*time.Hour || now.Sub(s.lastSeen) > 12*time.Hour {
		return users.Session{}, users.User{}, false, nil
	}
	u.PasswordHash = ""
	return users.Session{UserID: u.ID, CSRF: s.csrf, CreatedAt: s.created}, u, true, nil
}

func (f *fakeSessions) Delete(_ context.Context, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, token)
	return nil
}

func (f *fakeSessions) DeleteForUser(_ context.Context, uid int64) error {
	return f.DeleteOthers(context.Background(), uid, "")
}

func (f *fakeSessions) DeleteOthers(_ context.Context, uid int64, keep string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, s := range f.rows {
		if s.userID == uid && k != keep {
			delete(f.rows, k)
		}
	}
	return nil
}

func (f *fakeSessions) Prune(context.Context, time.Time) (int64, error) { return 0, nil }

func (f *fakeSessions) has(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.rows[token]
	return ok
}

// fakeThrottle keeps the real rules: 1,2,4..60 s per username, 20 failures per 10 min per address.
type fakeThrottle struct {
	mu        sync.Mutex
	userFails map[string]int
	userLast  map[string]time.Time
	ipFails   map[string]int
	ipStart   map[string]time.Time
	err       error
	fails     int // calls to Fail
}

func newFakeThrottle() *fakeThrottle {
	return &fakeThrottle{userFails: map[string]int{}, userLast: map[string]time.Time{}, ipFails: map[string]int{}, ipStart: map[string]time.Time{}}
}

func (f *fakeThrottle) Wait(_ context.Context, name, ip string, now time.Time) (time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	var wait time.Duration
	if n := f.userFails[name]; n > 0 {
		wait = min(time.Second<<(n-1), time.Minute) - now.Sub(f.userLast[name])
	}
	if ip != "" && f.ipFails[ip] >= 20 {
		wait = max(wait, 10*time.Minute-now.Sub(f.ipStart[ip]))
	}
	return max(wait, 0), nil
}

func (f *fakeThrottle) Fail(_ context.Context, name, ip string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.fails++
	f.userFails[name]++
	f.userLast[name] = now
	if ip != "" {
		if f.ipFails[ip] == 0 {
			f.ipStart[ip] = now
		}
		f.ipFails[ip]++
	}
	return nil
}

func (f *fakeThrottle) Succeed(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.userFails, name)
	return nil
}

func (f *fakeThrottle) Prune(context.Context, time.Time) (int64, error) { return 0, nil }

var errBoom = errors.New("boom")
