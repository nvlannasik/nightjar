package gitops

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// memTree is an in-memory Tree that records what it was asked.
type memTree struct {
	files map[string]string
	order []string // listing order = insertion order, like a repo tree walk
	head  string

	mu    sync.Mutex
	lists []string
	reads []string // "path@ref"
}

func newMemTree(files ...RepoFile) *memTree {
	m := &memTree{files: map[string]string{}, head: "abc1234"}
	for _, f := range files {
		m.files[f.Path] = f.Content
		m.order = append(m.order, f.Path)
	}
	return m
}

func (m *memTree) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lists = append(m.lists, prefix)
	var out []string
	for _, p := range m.order {
		if strings.HasPrefix(p, prefix) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (m *memTree) Read(_ context.Context, path, ref string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads = append(m.reads, path+"@"+ref)
	c, ok := m.files[path]
	if !ok {
		return "", errors.New("not found: " + path)
	}
	return c, nil
}

func (m *memTree) Head(context.Context) (string, error) { return m.head, nil }
