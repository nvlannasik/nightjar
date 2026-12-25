// Package memory is the per-Slack-thread conversation store: history, the RCA-sent flag, the
// selected playbooks and the cluster / VM bindings. Valkey (24 h) when a cache.Client is given,
// otherwise in-process maps (the TS ConversationMemory, single-pod behaviour).
package memory

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

const (
	maxMessages = 50
	ttl         = 86400 * time.Second
	listLimit   = 100
)

// Key prefixes, the TS REDIS_KEYS: <prefix>:<threadId>.
const (
	keyConv    = "conv"
	keyRca     = "rca"
	keySkills  = "skills"
	keyCluster = "cluster"
	keyVm      = "vm"
	keyChannel = "channel"
)

// Keys is every prefix this package writes, in the TS REDIS_KEYS order.
var Keys = []cache.KeySpace{
	{Prefix: keyConv, Holds: "conversation history, per Slack thread"},
	{Prefix: keyRca, Holds: "whether an RCA has been sent, per thread"},
	{Prefix: keySkills, Holds: "playbook names selected for a thread"},
	{Prefix: keyCluster, Holds: "the cluster a thread is bound to (multi-cluster)"},
	{Prefix: keyVm, Holds: "the VM a thread is bound to (VM agent)"},
	{Prefix: keyChannel, Holds: "the Slack channel a thread lives in, for what asks from outside Slack"},
}

// ThreadSummary is the dashboard's /memory/threads row. TTLSeconds is nil in-process.
type ThreadSummary struct {
	ThreadID   string   `json:"threadId"`
	Messages   int      `json:"messages"`
	TTLSeconds *int64   `json:"ttlSeconds"`
	RcaSent    bool     `json:"rcaSent"`
	Skills     []string `json:"skills"`
}

// ThreadMemory is one thread's window as stored plus its flags.
type ThreadMemory struct {
	ThreadID   string        `json:"threadId"`
	Messages   []llm.Message `json:"messages"`
	TTLSeconds *int64        `json:"ttlSeconds"`
	RcaSent    bool          `json:"rcaSent"`
	Skills     []string      `json:"skills"`
}

// Conversation stores per-thread state. A nil cache means in-process maps, which (as in TS) are
// unbounded across threads: single-pod fallback only.
type Conversation struct {
	c cache.Client

	mu       sync.Mutex
	store    map[string][]llm.Message
	rca      map[string]bool
	skills   map[string][]string
	clusters map[string]string
	vms      map[string]string
	channels map[string]string
}

// New returns memory over c, or in-process when c is nil.
func New(c cache.Client) *Conversation {
	return &Conversation{c: c, store: map[string][]llm.Message{}, rca: map[string]bool{},
		skills: map[string][]string{}, clusters: map[string]string{}, vms: map[string]string{}, channels: map[string]string{}}
}

// InProcess reports that the threads live in this process, with no expiry, not in Valkey.
func (m *Conversation) InProcess() bool { return m.c == nil }

func key(prefix, thread string) string { return prefix + ":" + thread }

// Get returns the stored window. A corrupt cache entry is dropped (logged), not returned as an
// error: otherwise Append, which reads first, would wedge the thread behind a parse error.
func (m *Conversation) Get(ctx context.Context, thread string) ([]llm.Message, error) {
	if m.c == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		return append([]llm.Message(nil), m.store[thread]...), nil
	}
	raw, ok, err := m.c.Get(ctx, key(keyConv, thread))
	if err != nil || !ok {
		return nil, err
	}
	var out []llm.Message
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		slog.Error("corrupt conversation cache, starting fresh", "thread", thread, "bytes", len(raw), "err", err)
		return nil, nil
	}
	return out, nil
}

// Append adds a message and stores the trimmed window (issue pinned, pairs intact). It reads and
// writes in two steps with no lock across them, so callers must serialise appends per thread (as
// TS does; the thread lock / queue does it here): two concurrent appends to one thread lose one.
func (m *Conversation) Append(ctx context.Context, thread string, msg llm.Message) error {
	h, err := m.Get(ctx, thread)
	if err != nil {
		return err
	}
	trimmed := TrimToWindow(append(h, msg), maxMessages)
	if m.c == nil {
		m.mu.Lock()
		m.store[thread] = trimmed
		m.mu.Unlock()
		return nil
	}
	b, err := json.Marshal(trimmed)
	if err != nil {
		return err
	}
	return m.c.Set(ctx, key(keyConv, thread), string(b), ttl)
}

// setStr / getStr back the plain-string keys (rca, cluster, vm) on either store.
func (m *Conversation) setStr(ctx context.Context, prefix, thread, v string, mem map[string]string) error {
	if m.c == nil {
		m.mu.Lock()
		mem[thread] = v
		m.mu.Unlock()
		return nil
	}
	return m.c.Set(ctx, key(prefix, thread), v, ttl)
}

func (m *Conversation) getStr(ctx context.Context, prefix, thread string, mem map[string]string) (string, error) {
	if m.c == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		return mem[thread], nil
	}
	v, _, err := m.c.Get(ctx, key(prefix, thread))
	return v, err
}

// MarkRcaSent records that an RCA went out on this thread.
func (m *Conversation) MarkRcaSent(ctx context.Context, thread string) error {
	if m.c == nil {
		m.mu.Lock()
		m.rca[thread] = true
		m.mu.Unlock()
		return nil
	}
	return m.c.Set(ctx, key(keyRca, thread), "1", ttl)
}

// HasRca reports whether an RCA was sent on this thread.
func (m *Conversation) HasRca(ctx context.Context, thread string) (bool, error) {
	if m.c == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.rca[thread], nil
	}
	return m.c.Exists(ctx, key(keyRca, thread))
}

// GetCluster is the cluster this thread is bound to, "" when none.
func (m *Conversation) GetCluster(ctx context.Context, thread string) (string, error) {
	return m.getStr(ctx, keyCluster, thread, m.clusters)
}

// SetCluster binds the thread to a cluster.
func (m *Conversation) SetCluster(ctx context.Context, thread, cluster string) error {
	return m.setStr(ctx, keyCluster, thread, cluster, m.clusters)
}

// GetVm is the VM host this thread is bound to; "" is none (an empty value is an unbinding).
func (m *Conversation) GetVm(ctx context.Context, thread string) (string, error) {
	return m.getStr(ctx, keyVm, thread, m.vms)
}

// SetVm binds the thread to a VM host.
func (m *Conversation) SetVm(ctx context.Context, thread, host string) error {
	return m.setStr(ctx, keyVm, thread, host, m.vms)
}

// GetChannel is the Slack channel this thread lives in, "" when none was noted. A mention notes it; an
// incident's row says it too, and that one is read first by whoever needs it.
func (m *Conversation) GetChannel(ctx context.Context, thread string) (string, error) {
	return m.getStr(ctx, keyChannel, thread, m.channels)
}

// SetChannel notes the thread's channel, beside its other values and for as long as they live.
func (m *Conversation) SetChannel(ctx context.Context, thread, channel string) error {
	return m.setStr(ctx, keyChannel, thread, channel, m.channels)
}

// GetSkills returns the playbook names selected for the thread. A corrupt or wrongly-shaped
// entry costs the playbooks, never the thread; non-strings in the array are dropped.
func (m *Conversation) GetSkills(ctx context.Context, thread string) ([]string, error) {
	if m.c == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		return append([]string{}, m.skills[thread]...), nil
	}
	raw, ok, err := m.c.Get(ctx, key(keySkills, thread))
	if err != nil || !ok {
		return []string{}, err
	}
	var items []any
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		slog.Warn("corrupt skills cache, reselecting from scratch", "thread", thread, "err", err)
		return []string{}, nil
	}
	out := []string{}
	for _, it := range items {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// SetSkills stores the playbook names (names, not bodies: the registry owns the text).
func (m *Conversation) SetSkills(ctx context.Context, thread string, names []string) error {
	if m.c == nil {
		m.mu.Lock()
		m.skills[thread] = append([]string{}, names...)
		m.mu.Unlock()
		return nil
	}
	b, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return m.c.Set(ctx, key(keySkills, thread), string(b), ttl)
}

// Clear drops everything held for the thread.
func (m *Conversation) Clear(ctx context.Context, thread string) error {
	if m.c == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.store, thread)
		delete(m.rca, thread)
		delete(m.skills, thread)
		delete(m.clusters, thread)
		delete(m.vms, thread)
		delete(m.channels, thread)
		return nil
	}
	_, err := m.c.Del(ctx, key(keyConv, thread), key(keyRca, thread), key(keySkills, thread),
		key(keyCluster, thread), key(keyVm, thread), key(keyChannel, thread))
	return err
}

// threadIDs lists every thread holding a conversation: SCAN (never KEYS) in Valkey, the map in-process.
// Every one, not the first few: the caller must sort before it cuts, or the newest can be the ones left out.
func (m *Conversation) threadIDs(ctx context.Context) ([]string, error) {
	ids := []string{}
	if m.c == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		for id := range m.store {
			ids = append(ids, id)
		}
		return ids, nil
	}
	prefix := keyConv + ":"
	var cur uint64
	for {
		next, keys, err := m.c.Scan(ctx, cur, prefix+"*", 200)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			ids = append(ids, strings.TrimPrefix(k, prefix))
		}
		if cur = next; cur == 0 {
			return ids, nil
		}
	}
}

// List returns the newest `limit` threads that still hold a conversation, newest first (a thread id is a
// Slack ts). limit <= 0 means the default of 100. The ids are sorted and cut before any thread is read.
func (m *Conversation) List(ctx context.Context, limit int) ([]ThreadSummary, error) {
	if limit <= 0 {
		limit = listLimit
	}
	ids, err := m.threadIDs(ctx)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(ids, func(i, j int) bool { return tsNum(ids[i]) > tsNum(ids[j]) })
	out := []ThreadSummary{}
	for _, id := range ids {
		if len(out) == limit {
			break
		}
		n, err := m.countMessages(ctx, id)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		ttl, rca, skills, err := m.flags(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, ThreadSummary{id, n, ttl, rca, skills})
	}
	return out, nil
}

// countMessages is len(Get) without decoding the blocks: a stored window can be hundreds of kilobytes.
// A corrupt entry reads as none, as Get does.
func (m *Conversation) countMessages(ctx context.Context, thread string) (int, error) {
	if m.c == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.store[thread]), nil
	}
	raw, ok, err := m.c.Get(ctx, key(keyConv, thread))
	if err != nil || !ok {
		return 0, err
	}
	var items []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		slog.Error("corrupt conversation cache, starting fresh", "thread", thread, "bytes", len(raw), "err", err)
		return 0, nil
	}
	return len(items), nil
}

// flags is what a thread holds beside its window: how long Valkey keeps it, the RCA flag and the skills.
func (m *Conversation) flags(ctx context.Context, thread string) (ttl *int64, rca bool, skills []string, err error) {
	if m.c != nil {
		n, err := m.c.TTL(ctx, key(keyConv, thread))
		if err != nil {
			return nil, false, nil, err
		}
		if n >= 0 {
			ttl = &n
		}
	}
	if rca, err = m.HasRca(ctx, thread); err != nil {
		return nil, false, nil, err
	}
	skills, err = m.GetSkills(ctx, thread)
	return ttl, rca, skills, err
}

func tsNum(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// Inspect returns one thread's window plus flags; nil when nothing is held (never stored, expired).
func (m *Conversation) Inspect(ctx context.Context, thread string) (*ThreadMemory, error) {
	msgs, err := m.Get(ctx, thread)
	if err != nil || len(msgs) == 0 {
		return nil, err
	}
	t := &ThreadMemory{ThreadID: thread, Messages: msgs}
	if t.TTLSeconds, t.RcaSent, t.Skills, err = m.flags(ctx, thread); err != nil {
		return nil, err
	}
	return t, nil
}
