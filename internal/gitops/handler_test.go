package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// fakeRepo is a Repo over memTree: HEAD files from the tree, other refs from blobs ("ref|path").
type fakeRepo struct {
	*memTree
	blobs    map[string]string
	info     CommitInfo
	commits  map[string][]sqsgitops.Commit
	headGone bool
	// what OpenPR was asked
	branch, title, body string
	pushed              map[string]FileEdit
	prs                 int
	commitCalls         atomic.Int32
}

func (f *fakeRepo) ReadFile(_ context.Context, path, ref string) (string, string, error) {
	if ref == "" {
		c, ok := f.files[path]
		if f.headGone || !ok {
			return "", "", fmt.Errorf("%w: %s", ErrNotFound, path)
		}
		return c, "blob-HEAD@" + path, nil
	}
	c, ok := f.blobs[ref+"|"+path]
	if !ok {
		return "", "", fmt.Errorf("%w: %s@%s", ErrNotFound, path, ref)
	}
	return c, "blob-" + ref + "@" + path, nil
}

func (f *fakeRepo) CommitInfo(context.Context, string) (CommitInfo, error) { return f.info, nil }

// CommitsForPaths merges by sha like GitHub.CommitsForPaths does, newest first.
func (f *fakeRepo) CommitsForPaths(_ context.Context, paths []string, _ time.Time) ([]sqsgitops.Commit, error) {
	f.commitCalls.Add(1)
	var out []sqsgitops.Commit
	idx := map[string]int{}
	for _, p := range paths {
		for _, c := range f.commits[p] {
			if i, ok := idx[c.SHA]; ok {
				out[i].Paths = append(out[i].Paths, p)
				continue
			}
			idx[c.SHA] = len(out)
			c.Paths = []string{p}
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out, nil
}

func (f *fakeRepo) OpenPR(_ context.Context, branch, title, body string, files map[string]FileEdit) (string, error) {
	f.branch, f.title, f.body, f.pushed = branch, title, body, files
	f.prs++
	return "https://ghe.example/pr/42", nil
}

func newFake(files ...RepoFile) *fakeRepo {
	return &fakeRepo{memTree: newMemTree(files...), commits: map[string][]sqsgitops.Commit{}}
}

// The cases are inputs; ops_expected.json is what the TypeScript handler (runGitOps, runHistory,
// runRevert, runLocate over the same fake backend) returned and wrote. One accepted difference:
// base-add PRs insert lines, where the TS re-serialised the overlay and ended it with a newline;
// the generator trims that newline (and its `+` diff line) from the expected content, body and
// diff of the case marked addedFromBase.
type opsCase struct {
	Name     string                        `json:"name"`
	Files    []jsonFile                    `json:"files"`
	Blobs    map[string]string             `json:"blobs"`
	Info     CommitInfo                    `json:"info"`
	Commits  map[string][]sqsgitops.Commit `json:"commits"`
	Head     string                        `json:"head"`
	HeadGone bool                          `json:"headGone"`
	Req      json.RawMessage               `json:"req"`
}

type opsWant struct {
	Reply  *string `json:"reply"`
	Branch *string `json:"branch"`
	Puts   []struct {
		Path, Content, SHA, Branch, Message string
	} `json:"puts"`
	PR *struct{ Title, Branch, Body string } `json:"pr"`
}

func loadOps(t *testing.T) ([]opsCase, []opsWant) {
	t.Helper()
	var cases []opsCase
	var want []opsWant
	for file, into := range map[string]any{"testdata/ops_cases.json": &cases, "testdata/ops_expected.json": &want} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, into); err != nil {
			t.Fatal(err)
		}
	}
	return cases, want
}

func TestTSOpsGoldens(t *testing.T) {
	cases, wants := loadOps(t)
	for i, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			f := newFake(repoFiles(c.Files)...)
			f.blobs, f.info, f.commits, f.headGone = c.Blobs, c.Info, c.Commits, c.HeadGone
			if c.Head != "" {
				f.head = c.Head
			}
			req, _, err := ParseRequest(string(c.Req))
			if err != nil {
				t.Fatal(err)
			}
			reply := newHandler(f, "").Handle(context.Background(), req)
			if reply.Error != "" || reply.Response == nil {
				t.Fatalf("reply error %q", reply.Error)
			}
			got, _ := response.Marshal(reply.Response)
			if want := wants[i]; string(got) != *want.Reply {
				t.Fatalf("reply\n got %s\nwant %s", got, *want.Reply)
			}
			checkWrites(t, f, wants[i])
			if strings.HasPrefix(c.Name, "history ambiguous") && f.commitCalls.Load() != 0 {
				t.Fatalf("an ambiguous history read %d commit lists", f.commitCalls.Load())
			}
		})
	}
}

func checkWrites(t *testing.T, f *fakeRepo, want opsWant) {
	t.Helper()
	if want.PR == nil {
		if f.prs != 0 {
			t.Fatalf("a PR was opened: %s", f.title)
		}
		return
	}
	if f.branch != *want.Branch || f.branch != want.PR.Branch || f.title != want.PR.Title || f.body != want.PR.Body {
		t.Fatalf("PR got branch %q title %q body\n%s\nwant %+v", f.branch, f.title, f.body, want.PR)
	}
	if len(f.pushed) != len(want.Puts) {
		t.Fatalf("pushed %d files, want %d", len(f.pushed), len(want.Puts))
	}
	for _, p := range want.Puts {
		got, ok := f.pushed[p.Path]
		if !ok || got.Content != p.Content || got.SHA != p.SHA || p.Branch != f.branch || p.Message != f.title {
			t.Fatalf("file %s got %+v, want %+v", p.Path, got, p)
		}
	}
}

func TestHandleErrorsAreErrorReplies(t *testing.T) {
	h := newHandler(failingTree{newFake()}, "")
	r := h.Handle(context.Background(), mustParse(t, `{"requestId":"r1","op":"dry_run","helmRelease":{"name":"a","namespace":"b"},"action":"scale","changes":[{"field":"replicas","from":1,"to":2}]}`))
	if r.RequestID != "r1" || r.Response != nil || !strings.Contains(r.Error, "boom") {
		t.Fatalf("got %+v", r)
	}
	if r := h.Handle(context.Background(), sqsgitops.Request{RequestID: "r2", Op: "history"}); r.Error == "" || r.Response != nil {
		t.Fatalf("an invalid request must be an error reply, got %+v", r)
	}
}

type failingTree struct{ *fakeRepo }

func (failingTree) List(context.Context, string) ([]string, error) { return nil, errors.New("boom") }

func mustParse(t *testing.T, body string) sqsgitops.Request {
	t.Helper()
	req, _, err := ParseRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestRevertRefusesUnclean(t *testing.T) {
	cases, wants := loadOps(t)
	for i, c := range cases {
		if !strings.HasPrefix(c.Name, "revert changed after") {
			continue
		}
		var w struct{ Reason string }
		_ = json.Unmarshal([]byte(*wants[i].Reply), &w)
		f := newFake(repoFiles(c.Files)...)
		f.blobs, f.info, f.commits = c.Blobs, c.Info, c.Commits
		r := newHandler(f, "").Handle(context.Background(), mustParse(t, string(c.Req)))
		if r.Response.OK || r.Response.Reason != w.Reason || !strings.HasPrefix(w.Reason, "not a clean revert: ") {
			t.Fatalf("%s: got %+v, TS said %q", c.Name, r.Response, w.Reason)
		}
		if f.prs != 0 {
			t.Fatal("an unclean revert opened a PR")
		}
	}
}

func TestOpenPRKeepsTheBlobShaItRead(t *testing.T) {
	f := newFake(RepoFile{Path: "r.yaml", Content: "kind: HelmRelease\nmetadata:\n  name: a\nspec:\n  values:\n    replicaCount: 1"})
	req := mustParse(t, `{"requestId":"abcdefghij","op":"open_pr","helmRelease":{"name":"a","namespace":"b"},"action":"scale","changes":[{"field":"replicas","from":1,"to":3}]}`)
	r := newHandler(f, "").Handle(context.Background(), req)
	if !r.Response.OK || f.pushed["r.yaml"].SHA != "blob-HEAD@r.yaml" || f.branch != "remediation/a-abcdefgh" {
		t.Fatalf("got %+v branch %q pushed %+v", r.Response, f.branch, f.pushed)
	}
}

// A commit landing between the candidate read and the sha read must not be silently overwritten.
type movedRepo struct{ *fakeRepo }

func (m movedRepo) ReadFile(ctx context.Context, path, ref string) (string, string, error) {
	c, sha, err := m.fakeRepo.ReadFile(ctx, path, ref)
	return c + "# landed\n", sha, err
}

func TestOpenPRRefusesWhenTheFileChangedSinceItWasRead(t *testing.T) {
	f := newFake(RepoFile{Path: "r.yaml", Content: "kind: HelmRelease\nmetadata:\n  name: a\nspec:\n  values:\n    replicaCount: 1"})
	req := mustParse(t, `{"requestId":"abcdefghij","op":"open_pr","helmRelease":{"name":"a","namespace":"b"},"action":"scale","changes":[{"field":"replicas","from":1,"to":3}]}`)
	r := newHandler(movedRepo{f}, "").Handle(context.Background(), req)
	if r.Response == nil || r.Response.OK || !strings.Contains(r.Response.Reason, "changed since it was read") || f.prs != 0 {
		t.Fatalf("got %+v prs %d", r, f.prs)
	}
}
