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
	lookupTimeout = 3 * time.Second  // how long a request waits for names: a slow Slack must not slow a page
	lookupCap     = 10 * time.Second // how long one lookup may run, whoever is waiting for it
	maxLookups    = 4                // open at once, however many pages ask
	nameTTL       = time.Hour
	failureTTL    = 5 * time.Minute
)

var userID = regexp.MustCompile(`^[UW][A-Z0-9]{2,}$`)

// Directory looks names up in Slack and remembers them.
type Directory struct {
	r         slackx.Reader
	now       func() time.Time
	timeout   time.Duration
	lookupCap time.Duration
	slots     chan struct{}
	mu        sync.Mutex
	known     map[string]entry
	inflight  map[string]chan struct{} // closed when the id's lookup has stored its answer
}

type entry struct {
	name  string // "" for an id Slack has no name for
	until time.Time
}

// New returns a Directory; r nil has no names to give.
func New(r slackx.Reader) *Directory {
	return &Directory{r: r, now: time.Now, timeout: lookupTimeout, lookupCap: lookupCap, slots: make(chan struct{}, maxLookups),
		known: map[string]entry{}, inflight: map[string]chan struct{}{}}
}

// Names maps each id it could name to the real name, else the display name, else the handle; an unnamed id is
// absent, so the caller shows the id. It stops waiting after the timeout or when ctx ends and answers with what
// it has. A lookup does not stop with its caller: it runs on, one per id however many callers want it, and the
// next call finds its answer.
func (d *Directory) Names(ctx context.Context, ids []string) map[string]string {
	out := map[string]string{}
	if d.r == nil {
		return out
	}
	valid := map[string]bool{}
	for _, id := range ids {
		if userID.MatchString(id) {
			valid[id] = true
		}
	}
	var waits []<-chan struct{}
	for id := range valid {
		if ch := d.lookupOf(id); ch != nil {
			waits = append(waits, ch)
		}
	}
	wctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
wait:
	for _, ch := range waits {
		select {
		case <-ch:
		case <-wctx.Done():
			break wait
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for id := range valid {
		if e := d.known[id]; e.name != "" {
			out[id] = e.name
		}
	}
	return out
}

// lookupOf is nil for an id with a fresh answer, else the channel of the id's lookup, started if none runs.
func (d *Directory) lookupOf(id string) <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e, ok := d.known[id]; ok && d.now().Before(e.until) {
		return nil
	}
	if ch, ok := d.inflight[id]; ok {
		return ch
	}
	ch := make(chan struct{})
	d.inflight[id] = ch
	go d.lookup(id, ch)
	return ch
}

func (d *Directory) lookup(id string, done chan struct{}) {
	d.slots <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), d.lookupCap)
	u, err := d.r.UserInfo(ctx, id)
	cancel()
	<-d.slots
	d.mu.Lock()
	defer d.mu.Unlock()
	defer close(done)
	delete(d.inflight, id)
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
