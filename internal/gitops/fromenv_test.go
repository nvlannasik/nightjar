package gitops

import (
	"os"
	"path/filepath"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestHandlerFromEnv(t *testing.T) {
	for name, m := range map[string]map[string]string{
		"nothing":     {},
		"no repo":     {"GITHUB_TOKEN": "t"},
		"no creds":    {"GITOPS_REPO": "o/r"},
		"app id only": {"GITOPS_REPO": "o/r", "GITHUB_APP_ID": ""},
	} {
		if h, err := HandlerFromEnv(envOf(m), nil); h != nil || err != nil {
			t.Errorf("%s: %v %v, want nil, nil", name, h, err)
		}
	}
	h, err := HandlerFromEnv(envOf(map[string]string{"GITHUB_TOKEN": "t", "GITOPS_REPO": "o/r", "GITOPS_PATH_PREFIX": "apps"}), nil)
	if err != nil || h == nil || h.prefix != "apps" {
		t.Fatalf("%+v %v", h, err)
	}
	_, err = HandlerFromEnv(envOf(map[string]string{"GITHUB_APP_ID": "1", "GITOPS_REPO": "o/r", "GITHUB_APP_PRIVATE_KEY_FILE": filepath.Join(t.TempDir(), "gone")}), nil)
	if err == nil || !os.IsNotExist(unwrapAll(err)) {
		t.Fatalf("missing key file: %v", err)
	}
}

func unwrapAll(err error) error {
	for {
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return err
		}
		err = u.Unwrap()
	}
}
