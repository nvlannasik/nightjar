package aws

import (
	"context"
	"github.com/aws/aws-sdk-go-v2/aws"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func opts(t *testing.T) SQSOptions {
	d := t.TempDir()
	c, k := filepath.Join(d, "tls.crt"), filepath.Join(d, "tls.key")
	for _, f := range []string{c, k} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return SQSOptions{TrustAnchorARN: "arn:ta", ProfileARN: "arn:prof", RoleARN: "arn:role", CertPath: c, KeyPath: k}
}

// The argv is what entrypoint.sh's credential_process line passed to the helper.
func TestRolesAnywhereArgsLikeEntrypoint(t *testing.T) {
	o := opts(t)
	got, err := RolesAnywhereArgs(o)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"credential-process", "--certificate", o.CertPath, "--private-key", o.KeyPath,
		"--trust-anchor-arn", "arn:ta", "--profile-arn", "arn:prof", "--role-arn", "arn:role"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestRolesAnywhereRunsHelperDirectly(t *testing.T) {
	o := opts(t)
	var name string
	var args []string
	o.command = func(ctx context.Context, n string, a ...string) *exec.Cmd {
		name, args = n, a
		return exec.CommandContext(ctx, "true")
	}
	p, err := rolesAnywhere(o)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p.Retrieve(context.Background()) // "true" prints no credentials: the error is expected
	if name != "/usr/local/bin/aws_signing_helper" || args[0] != "credential-process" || len(args) != 11 {
		t.Fatalf("ran %s %v", name, args)
	}
}

func TestRolesAnywhereValidation(t *testing.T) {
	cases := map[string]func(*SQSOptions){
		"Required for iam-anywhere: AWS_TRUST_ANCHOR_ARN":          func(o *SQSOptions) { o.TrustAnchorARN = "" },
		"Required for iam-anywhere: AWS_ROLESANYWHERE_PROFILE_ARN": func(o *SQSOptions) { o.ProfileARN = "" },
		"Required for iam-anywhere: AWS_ROLE_ARN":                  func(o *SQSOptions) { o.RoleARN = "" },
		"Certificate not found at /nope/c":                         func(o *SQSOptions) { o.CertPath = "/nope/c" },
		"Private key not found at /nope/k":                         func(o *SQSOptions) { o.KeyPath = "/nope/k" },
	}
	for want, mut := range cases {
		o := opts(t)
		mut(&o)
		if _, err := RolesAnywhereArgs(o); err == nil || err.Error() != want {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestSQSClientModes(t *testing.T) {
	if _, err := NewSQSClient(context.Background(), "ap-southeast-1", SQSOptions{AuthMode: "env", PollWaitSeconds: 10}); err != nil {
		t.Fatal(err)
	}
	_, err := NewSQSClient(context.Background(), "r", SQSOptions{AuthMode: "bogus"})
	if err == nil || !strings.Contains(err.Error(), "AWS_AUTH_MODE") {
		t.Fatal(err)
	}
	if _, err := NewSQSClient(context.Background(), "r", SQSOptions{}); err == nil {
		t.Fatal("default mode is iam-anywhere and must demand the ARNs")
	}
}

type fakeCreds struct{ n int }

func (f *fakeCreds) Retrieve(context.Context) (aws.Credentials, error) {
	f.n++
	return aws.Credentials{AccessKeyID: "k", CanExpire: true, Expires: time.Now().Add(4 * time.Minute)}, nil
}

// Credentials that expire within 5 minutes are already stale: every Retrieve refreshes.
func TestCredentialsRefreshFiveMinutesEarly(t *testing.T) {
	f := &fakeCreds{}
	c := cached(f)
	for i := 0; i < 2; i++ {
		if _, err := c.Retrieve(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if f.n != 2 {
		t.Fatalf("provider called %d times, want 2", f.n)
	}
}
