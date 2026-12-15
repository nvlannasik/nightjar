// Package gitops is the agent's GitOps client (agent/gitops/{sqs,types,preview,revert}.ts): one
// interface, two implementations chosen by GITOPS_MODE. worker sends SQS requests to the
// llm-worker, which holds the GitHub credentials; in-process runs internal/gitops here.
package gitops

import (
	"context"
	"fmt"
	"net/http"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	igitops "github.com/nvlannasik/nightjar/internal/gitops"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

// Client answers one GitOps request. A refusal is a Payload with OK=false; an error is a lost or
// failed request ("GitOps worker error: ...", a timeout), never retried here.
type Client interface {
	Do(ctx context.Context, req sqsgitops.Request) (sqsgitops.Payload, error)
}

// New picks the implementation by cfg.Mode. It is nil, nil when remediation is off. The
// dispatcher is the process's one (the caller shuts it down); worker mode requires it, in-process
// mode does not use it.
func New(cfg config.Gitops, d *sqsrpc.Dispatcher, env func(string) string, hc *http.Client) (Client, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.Mode != "in-process" {
		if d == nil { // a client without one panics on its first request: fail the start instead
			return nil, fmt.Errorf("GITOPS_MODE=worker needs the process's SQS dispatcher (SQS_RESPONSE_QUEUE_NAME)")
		}
		return NewSQS(d, cfg.RequestQueue, cfg.Timeout), nil
	}
	h, err := igitops.HandlerFromEnv(env, hc)
	if err != nil {
		return nil, err
	}
	if h == nil {
		return nil, fmt.Errorf("GITOPS_MODE=in-process needs GITOPS_REPO and GITHUB_TOKEN (or GITHUB_APP_ID and its key)")
	}
	return NewInProcess(h, cfg.Timeout), nil
}

// ChangeBody is a dry_run / open_pr request (GitOpsChangeBody).
type ChangeBody struct {
	HelmRelease sqsgitops.HelmRef
	Action      string
	Container   string
	Component   string
	Changes     []sqsgitops.Change
	PathPrefix  string
	Incident    *sqsgitops.Incident
}

func (b ChangeBody) request(op string) sqsgitops.Request {
	hr := b.HelmRelease
	return sqsgitops.Request{Op: op, HelmRelease: &hr, Action: b.Action, Container: b.Container, Component: b.Component,
		Changes: b.Changes, PathPrefix: b.PathPrefix, Incident: b.Incident}
}

// DryRun asks for the diff of a change without opening a PR.
func DryRun(ctx context.Context, c Client, b ChangeBody) (sqsgitops.Payload, error) {
	return c.Do(ctx, b.request(sqsgitops.OpDryRun))
}

// OpenPR commits the change on a branch and opens the PR.
func OpenPR(ctx context.Context, c Client, b ChangeBody) (sqsgitops.Payload, error) {
	return c.Do(ctx, b.request(sqsgitops.OpOpenPR))
}

// History lists the commits that touched a HelmRelease's files since an ISO time.
func History(ctx context.Context, c Client, hr sqsgitops.HelmRef, pathPrefix, since string) (sqsgitops.Payload, error) {
	return c.Do(ctx, sqsgitops.Request{Op: sqsgitops.OpHistory, HelmRelease: &hr, PathPrefix: pathPrefix, Since: since})
}

// RevertPR reverts sha for a HelmRelease; dryRun only returns the diff.
func RevertPR(ctx context.Context, c Client, hr sqsgitops.HelmRef, sha, pathPrefix string, dryRun bool, incident *sqsgitops.Incident) (sqsgitops.Payload, error) {
	return c.Do(ctx, sqsgitops.Request{Op: sqsgitops.OpRevertPR, HelmRelease: &hr, SHA: sha, PathPrefix: pathPrefix, DryRun: &dryRun, Incident: incident})
}

// Locate finds where each target's image and replicas live in Git (read-only, batched).
func Locate(ctx context.Context, c Client, targets []sqsgitops.Target, pathPrefix string) (sqsgitops.Payload, error) {
	return c.Do(ctx, sqsgitops.Request{Op: sqsgitops.OpLocate, Targets: targets, PathPrefix: pathPrefix})
}

// HistorySource adapts a Client to changes.GitHistory.
type HistorySource struct{ C Client }

func (h HistorySource) History(ctx context.Context, hr sqsgitops.HelmRef, pathPrefix, since string) (sqsgitops.Payload, error) {
	return History(ctx, h.C, hr, pathPrefix, since)
}

// LocateSource adapts a Client to onboarding.Locator.
type LocateSource struct{ C Client }

func (l LocateSource) Locate(ctx context.Context, targets []sqsgitops.Target, pathPrefix string) (sqsgitops.Payload, error) {
	return Locate(ctx, l.C, targets, pathPrefix)
}
