package gitops

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// Repo is what the handler needs of the GitOps repository; *GitHub implements it.
type Repo interface {
	Tree
	ReadFile(ctx context.Context, path, ref string) (content, sha string, err error)
	CommitInfo(ctx context.Context, sha string) (CommitInfo, error)
	CommitsForPaths(ctx context.Context, paths []string, since time.Time) ([]sqsgitops.Commit, error)
	OpenPR(ctx context.Context, branch, title, body string, files map[string]FileEdit) (string, error)
}

var _ Repo = (*GitHub)(nil)

// Handler serves every GitOps op: the worker over SQS (private GitHub Enterprise) and the agent
// in-process (public GitHub) both call Handle.
type Handler struct {
	repo   Repo
	prefix string // GITOPS_PATH_PREFIX: what an empty request prefix lists (the repo applies it)
	now    func() time.Time

	mu   sync.Mutex
	memo map[string]*histEntry // history's shared file reads
}

// NewHandler builds the handler over gh; defaultPrefix is the repo's GITOPS_PATH_PREFIX.
func NewHandler(gh *GitHub, defaultPrefix string) *Handler {
	return newHandler(gh, defaultPrefix)
}

func newHandler(r Repo, prefix string) *Handler {
	return &Handler{repo: r, prefix: prefix, now: time.Now, memo: map[string]*histEntry{}}
}

// Handle runs one request. A business outcome (a diff, a PR, a refusal, a drift finding) is a
// Response; a failure to reach or read GitHub is an Error, never a half-built response.
func (h *Handler) Handle(ctx context.Context, req sqsgitops.Request) sqsgitops.Reply {
	p, err := h.dispatch(ctx, req)
	if err != nil {
		slog.Error("gitops op failed", "requestId", req.RequestID, "op", req.Op, "err", err)
		return sqsgitops.Reply{RequestID: req.RequestID, Error: err.Error()}
	}
	return sqsgitops.Reply{RequestID: req.RequestID, Response: &p}
}

func (h *Handler) dispatch(ctx context.Context, req sqsgitops.Request) (sqsgitops.Payload, error) {
	if err := validate(req); err != nil {
		return sqsgitops.Payload{}, err
	}
	switch req.Op {
	case sqsgitops.OpHistory:
		return h.history(ctx, req)
	case sqsgitops.OpRevertPR:
		return h.revert(ctx, req)
	case sqsgitops.OpLocate:
		return Locate(ctx, h.repo, req)
	}
	return h.edit(ctx, req)
}

func refusal(reason string) sqsgitops.Payload { return sqsgitops.Payload{Reason: reason} }

// edit is dry_run (the diff) and open_pr (branch, commit the one-file change, open the PR).
func (h *Handler) edit(ctx context.Context, req sqsgitops.Request) (sqsgitops.Payload, error) {
	spec := ChangeSpec{Action: req.Action, Container: req.Container, Component: req.Component, Changes: req.Changes}
	res, err := ResolveEdit(ctx, h.repo, *req.HelmRelease, spec, req.PathPrefix)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	if !res.OK {
		// a refusal is a normal outcome; which prefix it searched is the first question
		slog.Info("gitops refused", "op", req.Op, "requestId", req.RequestID, "prefix", cmpPrefix(req.PathPrefix, h.prefix), "reason", res.Reason)
		p := refusal(res.Reason)
		if d := res.Drift; d != nil { // a finding the agent acts on (reconcile), not a plain refusal
			slog.Warn("gitops DRIFT", "release", req.HelmRelease.Namespace+"/"+req.HelmRelease.Name, "key", d.ValuesKey, "git", d.GitValue, "cluster", d.ClusterValue, "path", d.Path)
			p.Drift = d
		}
		return p, nil
	}
	if req.Op == sqsgitops.OpDryRun {
		return sqsgitops.Payload{OK: true, Op: sqsgitops.OpDryRun, Path: res.Path, ValuesKey: res.ValuesKey, Before: res.Before, After: res.After, Diff: res.Diff}, nil
	}
	return h.openPR(ctx, req, res)
}

func cmpPrefix(req, def string) string {
	if req != "" {
		return req
	}
	return def
}

// openPR commits res's file and opens the PR. It reads the file once more for its blob sha and
// refuses when the content differs from what the edit was computed from (deliberately safer than
// the TS, which took the sha from a later read and so overwrote a commit landing in between).
// The sha goes to GitHub as read: a commit landing after this check is a 409.
func (h *Handler) openPR(ctx context.Context, req sqsgitops.Request, res EditResult) (sqsgitops.Payload, error) {
	content, sha, err := h.repo.ReadFile(ctx, res.Path, "")
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	if content != res.Original {
		return refusal(fmt.Sprintf("`%s` changed since it was read — re-run the request", res.Path)), nil
	}
	branch := fmt.Sprintf("remediation/%s-%s", slug(req.HelmRelease.Name), cutUTF16(req.RequestID, 8))
	slog.Info("gitops open_pr", "requestId", req.RequestID, "path", res.Path, "key", res.ValuesKey, "branch", branch)
	url, err := h.repo.OpenPR(ctx, branch, prTitle(req), prBody(req, res), map[string]FileEdit{res.Path: {Content: res.NewContent, SHA: sha}})
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	return sqsgitops.Payload{OK: true, Op: sqsgitops.OpOpenPR, Path: res.Path, PRURL: url}, nil
}
