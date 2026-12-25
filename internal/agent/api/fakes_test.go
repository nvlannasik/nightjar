package api

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/users"
)

// fakeUsers is the users table in memory; ByUsername and ByID return the hash, as the real store does.
type fakeUsers struct {
	UserStore
	mu        sync.Mutex
	nextID    int64
	byID      map[int64]*users.User
	err       error
	deadline  time.Time // of the last ByUsername call
	listed    time.Time // of the last List call
	createdBy *int64    // of the last Create
	sess      *fakeSessions
	adminsErr error // what ActiveAdmins answers instead of a count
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

func (f *fakeUsers) SetPasswordAndRevoke(ctx context.Context, id int64, h, keep string) error {
	f.sess.deleteOthers(id, keep)
	return f.SetPassword(ctx, id, h)
}

func (f *fakeUsers) TouchLogin(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := time.Unix(2, 0)
	f.byID[id].LastLoginAt = &t
	return nil
}

func (f *fakeUsers) ActiveAdmins(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.adminsErr != nil {
		return 0, f.adminsErr
	}
	return f.activeAdmins(0), nil
}

// activeAdmins counts enabled admins other than skip.
func (f *fakeUsers) activeAdmins(skip int64) (n int) {
	for _, u := range f.byID {
		if u.Role == "admin" && !u.Disabled && u.ID != skip {
			n++
		}
	}
	return n
}

func (f *fakeUsers) Create(_ context.Context, nu users.NewUser) (users.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.byID {
		if u.Username == nu.Username {
			return users.User{}, users.ErrUsernameTaken
		}
		if nu.Email != "" && strings.EqualFold(u.Email, nu.Email) {
			return users.User{}, users.ErrEmailTaken
		}
	}
	f.nextID++
	u := &users.User{ID: f.nextID, Username: nu.Username, Email: strings.ToLower(nu.Email), DisplayName: nu.DisplayName,
		Role: nu.Role, PasswordHash: nu.PasswordHash, CreatedAt: time.Unix(1, 0)}
	f.byID[u.ID] = u
	f.createdBy = nu.CreatedBy
	return *u, nil
}

func (f *fakeUsers) List(ctx context.Context) ([]users.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed, _ = ctx.Deadline()
	var out []users.User
	for id := int64(1); id <= f.nextID; id++ {
		if u, ok := f.byID[id]; ok {
			out = append(out, *u)
		}
	}
	return out, f.err
}

// Update keeps the store's rules: the last active admin cannot be demoted or disabled.
func (f *fakeUsers) Update(_ context.Context, id int64, p users.Patch) (users.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byID[id]
	if !ok {
		return users.User{}, users.ErrNotFound
	}
	risky := (p.Role != nil && *p.Role != "admin") || (p.Disabled != nil && *p.Disabled)
	if risky && u.Role == "admin" && !u.Disabled && f.activeAdmins(id) == 0 {
		return users.User{}, users.ErrLastAdmin
	}
	if p.Email != nil && *p.Email != "" {
		for _, o := range f.byID {
			if o.ID != id && strings.EqualFold(o.Email, *p.Email) {
				return users.User{}, users.ErrEmailTaken
			}
		}
	}
	if p.DisplayName != nil {
		u.DisplayName = *p.DisplayName
	}
	if p.Email != nil {
		u.Email = strings.ToLower(*p.Email)
	}
	if p.Role != nil {
		u.Role = *p.Role
	}
	if p.Disabled != nil {
		u.Disabled = *p.Disabled
	}
	return *u, nil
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
	u.sess = &fakeSessions{users: u, rows: map[string]*fakeSess{}}
	return u.sess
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
	err := cmp.Or(f.err, ctx.Err()) // like the real store on an ended context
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
	f.deleteOthers(uid, "")
	return nil
}

func (f *fakeSessions) deleteOthers(uid int64, keep string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, s := range f.rows {
		if s.userID == uid && k != keep {
			delete(f.rows, k)
		}
	}
}

func (f *fakeSessions) Prune(context.Context, time.Time) (int64, error) { return 0, nil }

func (f *fakeSessions) has(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.rows[token]
	return ok
}

// panicThrottle panics in Wait.
type panicThrottle struct{ Throttle }

func (panicThrottle) Wait(context.Context, string, string, time.Time) (time.Duration, error) {
	panic("wait")
}

// fakeThrottle keeps the real rules: 1,2,4..60 s per address and username, 20 failures per 10 min per address.
type fakeThrottle struct {
	mu        sync.Mutex
	userFails map[string]int // by users.BackoffKey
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
	if n := f.userFails[users.BackoffKey(name, ip)]; n > 0 {
		wait = min(time.Second<<(n-1), time.Minute) - now.Sub(f.userLast[users.BackoffKey(name, ip)])
	}
	if ip != "" && f.ipFails[ip] >= 20 {
		wait = max(wait, 10*time.Minute-now.Sub(f.ipStart[ip]))
	}
	return max(wait, 0), nil
}

func (f *fakeThrottle) Fail(ctx context.Context, name, ip string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := cmp.Or(f.err, ctx.Err()); err != nil { // like the real store on an ended context
		return err
	}
	f.fails++
	f.userFails[users.BackoffKey(name, ip)]++
	f.userLast[users.BackoffKey(name, ip)] = now
	if ip != "" {
		if f.ipFails[ip] == 0 {
			f.ipStart[ip] = now
		}
		f.ipFails[ip]++
	}
	return nil
}

func (f *fakeThrottle) Succeed(_ context.Context, name, ip string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.userFails, users.BackoffKey(name, ip))
	return nil
}

func (f *fakeThrottle) Prune(context.Context, time.Time) (int64, error) { return 0, nil }

var errBoom = errors.New("boom")

// fakeIncidents answers the dashboard's reads from fields the test sets.
type fakeIncidents struct {
	mu      sync.Mutex
	page    incidents.Page
	open    int
	err     error
	gotF    incidents.Filter
	loads   int // CountOpen calls
	loadErr error

	detail *incidents.Detail // nil: no such incident
	kids   []incidents.Child
	fb     []incidents.FeedbackRow
	failAt string // the method that fails: Detail, Children, FeedbackOf, MemoryKeys, MemoryKey or ThreadIncidents

	keyPage    incidents.KeyPage
	keyDetail  incidents.KeyDetail
	keyF       incidents.KeyFilter
	keyAsked   int // MemoryKey calls
	gotKey     string
	gotNs      *string
	byThread   map[string]incidents.ThreadIncident
	threadsAsk [][]string        // each ThreadIncidents call's argument
	channels   map[string]string // thread -> channel, for ThreadChannel
	fbAsk      []int64           // each FeedbackOf call's incident
	cands      []incidents.ReplayCandidate
	candDays   int
}

func (f *fakeIncidents) ReplayCandidates(_ context.Context, days int) ([]incidents.ReplayCandidate, error) {
	f.candDays = days
	return f.cands, f.fails("ReplayCandidates")
}

func (f *fakeIncidents) MemoryKeys(_ context.Context, fl incidents.KeyFilter) (incidents.KeyPage, error) {
	f.keyF = fl
	return f.keyPage, f.fails("MemoryKeys")
}

func (f *fakeIncidents) MemoryKey(_ context.Context, name string, ns *string) (incidents.KeyDetail, error) {
	f.keyAsked++
	f.gotKey, f.gotNs = name, ns
	return f.keyDetail, f.fails("MemoryKey")
}

func (f *fakeIncidents) ThreadIncidents(_ context.Context, ts []string) (map[string]incidents.ThreadIncident, error) {
	f.threadsAsk = append(f.threadsAsk, ts)
	return f.byThread, f.fails("ThreadIncidents")
}

func (f *fakeIncidents) ThreadChannel(_ context.Context, ts string) (string, error) {
	return f.channels[ts], f.fails("ThreadChannel")
}

func (f *fakeIncidents) fails(m string) error {
	if f.failAt == m {
		return errBoom
	}
	return nil
}

func (f *fakeIncidents) Detail(context.Context, int64) (*incidents.Detail, error) {
	return f.detail, f.fails("Detail")
}

func (f *fakeIncidents) Children(context.Context, int64) ([]incidents.Child, error) {
	return f.kids, f.fails("Children")
}

func (f *fakeIncidents) FeedbackOf(_ context.Context, id int64) ([]incidents.FeedbackRow, error) {
	f.fbAsk = append(f.fbAsk, id)
	return f.fb, f.fails("FeedbackOf")
}

func (f *fakeIncidents) List(_ context.Context, fl incidents.Filter) (incidents.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gotF = fl
	return f.page, f.err
}

func (f *fakeIncidents) CountOpen(context.Context) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads++
	return f.open, false, f.loadErr
}
