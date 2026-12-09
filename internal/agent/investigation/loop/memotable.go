package loop

import (
	"context"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
)

// memoEntry is one tool call, in flight or settled. TS held the Promise: two identical calls in the
// same parallel round collapse onto one request because the second finds the first's entry.
type memoEntry struct {
	done   chan struct{}
	text   string
	err    error
	window []float64
}

func newMemoEntry(window []float64) *memoEntry {
	return &memoEntry{done: make(chan struct{}), window: window}
}

func (e *memoEntry) settle(text string, err error) {
	e.text, e.err = text, err
	close(e.done)
}

// wait blocks for the call, or for ctx: MemoResult has no ctx, so a cancelled run must not hang on a
// call that never settles.
func (e *memoEntry) wait(ctx context.Context) (string, error) {
	select {
	case <-e.done:
		return e.text, e.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// memoTable is threadId -> (tool call key -> entry). One map per INVESTIGATION, not per thread: a
// later turn must be free to re-fetch, because the cluster moved on. Owned by the runner and guarded
// by one mutex: delegates run in parallel, each under its own thread id, and a lead's tool round runs
// its calls in parallel against its own map.
type memoTable struct {
	mu    sync.Mutex
	order []string
	m     map[string]map[string]*memoEntry
}

func newMemoTable() *memoTable { return &memoTable{m: map[string]map[string]*memoEntry{}} }

// reset starts a fresh memo for the thread and evicts the oldest past MaxTrackedThreads: a thread that
// never comes back would otherwise hold its results for the life of the process.
func (t *memoTable) reset(thread string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.m[thread]; ok {
		t.removeOrder(thread)
	}
	t.m[thread] = map[string]*memoEntry{}
	t.order = append(t.order, thread)
	for len(t.m) > skills.MaxTrackedThreads {
		delete(t.m, t.order[0])
		t.order = t.order[1:]
	}
}

func (t *memoTable) removeOrder(thread string) {
	for i, id := range t.order {
		if id == thread {
			t.order = append(t.order[:i], t.order[i+1:]...)
			return
		}
	}
}

// claim is the lookup and the install as ONE step. It returns the thread's entry for key when that
// already holds what `asked` wants (owner false: wait for it), else a new entry installed in its place
// (owner true: run the call and settle it). TS got the atomicity from one event-loop turn; two
// identical calls in the same parallel round collapse onto one request only if the second cannot look
// before the first has installed. With no memo for the thread (evicted) nothing is installed.
func (t *memoTable) claim(thread, key string, asked []float64) (e *memoEntry, owner bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := t.m[thread]
	if cur := m[key]; cur != nil && MemoCovers(cur.window, asked) {
		return cur, false
	}
	e = newMemoEntry(asked)
	if m != nil {
		m[key] = e
	}
	return e, true
}

// delIf drops key if e is still its entry: a failed call must not pin a transient error for the rest
// of the investigation, and must not drop a newer call's entry either.
func (t *memoTable) delIf(thread, key string, e *memoEntry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m[thread][key] == e {
		delete(t.m[thread], key)
	}
}

// drop forgets the thread's memo (a delegate's, once its findings are back).
func (t *memoTable) drop(thread string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, thread)
	t.removeOrder(thread)
}

// Settled is the thread's finished calls as MemoSawLogLines reads them. In-flight entries are left
// out, so it never blocks.
func (t *memoTable) Settled(thread string) map[string]MemoResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]MemoResult{}
	for k, e := range t.m[thread] {
		select {
		case <-e.done:
			out[k] = MemoValue{Text: e.text, Err: e.err}
		default:
		}
	}
	return out
}
