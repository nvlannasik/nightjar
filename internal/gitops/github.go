package gitops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/go-github/v90/github"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// ErrNotFound is returned (wrapped) when a file or commit does not exist at the ref.
var ErrNotFound = errors.New("not found")

const defaultAPIURL = "https://api.github.com"

// GitHubConfig configures the client. A PAT (Token) takes precedence over the App credentials.
type GitHubConfig struct {
	APIURL         string // https://api.github.com (default) or https://<ghe-host>/api/v3
	Token          string
	AppID          string
	InstallationID string
	PrivateKey     string // PEM, already read from GITHUB_APP_PRIVATE_KEY_FILE when set
	Repo           string // owner/repo
	Branch         string // default "main"
	PathPrefix     string // what List("") means (GITOPS_PATH_PREFIX)
}

// GitHub implements Tree and the write calls of the PR flow over the GitHub REST API.
type GitHub struct {
	c           *github.Client
	app         *appAuth
	owner, repo string
	branch      string
	prefix      string
}

var _ Tree = (*GitHub)(nil)

var yamlFile = regexp.MustCompile(`\.ya?ml$`)

// authTransport sets the bearer per request (a PAT, or the cached installation token) and logs
// method, path and status at debug level — never a header.
type authTransport struct {
	base   http.RoundTripper
	bearer func(context.Context) (string, error)
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tok, err := t.bearer(req.Context())
	if err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+tok)
	start := time.Now()
	res, err := t.base.RoundTrip(req)
	if err == nil {
		slog.Debug("github", "method", req.Method, "path", req.URL.Path, "status", res.StatusCode, "ms", time.Since(start).Milliseconds())
	}
	return res, err
}

// NewGitHub builds the client. hc supplies the transport (wrap it with telemetry.Transport); nil
// means a default client with a 30 s timeout.
func NewGitHub(cfg GitHubConfig, hc *http.Client) (*GitHub, error) {
	owner, repo, ok := strings.Cut(cfg.Repo, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return nil, errors.New("GITOPS_REPO must be owner/repo")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	apiURL := strings.TrimRight(cfg.APIURL, "/")
	if apiURL == "" {
		apiURL = defaultAPIURL
	}
	g := &GitHub{owner: owner, repo: repo, branch: cfg.Branch, prefix: cfg.PathPrefix}
	if g.branch == "" {
		g.branch = "main"
	}
	bearer := func(context.Context) (string, error) { return cfg.Token, nil }
	switch {
	case cfg.Token != "":
	case cfg.AppID != "" && cfg.InstallationID != "" && cfg.PrivateKey != "":
		key, err := parseKey(cfg.PrivateKey)
		if err != nil {
			return nil, err
		}
		g.app = &appAuth{appID: cfg.AppID, installationID: cfg.InstallationID, key: key, hc: hc}
		bearer = g.app.bearer
	default:
		return nil, errors.New("GitHub auth needs GITHUB_TOKEN, or GITHUB_APP_ID + GITHUB_APP_INSTALLATION_ID + a private key")
	}
	base := hc.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	authed := *hc
	authed.Transport = &authTransport{base: base, bearer: bearer}
	opts := []github.ClientOptionsFunc{github.WithHTTPClient(&authed)}
	if apiURL != defaultAPIURL {
		opts = append(opts, github.WithEnterpriseURLs(apiURL, apiURL))
	}
	c, err := github.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("github client: %w", err)
	}
	g.c = c
	if g.app != nil {
		g.app.baseURL = strings.TrimRight(c.BaseURL(), "/") // go-github adds /api/v3 for GHE
	}
	return g, nil
}

// tokenError is an already-sanitised App token-exchange failure; wrap passes its text through.
type tokenError string

func (e tokenError) Error() string { return string(e) }

// wrap names the operation; a 404 also matches ErrNotFound. The text is built from method, path,
// status and GitHub's own message: go-github's and net/http's errors print the full URL (the
// GitHub Enterprise host), and this text travels to the agent and on to Slack.
func wrap(op string, resp *github.Response, err error) error {
	if err == nil {
		return nil
	}
	var rl *github.RateLimitError
	if errors.As(err, &rl) {
		return fmt.Errorf("github %s failed: %d (rate limit exhausted, resets at %s)", op, resp.StatusCode, rl.Rate.Reset.UTC().Format(time.RFC3339))
	}
	var er *github.ErrorResponse
	if errors.As(err, &er) && er.Response != nil {
		msg := fmt.Sprintf("github %s failed: %s %s: %d %s", op, er.Response.Request.Method, er.Response.Request.URL.Path, er.Response.StatusCode, er.Message)
		if er.Response.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%s: %w", msg, ErrNotFound)
		}
		return errors.New(msg)
	}
	var te tokenError
	switch {
	case errors.As(err, &te):
		return fmt.Errorf("github %s: %w", op, te)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("github %s: %w", op, ctxErr(err))
	}
	slog.Debug("github transport error", "op", op, "error", err.Error())
	return fmt.Errorf("github %s: connection error", op)
}

func ctxErr(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return context.Canceled
}

// List returns the YAML files under prefix ("" = the configured prefix) on the branch.
func (g *GitHub) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == "" {
		prefix = g.prefix
	}
	tree, resp, err := g.c.Git.GetTree(ctx, g.owner, g.repo, url.PathEscape(g.branch), true)
	if err := wrap("get tree", resp, err); err != nil {
		return nil, err
	}
	// GitHub truncates a recursive tree silently; a "not found" built on it would be wrong.
	if tree.GetTruncated() {
		return nil, fmt.Errorf("GitHub returned a TRUNCATED tree for %s/%s@%s: the file list is incomplete, so a \"not found\" result would be wrong; narrow the search with GITOPS_PATH_PREFIX (currently %q)",
			g.owner, g.repo, g.branch, prefix)
	}
	files := []string{}
	for _, e := range tree.Entries {
		if e.GetType() == "blob" && yamlFile.MatchString(e.GetPath()) && strings.HasPrefix(e.GetPath(), prefix) {
			files = append(files, e.GetPath())
		}
	}
	return files, nil
}

// ReadFile returns a file's content and blob sha at ref ("" = the branch). Always a fresh read.
func (g *GitHub) ReadFile(ctx context.Context, path, ref string) (content, sha string, err error) {
	if ref == "" {
		ref = g.branch
	}
	f, _, resp, err := g.c.Repositories.GetContents(ctx, g.owner, g.repo, path, &github.RepositoryContentGetOptions{Ref: ref})
	if err := wrap("get contents "+path, resp, err); err != nil {
		return "", "", err
	}
	if f == nil {
		return "", "", fmt.Errorf("github get contents %s: %w: it is a directory", path, ErrNotFound)
	}
	content, err = f.GetContent()
	if err != nil {
		return "", "", fmt.Errorf("github get contents %s: undecodable content", path)
	}
	return content, f.GetSHA(), nil
}

// Read implements Tree.
func (g *GitHub) Read(ctx context.Context, path, ref string) (string, error) {
	c, _, err := g.ReadFile(ctx, path, ref)
	return c, err
}

// HeadSHA is the blob sha of path at the branch head.
func (g *GitHub) HeadSHA(ctx context.Context, path string) (string, error) {
	_, sha, err := g.ReadFile(ctx, path, "")
	return sha, err
}

// Head implements Tree: the branch head's commit sha.
func (g *GitHub) Head(ctx context.Context) (string, error) {
	ref, resp, err := g.c.Git.GetRef(ctx, g.owner, g.repo, "heads/"+g.branch)
	if err := wrap("get ref", resp, err); err != nil {
		return "", err
	}
	return ref.GetObject().GetSHA(), nil
}

// CommitsForPaths lists, per path, the branch commits since `since` (one page of 20 each, the
// paths fetched concurrently like the TS did), merged by sha (Paths = every given path the commit
// touched), newest first. Ties keep path order, then API order. The caller caps.
func (g *GitHub) CommitsForPaths(ctx context.Context, paths []string, since time.Time) ([]sqsgitops.Commit, error) {
	pages := make([][]*github.RepositoryCommit, len(paths))
	errs := make([]error, len(paths))
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Go(func() {
			opts := &github.CommitsListOptions{SHA: g.branch, Path: p, Since: since, ListOptions: github.ListOptions{PerPage: 20}}
			raw, resp, err := g.c.Repositories.ListCommits(ctx, g.owner, g.repo, opts)
			pages[i], errs[i] = raw, wrap("list commits "+p, resp, err)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	out := []sqsgitops.Commit{}
	idx := map[string]int{}
	for i, p := range paths {
		for _, rc := range pages[i] {
			if j, ok := idx[rc.GetSHA()]; ok {
				out[j].Paths = append(out[j].Paths, p)
				continue
			}
			idx[rc.GetSHA()] = len(out)
			out = append(out, toCommit(rc, p))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out, nil
}

func toCommit(rc *github.RepositoryCommit, path string) sqsgitops.Commit {
	name := rc.GetAuthor().GetLogin()
	if name == "" {
		name = rc.GetCommit().GetAuthor().GetName()
	}
	if name == "" || strings.Contains(name, "@") {
		name = "unknown" // the rule is never an email
	}
	at := rc.GetCommit().GetCommitter().GetDate().Format(time.RFC3339)
	if rc.GetCommit().GetCommitter().GetDate().IsZero() {
		at = ""
		if d := rc.GetCommit().GetAuthor().GetDate(); !d.IsZero() {
			at = d.Format(time.RFC3339)
		}
	}
	line, _, _ := strings.Cut(rc.GetCommit().GetMessage(), "\n")
	if r := []rune(line); len(r) > 120 {
		line = string(r[:120])
	}
	return sqsgitops.Commit{SHA: rc.GetSHA(), At: at, Author: name, Message: line, URL: rc.GetHTMLURL(), Paths: []string{path}}
}

// CommitInfo is what a revert needs from one commit.
type CommitInfo struct {
	Parent  string // "" for a root commit
	Files   []string
	Message string
	Date    string
}

// CommitInfo reads one commit: first parent, touched files, message, committer date.
func (g *GitHub) CommitInfo(ctx context.Context, sha string) (CommitInfo, error) {
	c, resp, err := g.c.Repositories.GetCommit(ctx, g.owner, g.repo, sha, nil)
	if err := wrap("get commit", resp, err); err != nil {
		return CommitInfo{}, err
	}
	info := CommitInfo{Message: c.GetCommit().GetMessage()}
	if len(c.Parents) > 0 {
		info.Parent = c.Parents[0].GetSHA()
	}
	if d := c.GetCommit().GetCommitter().GetDate(); !d.IsZero() {
		info.Date = d.Format(time.RFC3339)
	}
	for _, f := range c.Files {
		info.Files = append(info.Files, f.GetFilename())
	}
	return info, nil
}

// FileEdit is one file of a PR: its new content and the blob sha the caller read it at. An empty
// SHA creates the file. The sha is sent as-is, so GitHub answers 409 if the file changed since.
type FileEdit struct{ Content, SHA string }

// OpenPR creates `branch` at the base head, commits each file (sorted by path, commit message =
// title) with the caller's blob sha, never re-read, and opens a PR into the base branch. It
// returns the PR's html_url.
func (g *GitHub) OpenPR(ctx context.Context, branch, title, body string, files map[string]FileEdit) (string, error) {
	head, err := g.Head(ctx)
	if err != nil {
		return "", err
	}
	_, resp, err := g.c.Git.CreateRef(ctx, g.owner, g.repo, github.CreateRef{Ref: "refs/heads/" + branch, SHA: head})
	if err := wrap("create branch "+branch, resp, err); err != nil {
		return "", err
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		e := files[p]
		opts := &github.RepositoryContentFileOptions{Message: &title, Content: []byte(e.Content), Branch: &branch}
		if e.SHA != "" {
			opts.SHA = &e.SHA
		}
		_, resp, err := g.c.Repositories.CreateFile(ctx, g.owner, g.repo, p, opts)
		if err := wrap("commit "+p, resp, err); err != nil {
			return "", err
		}
	}
	pr, resp, err := g.c.PullRequests.Create(ctx, g.owner, g.repo, github.CreatePullRequest{
		Title: &title, Head: branch, Base: g.branch, Body: &body,
	})
	if err := wrap("open pull request", resp, err); err != nil {
		return "", err
	}
	return pr.GetHTMLURL(), nil
}
