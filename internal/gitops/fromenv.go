package gitops

import (
	"fmt"
	"net/http"
	"os"
)

// HandlerFromEnv is the one reader of the GitOps variables, for the worker and the in-process agent.
// It is nil, nil unless (GITHUB_TOKEN or GITHUB_APP_ID) and GITOPS_REPO are set (config.ts); hc
// carries the caller's timeout and telemetry transport.
func HandlerFromEnv(env func(string) string, hc *http.Client) (*Handler, error) {
	if (env("GITHUB_TOKEN") == "" && env("GITHUB_APP_ID") == "") || env("GITOPS_REPO") == "" {
		return nil, nil
	}
	or := func(k, d string) string {
		if v := env(k); v != "" {
			return v
		}
		return d
	}
	key := env("GITHUB_APP_PRIVATE_KEY")
	if f := env("GITHUB_APP_PRIVATE_KEY_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read GITHUB_APP_PRIVATE_KEY_FILE: %w", err)
		}
		key = string(b)
	}
	gh, err := NewGitHub(GitHubConfig{
		APIURL: or("GITHUB_API_URL", "https://api.github.com"), Token: env("GITHUB_TOKEN"),
		AppID: env("GITHUB_APP_ID"), InstallationID: env("GITHUB_APP_INSTALLATION_ID"), PrivateKey: key,
		Repo: env("GITOPS_REPO"), Branch: or("GITOPS_BRANCH", "main"), PathPrefix: env("GITOPS_PATH_PREFIX"),
	}, hc)
	if err != nil {
		return nil, err
	}
	return NewHandler(gh, env("GITOPS_PATH_PREFIX")), nil
}

// NewHandlerFor serves over any Repo: the seam a test of another package fakes GitHub through.
func NewHandlerFor(r Repo, defaultPrefix string) *Handler { return newHandler(r, defaultPrefix) }
