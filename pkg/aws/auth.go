package aws

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

// SigningHelper is where the worker image puts the IAM Roles Anywhere helper.
const SigningHelper = "/usr/local/bin/aws_signing_helper"

// SQSOptions are the auth and timeout settings of NewSQSClient (entrypoint.sh's AWS_AUTH_MODE
// plus the TS client's bounds). The zero AuthMode is iam-anywhere, as the entrypoint defaulted.
type SQSOptions struct {
	AuthMode                   string // iam-anywhere (default) | irsa | env | instance-profile
	TrustAnchorARN, ProfileARN string
	RoleARN, CertPath, KeyPath string
	PollWaitSeconds            int
	command                    func(ctx context.Context, name string, args ...string) *exec.Cmd // test seam
}

// RolesAnywhereArgs validates like entrypoint.sh and returns the helper's arguments, exactly
// the ones its credential_process line carried.
func RolesAnywhereArgs(o SQSOptions) ([]string, error) {
	for _, r := range []struct{ name, v string }{
		{"AWS_TRUST_ANCHOR_ARN", o.TrustAnchorARN}, {"AWS_ROLESANYWHERE_PROFILE_ARN", o.ProfileARN}, {"AWS_ROLE_ARN", o.RoleARN},
	} {
		if r.v == "" {
			return nil, fmt.Errorf("Required for iam-anywhere: %s", r.name) //nolint:staticcheck // entrypoint.sh's message
		}
	}
	if _, err := os.Stat(o.CertPath); err != nil {
		return nil, fmt.Errorf("Certificate not found at %s", o.CertPath) //nolint:staticcheck // entrypoint.sh's message
	}
	if _, err := os.Stat(o.KeyPath); err != nil {
		return nil, fmt.Errorf("Private key not found at %s", o.KeyPath) //nolint:staticcheck // entrypoint.sh's message
	}
	return []string{"credential-process", "--certificate", o.CertPath, "--private-key", o.KeyPath,
		"--trust-anchor-arn", o.TrustAnchorARN, "--profile-arn", o.ProfileARN, "--role-arn", o.RoleARN}, nil
}

// rolesAnywhere execs the helper directly: the SDK's default process provider runs `sh -c`, and
// the distroless image has no shell.
func rolesAnywhere(o SQSOptions) (aws.CredentialsProvider, error) {
	args, err := RolesAnywhereArgs(o)
	if err != nil {
		return nil, err
	}
	mk := o.command
	if mk == nil {
		mk = exec.CommandContext
	}
	b := processcreds.NewCommandBuilderFunc(func(ctx context.Context) (*exec.Cmd, error) {
		cmd := mk(ctx, SigningHelper, args...)
		cmd.Env = os.Environ()
		cmd.Stderr = os.Stderr
		return cmd, nil
	})
	return cached(processcreds.NewProviderCommand(b)), nil
}

// NewSQSClient builds an SQS client bounded like the TS worker's: 5 s connect, pollWait+15 s per
// request, 3 attempts. iam-anywhere uses the signing helper; other modes the SDK default chain.
func NewSQSClient(ctx context.Context, region string, o SQSOptions) (*sqs.Client, error) {
	mode := o.AuthMode
	switch mode {
	case "", "iam-anywhere", "irsa", "env", "instance-profile":
	default:
		return nil, errors.New("unknown AWS_AUTH_MODE " + mode)
	}
	hc := awshttp.NewBuildableClient().
		WithDialerOptions(func(d *net.Dialer) { d.Timeout = 5 * time.Second }).
		WithTimeout(time.Duration(o.PollWaitSeconds+15) * time.Second)
	opts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(region), awsconfig.WithHTTPClient(hc), awsconfig.WithRetryMaxAttempts(3),
	}
	if mode == "" || mode == "iam-anywhere" {
		p, err := rolesAnywhere(o)
		if err != nil {
			return nil, err
		}
		opts = append(opts, awsconfig.WithCredentialsProvider(p))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	return sqs.NewFromConfig(cfg), nil
}

// cached refreshes 5 minutes before expiry, so a request signed late in a credential's life
// never carries a token that dies in flight.
func cached(p aws.CredentialsProvider) aws.CredentialsProvider {
	return aws.NewCredentialsCache(p, func(o *aws.CredentialsCacheOptions) { o.ExpiryWindow = 5 * time.Minute })
}
