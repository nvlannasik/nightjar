package gitops

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recorded struct{ Method, Path, Raw, Query, Auth, Body string }

// apiURL is how tests reach the fake: any non-github.com host is GitHub Enterprise, so /api/v3.
func apiURL(srv *httptest.Server) string { return srv.URL + "/api/v3" }

// fakeAPI serves handlers by "METHOD /path" and records every request.
func fakeAPI(t *testing.T, routes map[string]func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *[]recorded) {
	t.Helper()
	var mu sync.Mutex
	var reqs []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		mu.Lock()
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		reqs = append(reqs, recorded{r.Method, path, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Authorization"), string(b)})
		mu.Unlock()
		h, ok := routes[r.Method+" "+path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

func jsonOK(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func newPAT(t *testing.T, apiURL string) *GitHub {
	t.Helper()
	gh, err := NewGitHub(GitHubConfig{APIURL: apiURL, Token: "ghp_test123", Repo: "o/r", Branch: "main"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return gh
}

func TestPATUsedDirectlyNoExchange(t *testing.T) {
	content := base64.StdEncoding.EncodeToString([]byte("hi"))
	srv, reqs := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/contents/apps/x.yaml": jsonOK(`{"type":"file","content":"` + content + `","encoding":"base64","sha":"s1"}`),
	})
	gh := newPAT(t, apiURL(srv))
	got, err := gh.Read(context.Background(), "apps/x.yaml", "")
	if err != nil || got != "hi" {
		t.Fatalf("got %q, %v", got, err)
	}
	r := (*reqs)[0]
	if r.Auth != "Bearer ghp_test123" || r.Query != "ref=main" {
		t.Fatalf("request %+v", r)
	}
	for _, q := range *reqs {
		if strings.Contains(q.Path, "access_tokens") {
			t.Fatal("App exchange called with a PAT")
		}
	}
}

func TestEnterpriseBaseURL(t *testing.T) {
	srv, reqs := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/git/ref/heads/main": jsonOK(`{"object":{"sha":"abc"}}`),
	})
	gh := newPAT(t, srv.URL+"/api/v3")
	sha, err := gh.Head(context.Background())
	if err != nil || sha != "abc" {
		t.Fatalf("got %q, %v", sha, err)
	}
	if len(*reqs) != 1 || !strings.HasPrefix((*reqs)[0].Raw, "/api/v3/") {
		t.Fatalf("requests %+v", *reqs)
	}
}

func TestListYAMLFiles(t *testing.T) {
	srv, reqs := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/git/trees/main": jsonOK(`{"truncated":false,"tree":[
			{"path":"apps/dev/a.yaml","type":"blob"},{"path":"apps/dev/b.yml","type":"blob"},
			{"path":"apps/dev/c.json","type":"blob"},{"path":"apps/dev/dir.yaml","type":"tree"},
			{"path":"apps/base/d.yaml","type":"blob"}]}`),
	})
	gh, _ := NewGitHub(GitHubConfig{APIURL: apiURL(srv), Token: "t", Repo: "o/r", Branch: "main", PathPrefix: "apps/dev"}, nil)
	for _, tc := range []struct {
		prefix string
		want   int
	}{{"", 2}, {"apps/base", 1}} {
		got, err := gh.List(context.Background(), tc.prefix)
		if err != nil || len(got) != tc.want {
			t.Fatalf("prefix %q: %v, %v", tc.prefix, got, err)
		}
	}
	if (*reqs)[0].Query != "recursive=1" {
		t.Fatalf("query %q", (*reqs)[0].Query)
	}
}

func TestListTruncatedIsAnError(t *testing.T) {
	srv, _ := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/git/trees/main": jsonOK(`{"truncated":true,"tree":[]}`),
	})
	_, err := newPAT(t, apiURL(srv)).List(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "TRUNCATED") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadNotFoundAtRef(t *testing.T) {
	srv, reqs := fakeAPI(t, nil)
	_, err := newPAT(t, apiURL(srv)).Read(context.Background(), "x.yaml", "deadbeef")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if (*reqs)[0].Query != "ref=deadbeef" {
		t.Fatalf("query %q", (*reqs)[0].Query)
	}
}

func TestCommitsForPaths(t *testing.T) {
	commit := func(sha, login, name, cdate, msg string) string {
		author := "null"
		if login != "" {
			author = `{"login":"` + login + `"}`
		}
		return `{"sha":"` + sha + `","html_url":"https://gh/c/` + sha + `","author":` + author +
			`,"commit":{"message":` + jsonStr(msg) + `,"author":{"name":"` + name + `","date":"2026-01-01T00:00:00Z"},"committer":{"date":"` + cdate + `"}}}`
	}
	srv, reqs := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/commits": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("path") {
			case "a.yaml":
				_, _ = w.Write([]byte("[" + commit("s1", "alice", "A", "2026-03-02T00:00:00Z", "bump\n\nbody") + "," +
					commit("s2", "", "dev@example.com", "2026-03-01T00:00:00Z", strings.Repeat("é", 200)) + "]"))
			default:
				_, _ = w.Write([]byte("[" + commit("s1", "alice", "A", "2026-03-02T00:00:00Z", "bump\n\nbody") + "]"))
			}
		},
	})
	since := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	got, err := newPAT(t, apiURL(srv)).CommitsForPaths(context.Background(), []string{"a.yaml", "b.yaml"}, since)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got[0].SHA != "s1" || got[0].Author != "alice" || got[0].Message != "bump" || got[0].At != "2026-03-02T00:00:00Z" ||
		got[0].URL != "https://gh/c/s1" || len(got[0].Paths) != 2 {
		t.Fatalf("s1 = %+v", got[0])
	}
	if got[1].Author != "unknown" || len([]rune(got[1].Message)) != 120 {
		t.Fatalf("s2 = %+v", got[1])
	}
	q := ""
	for _, r := range *reqs { // the paths are fetched concurrently: any order
		if strings.Contains(r.Query, "path=a.yaml") {
			q = r.Query
		}
	}
	for _, want := range []string{"sha=main", "path=a.yaml", "since=2026-02-01T00%3A00%3A00Z", "per_page=20"} {
		if !strings.Contains(q, want) {
			t.Fatalf("query %q lacks %q", q, want)
		}
	}
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestCommitInfo(t *testing.T) {
	srv, _ := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/commits/abc":  jsonOK(`{"parents":[{"sha":"p1"}],"files":[{"filename":"a.yaml"}],"commit":{"message":"m","committer":{"date":"2026-03-02T00:00:00Z"}}}`),
		"GET /repos/o/r/commits/root": jsonOK(`{"parents":[],"commit":{"message":"m"}}`),
	})
	gh := newPAT(t, apiURL(srv))
	ci, err := gh.CommitInfo(context.Background(), "abc")
	if err != nil || ci.Parent != "p1" || ci.Files[0] != "a.yaml" || ci.Message != "m" || ci.Date != "2026-03-02T00:00:00Z" {
		t.Fatalf("%+v %v", ci, err)
	}
	ci, err = gh.CommitInfo(context.Background(), "root")
	if err != nil || ci.Parent != "" || len(ci.Files) != 0 {
		t.Fatalf("%+v %v", ci, err)
	}
}

func TestHeadSHA(t *testing.T) {
	srv, _ := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/contents/a.yaml": jsonOK(`{"type":"file","content":"","encoding":"base64","sha":"blob1"}`),
	})
	gh := newPAT(t, apiURL(srv))
	if sha, err := gh.HeadSHA(context.Background(), "a.yaml"); err != nil || sha != "blob1" {
		t.Fatalf("%q %v", sha, err)
	}
	if _, err := gh.HeadSHA(context.Background(), "gone.yaml"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenPR(t *testing.T) {
	srv, reqs := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/git/ref/heads/main":  jsonOK(`{"object":{"sha":"head1"}}`),
		"POST /repos/o/r/git/refs":           jsonOK(`{}`),
		"GET /repos/o/r/contents/a.yaml":     jsonOK(`{"type":"file","content":"","encoding":"base64","sha":"blobA"}`),
		"PUT /repos/o/r/contents/a.yaml":     jsonOK(`{}`),
		"PUT /repos/o/r/contents/new/b.yaml": jsonOK(`{}`),
		"POST /repos/o/r/pulls": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"html_url":"https://gh/o/r/pull/7"}`))
		},
	})
	url, err := newPAT(t, apiURL(srv)).OpenPR(context.Background(), "remediation/x-1234", "Scale x", "body", map[string]FileEdit{"new/b.yaml": {Content: "B"}, "a.yaml": {Content: "A", SHA: "blobA"}})
	if err != nil || url != "https://gh/o/r/pull/7" {
		t.Fatalf("%q %v", url, err)
	}
	var seq []string
	for _, r := range *reqs {
		seq = append(seq, r.Method+" "+r.Path)
	}
	want := []string{"GET /repos/o/r/git/ref/heads/main", "POST /repos/o/r/git/refs", "PUT /repos/o/r/contents/a.yaml",
		"PUT /repos/o/r/contents/new/b.yaml", "POST /repos/o/r/pulls"}
	if strings.Join(seq, "|") != strings.Join(want, "|") {
		t.Fatalf("sequence\n%v\nwant\n%v", seq, want)
	}
	var ref, put, newFile, pr map[string]any
	_ = json.Unmarshal([]byte((*reqs)[1].Body), &ref)
	_ = json.Unmarshal([]byte((*reqs)[2].Body), &put)
	_ = json.Unmarshal([]byte((*reqs)[3].Body), &newFile)
	_ = json.Unmarshal([]byte((*reqs)[4].Body), &pr)
	if ref["ref"] != "refs/heads/remediation/x-1234" || ref["sha"] != "head1" {
		t.Fatalf("ref %v", ref)
	}
	if put["sha"] != "blobA" || put["branch"] != "remediation/x-1234" || put["message"] != "Scale x" ||
		put["content"] != base64.StdEncoding.EncodeToString([]byte("A")) {
		t.Fatalf("put %v", put)
	}
	if _, has := newFile["sha"]; has {
		t.Fatalf("a new file must not carry sha: %v", newFile)
	}
	if pr["head"] != "remediation/x-1234" || pr["base"] != "main" || pr["title"] != "Scale x" || pr["body"] != "body" {
		t.Fatalf("pr %v", pr)
	}
}

func TestAppAuthCachesInstallationToken(t *testing.T) {
	_, pemStr := testKey(t)
	var exchanges atomic.Int32
	var expires atomic.Value
	expires.Store(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	srv, reqs := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /app/installations/42/access_tokens": func(w http.ResponseWriter, _ *http.Request) {
			n := exchanges.Add(1)
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"token":"ghs_inst` + string(rune('0'+n)) + `","expires_at":"` + expires.Load().(string) + `"}`))
		},
		"GET /repos/o/r/git/ref/heads/main": jsonOK(`{"object":{"sha":"abc"}}`),
	})
	gh, err := NewGitHub(GitHubConfig{APIURL: apiURL(srv), AppID: "7", InstallationID: "42", PrivateKey: pemStr, Repo: "o/r", Branch: "main"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := gh.Head(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if exchanges.Load() != 1 {
		t.Fatalf("exchanges = %d, want 1 (cached)", exchanges.Load())
	}
	if (*reqs)[0].Auth == "" || !strings.HasPrefix((*reqs)[0].Auth, "Bearer ey") || (*reqs)[1].Auth != "Bearer ghs_inst1" {
		t.Fatalf("auth headers: %q / %q", (*reqs)[0].Auth, (*reqs)[1].Auth)
	}
	// within a minute of expiry the token is renewed
	gh.app.setExpiry(time.Now().Add(30 * time.Second))
	if _, err := gh.Head(context.Background()); err != nil {
		t.Fatal(err)
	}
	if exchanges.Load() != 2 {
		t.Fatalf("exchanges = %d, want 2 (renewed)", exchanges.Load())
	}
}

func TestNewGitHubValidation(t *testing.T) {
	_, pemStr := testKey(t)
	for name, cfg := range map[string]GitHubConfig{
		"no auth":        {Repo: "o/r"},
		"bad repo":       {Token: "t", Repo: "nope"},
		"app missing id": {AppID: "1", PrivateKey: pemStr, Repo: "o/r"},
		"bad key":        {AppID: "1", InstallationID: "2", PrivateKey: "junk", Repo: "o/r"},
	} {
		if _, err := NewGitHub(cfg, nil); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestTokenNeverInErrorText(t *testing.T) {
	_, pemStr := testKey(t)
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	for _, status := range []int{401, 500} {
		srv, _ := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
			"GET /repos/o/r/git/ref/heads/main": func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			},
			"POST /app/installations/42/access_tokens": func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"nope"}`))
			},
		})
		pat := newPAT(t, apiURL(srv))
		_, errPAT := pat.Head(context.Background())
		app, _ := NewGitHub(GitHubConfig{APIURL: apiURL(srv), AppID: "7", InstallationID: "42", PrivateKey: pemStr, Repo: "o/r"}, nil)
		_, errApp := app.Head(context.Background())
		for _, err := range []error{errPAT, errApp} {
			if err == nil {
				t.Fatal("want error")
			}
			for _, secret := range []string{"ghp_test123", "PRIVATE KEY", "Bearer"} {
				if strings.Contains(err.Error(), secret) || strings.Contains(logs.String(), secret) {
					t.Fatalf("%q leaked (status %d): %v / %s", secret, status, err, logs.String())
				}
			}
		}
		if !strings.Contains(errPAT.Error(), "Bad credentials") {
			t.Fatalf("GitHub's message should survive: %v", errPAT)
		}
	}
}

func TestOpenPRStaleShaIs409AndNoPR(t *testing.T) {
	srv, reqs := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/git/ref/heads/main": jsonOK(`{"object":{"sha":"head1"}}`),
		"POST /repos/o/r/git/refs":          jsonOK(`{}`),
		"PUT /repos/o/r/contents/a.yaml": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"message":"a.yaml does not match stale"}`))
		},
	})
	_, err := newPAT(t, apiURL(srv)).OpenPR(context.Background(), "b", "t", "x", map[string]FileEdit{"a.yaml": {Content: "A", SHA: "stale"}})
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("err = %v", err)
	}
	for _, r := range *reqs {
		if r.Path == "/repos/o/r/pulls" {
			t.Fatal("a PR was opened")
		}
		if r.Method == "GET" && strings.Contains(r.Path, "/contents/") {
			t.Fatal("the sha was re-read")
		}
		if r.Method == "PUT" && !strings.Contains(r.Body, `"sha":"stale"`) {
			t.Fatalf("PUT body %s", r.Body)
		}
	}
}

func TestSlashBranchEscapedInTreePath(t *testing.T) {
	srv, reqs := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/git/trees/release/1": jsonOK(`{"tree":[]}`),
	})
	gh, _ := NewGitHub(GitHubConfig{APIURL: apiURL(srv), Token: "t", Repo: "o/r", Branch: "release/1"}, nil)
	if _, err := gh.List(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*reqs)[0].Raw, "release%2F1") {
		t.Fatalf("raw %q", (*reqs)[0].Raw)
	}
}

func TestRateLimitNamed(t *testing.T) {
	srv, _ := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/git/ref/heads/main": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1900000000")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		},
	})
	_, err := newPAT(t, apiURL(srv)).Head(context.Background())
	if err == nil || !strings.Contains(err.Error(), "rate limit exhausted, resets at") {
		t.Fatalf("err = %v", err)
	}
}

func TestCommitsForPathsTiesKeepPathThenAPIOrder(t *testing.T) {
	commit := func(sha string) string {
		return `{"sha":"` + sha + `","html_url":"u","author":null,"commit":{"message":"m","author":{"name":"A","date":"2026-01-01T00:00:00Z"},"committer":{"date":"2026-03-01T00:00:00Z"}}}`
	}
	srv, _ := fakeAPI(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /repos/o/r/commits": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("path") == "a.yaml" {
				_, _ = w.Write([]byte("[" + commit("a1") + "," + commit("a2") + "," + commit("a3") + "]"))
				return
			}
			_, _ = w.Write([]byte("[" + commit("b1") + "," + commit("a2") + "]"))
		},
	})
	g := newPAT(t, apiURL(srv))
	for range 20 {
		got, err := g.CommitsForPaths(context.Background(), []string{"a.yaml", "b.yaml"}, time.Time{})
		var shas []string
		for _, c := range got {
			shas = append(shas, c.SHA)
		}
		if err != nil || strings.Join(shas, ",") != "a1,a2,a3,b1" || len(got[1].Paths) != 2 {
			t.Fatalf("got %v %v", shas, err)
		}
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The GitHub Enterprise host must stay out of error text (it goes to the agent and on to Slack).
func TestErrorTextHasNoHost(t *testing.T) {
	const host = "ghe.internal.example"
	_, pemStr := testKey(t)
	reply := func(status int) rtFunc {
		return func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Request: r, Header: http.Header{},
				Body: io.NopCloser(strings.NewReader(`{"message":"gone"}`))}, nil
		}
	}
	refused := rtFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp 10.1.2.3:443: connect: connection refused")
	})
	cases := map[string]rtFunc{"404": reply(404), "500": reply(500), "refused": refused}
	for name, rt := range cases {
		hc := &http.Client{Transport: rt}
		pat, _ := NewGitHub(GitHubConfig{APIURL: "https://" + host + "/api/v3", Token: "t", Repo: "o/r"}, hc)
		app, _ := NewGitHub(GitHubConfig{APIURL: "https://" + host + "/api/v3", AppID: "7", InstallationID: "42", PrivateKey: pemStr, Repo: "o/r"}, hc)
		_, errPAT := pat.Head(context.Background())
		_, errApp := app.Head(context.Background())
		for _, err := range []error{errPAT, errApp} {
			if err == nil {
				t.Fatalf("%s: want error", name)
			}
			for _, bad := range []string{host, "https://", "http://", "10.1.2.3"} {
				if strings.Contains(err.Error(), bad) {
					t.Fatalf("%s: %q in %v", name, bad, err)
				}
			}
		}
		if name == "404" && !errors.Is(errPAT, ErrNotFound) {
			t.Fatalf("404 must match ErrNotFound: %v", errPAT)
		}
		if name == "refused" && !strings.Contains(errPAT.Error(), "connection error") {
			t.Fatalf("refused: %v", errPAT)
		}
		if name == "500" && !strings.Contains(errPAT.Error(), "500 gone") {
			t.Fatalf("500: %v", errPAT)
		}
	}
}
