// Package people turns Slack user ids into names for the dashboard. 4d's People page extends it.
package people

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

const (
	lookupTimeout = 3 * time.Second // a missing scope or a slow Slack must not slow a page
	nameTTL       = time.Hour
	failureTTL    = 5 * time.Minute
)

var userID = regexp.MustCompile(`^[UW][A-Z0-9]{2,}$`)

// Directory looks names up in Slack and remembers them.
type Directory struct {
	r       slackx.Reader
	now     func() time.Time
	timeout time.Duration
	mu      sync.Mutex
	known   map[string]entry
}

type entry struct {
	name  string // "" for an id Slack has no name for
	until time.Time
}

// New returns a Directory; r nil has no names to give.
func New(r slackx.Reader) *Directory {
	return &Directory{r: r, now: time.Now, timeout: lookupTimeout, known: map[string]entry{}}
}

// Names maps each id it could name to the real name, else the display name, else the handle; an unnamed id is
// absent, so the caller shows the id. Within the timeout it answers with what it has: a lookup still running
// then is kept for the next call.
func (d *Directory) Names(ctx context.Context, ids []string) map[string]string {
	out := map[string]string{}
	if d.r == nil {
		return out
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = userID.MatchString(id)
	}
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	var wg sync.WaitGroup
	for id, ok := range want {
		if ok && !d.fresh(id) {
			wg.Add(1)
			go func() { defer wg.Done(); d.lookup(ctx, id) }()
		}
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, ok := range want {
		if e, found := d.known[id]; ok && found && e.name != "" {
			out[id] = e.name
		}
	}
	return out
}

func (d *Directory) fresh(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.known[id]
	return ok && d.now().Before(e.until)
}

func (d *Directory) lookup(ctx context.Context, id string) {
	u, err := d.r.UserInfo(ctx, id)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil { // keep a name already known; ask again in 5 min
		d.known[id] = entry{name: d.known[id].name, until: d.now().Add(failureTTL)}
		return
	}
	e := entry{until: d.now().Add(nameTTL)}
	for _, n := range []string{u.RealName, u.DisplayName, u.Name} {
		if n = strings.TrimSpace(n); n != "" {
			e.name = n
			break
		}
	}
	d.known[id] = e
}
