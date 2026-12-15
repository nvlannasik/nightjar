package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	igitops "github.com/nvlannasik/nightjar/internal/gitops"
	napi "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

var (
	_ changes.GitHistory = HistorySource{}
	_ onboarding.Locator = LocateSource{}
)

const (
	apiPath = "apps/dev/applications/api/release.yaml"
	apiYAML = "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: api\n  namespace: flux-app\nspec:\n  values:\n    replicaCount: 1\n    image:\n      repository: registry.local/api\n      tag: v1.4.0\n"
	apiPrev = "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: api\n  namespace: flux-app\nspec:\n  values:\n    replicaCount: 1\n    image:\n      repository: registry.local/api\n      tag: v1.3.0\n"
	apiSha  = "abc1234def"
	apiPrnt = "p0"
	apiPfx  = "apps/dev/applications"
)

// fakeRepo is a one-file GitOps repo: HEAD is apiYAML, the commit apiSha changed the tag from v1.3.0.
type fakeRepo struct{ failHistory bool }

func (fakeRepo) List(_ context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(apiPath, prefix) {
		return []string{apiPath}, nil
	}
	return nil, nil
}
func (fakeRepo) Read(_ context.Context, path, _ string) (string, error) {
	if path != apiPath {
		return "", errors.New("not found: " + path)
	}
	return apiYAML, nil
}
func (fakeRepo) Head(context.Context) (string, error) { return "head0001", nil }
func (fakeRepo) ReadFile(_ context.Context, path, ref string) (string, string, error) {
	switch {
	case path != apiPath:
		return "", "", igitops.ErrNotFound
	case ref == apiPrnt:
		return apiPrev, "blob-prev", nil
	}
	return apiYAML, "blob-head", nil
}
func (fakeRepo) CommitInfo(context.Context, string) (igitops.CommitInfo, error) {
	return igitops.CommitInfo{Parent: apiPrnt, Files: []string{apiPath}, Message: "bump tag", Date: "2026-10-09T01:00:00Z"}, nil
}
func (f fakeRepo) CommitsForPaths(context.Context, []string, time.Time) ([]sqsgitops.Commit, error) {
	if f.failHistory {
		return nil, errors.New("github is down")
	}
	return []sqsgitops.Commit{{SHA: apiSha, At: "2026-10-09T01:00:00Z", Author: "a", Message: "bump tag", URL: "u", Paths: []string{apiPath}}}, nil
}
func (fakeRepo) OpenPR(context.Context, string, string, string, map[string]igitops.FileEdit) (string, error) {
	return "https://ghe.example/pr/42", nil
}

// worker is the other end of the queue: it parses the body as the real worker does and answers
// with the handler's reply.
type fakeSQS struct {
	napi.SQSAPI
	h     *igitops.Handler
	mu    sync.Mutex
	sent  []string
	inbox []types.Message
}

func (f *fakeSQS) GetQueueUrl(_ context.Context, in *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String("https://q/" + *in.QueueName)}, nil
}

func (f *fakeSQS) SendMessage(ctx context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, *in.MessageBody)
	req, _, err := igitops.ParseRequest(*in.MessageBody)
	if err != nil {
		return nil, err
	}
	b, err := f.h.Handle(ctx, req).Encode()
	if err != nil {
		return nil, err
	}
	f.inbox = append(f.inbox, types.Message{Body: aws.String(string(b)), ReceiptHandle: aws.String(req.RequestID),
		Attributes: map[string]string{"ApproximateReceiveCount": "1"}})
	return &sqs.SendMessageOutput{}, nil
}

func (f *fakeSQS) ReceiveMessage(c context.Context, _ *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	select {
	case <-c.Done():
		return nil, c.Err()
	case <-time.After(3 * time.Millisecond):
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := &sqs.ReceiveMessageOutput{Messages: f.inbox}
	f.inbox = nil
	return out, nil
}

func (f *fakeSQS) DeleteMessage(context.Context, *sqs.DeleteMessageInput, ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	return &sqs.DeleteMessageOutput{}, nil
}

func sqsMode(h *igitops.Handler) (Client, *fakeSQS, *sqsrpc.Dispatcher) {
	f := &fakeSQS{h: h}
	d := sqsrpc.NewDispatcher(f, "llm-response.fifo", sqsrpc.Options{PollWaitSeconds: 1, NewID: func() string { return "req-12345678-abcd" }})
	return NewSQS(d, "gitops-request.fifo", 2*time.Second), f, d
}

func hr() sqsgitops.HelmRef { return sqsgitops.HelmRef{Name: "api", Namespace: "flux-app"} }

func TestBothModesAnswerAlike(t *testing.T) {
	tag := func(to string) []sqsgitops.Change {
		return []sqsgitops.Change{{Field: "image", From: "registry.local/api:v1.4.0", To: to}}
	}
	inc := &sqsgitops.Incident{Summary: "s", ThreadURL: "https://slack/t", Checks: []sqsgitops.Check{{Name: "Workload now", Status: "ok", Detail: "2/2"}}}
	for _, c := range []struct {
		name   string
		failed bool
		do     func(Client) (sqsgitops.Payload, error)
		check  func(*testing.T, sqsgitops.Payload, error)
	}{
		{"dry_run ok", false, func(c Client) (sqsgitops.Payload, error) {
			return DryRun(context.Background(), c, ChangeBody{HelmRelease: hr(), Action: "set_image", Changes: tag("registry.local/api:v1.5.0")})
		}, func(t *testing.T, p sqsgitops.Payload, err error) {
			if err != nil || !p.OK || p.Op != "dry_run" || p.Path != apiPath || !strings.Contains(p.Diff, "v1.5.0") {
				t.Fatalf("%+v %v", p, err)
			}
		}},
		{"dry_run refusal with drift", false, func(c Client) (sqsgitops.Payload, error) {
			return DryRun(context.Background(), c, ChangeBody{HelmRelease: hr(), Action: "set_image", Changes: []sqsgitops.Change{{Field: "image", From: "registry.local/api:v9.9.9", To: "registry.local/api:v1.5.0"}}})
		}, func(t *testing.T, p sqsgitops.Payload, err error) {
			if err != nil || p.OK || p.Drift == nil || p.Drift.GitValue == "" || p.Reason == "" {
				t.Fatalf("%+v %v", p, err)
			}
		}},
		{"open_pr", false, func(c Client) (sqsgitops.Payload, error) {
			return OpenPR(context.Background(), c, ChangeBody{HelmRelease: hr(), Action: "set_image", Changes: tag("registry.local/api:v1.5.0"), Incident: inc})
		}, func(t *testing.T, p sqsgitops.Payload, err error) {
			if err != nil || !p.OK || p.PRURL != "https://ghe.example/pr/42" {
				t.Fatalf("%+v %v", p, err)
			}
		}},
		{"history", false, func(c Client) (sqsgitops.Payload, error) {
			return HistorySource{c}.History(context.Background(), hr(), apiPfx, "2026-10-08T00:00:00Z")
		}, func(t *testing.T, p sqsgitops.Payload, err error) {
			if err != nil || !p.OK || p.Commits == nil || len(*p.Commits) != 1 {
				t.Fatalf("%+v %v", p, err)
			}
		}},
		{"revert_pr dryRun", false, func(c Client) (sqsgitops.Payload, error) {
			return RevertPR(context.Background(), c, hr(), apiSha, apiPfx, true, nil)
		}, func(t *testing.T, p sqsgitops.Payload, err error) {
			if err != nil || !p.OK || p.DryRun == nil || !*p.DryRun || !strings.Contains(p.Diff, "v1.3.0") {
				t.Fatalf("%+v %v", p, err)
			}
		}},
		{"locate", false, func(c Client) (sqsgitops.Payload, error) {
			return LocateSource{c}.Locate(context.Background(), []sqsgitops.Target{{Name: "api", Namespace: "flux-app", Current: sqsgitops.Current{Image: "registry.local/api:v1.4.0"}}}, apiPfx)
		}, func(t *testing.T, p sqsgitops.Payload, err error) {
			if err != nil || !p.OK || p.Revision != "head0001" || len(p.Releases) != 1 || p.Releases[0].Keys.Image == nil {
				t.Fatalf("%+v %v", p, err)
			}
		}},
		{"error reply", true, func(c Client) (sqsgitops.Payload, error) {
			return History(context.Background(), c, hr(), apiPfx, "2026-10-08T00:00:00Z")
		}, func(t *testing.T, p sqsgitops.Payload, err error) {
			if err == nil || err.Error() != "GitOps worker error: github is down" || !reflect.DeepEqual(p, sqsgitops.Payload{}) {
				t.Fatalf("%+v %v", p, err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := igitops.NewHandlerFor(fakeRepo{failHistory: c.failed}, "")
			viaSQS, _, d := sqsMode(h)
			defer d.Shutdown()
			pq, qerr := c.do(viaSQS)
			pi, ierr := c.do(NewInProcess(igitops.NewHandlerFor(fakeRepo{failHistory: c.failed}, ""), 2*time.Second))
			c.check(t, pq, qerr)
			c.check(t, pi, ierr)
			if !reflect.DeepEqual(pq, pi) || fmt.Sprint(qerr) != fmt.Sprint(ierr) {
				t.Fatalf("modes differ\n sqs %+v %v\n inp %+v %v", pq, qerr, pi, ierr)
			}
		})
	}
}

func TestSQSSendsOneRequestPerCallAndNeverRetries(t *testing.T) {
	c, f, d := sqsMode(igitops.NewHandlerFor(fakeRepo{}, ""))
	defer d.Shutdown()
	if _, err := DryRun(context.Background(), c, ChangeBody{HelmRelease: hr(), Action: "scale", PathPrefix: apiPfx,
		Changes: []sqsgitops.Change{{Field: "replicas", From: 1, To: 3}}}); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if len(f.sent) != 1 || json.Unmarshal([]byte(f.sent[0]), &m) != nil || m["requestId"] != "req-12345678-abcd" || m["op"] != "dry_run" {
		t.Fatalf("%v", f.sent)
	}
}

func TestSQSTimeoutAndLostReply(t *testing.T) {
	f := &fakeSQS{h: igitops.NewHandlerFor(fakeRepo{}, "")}
	d := sqsrpc.NewDispatcher(&mute{f}, "r.fifo", sqsrpc.Options{PollWaitSeconds: 1, NewID: func() string { return "rid" }})
	defer d.Shutdown()
	_, err := NewSQS(d, "g.fifo", 30*time.Millisecond).Do(context.Background(), sqsgitops.Request{Op: sqsgitops.OpHistory, HelmRelease: &sqsgitops.HelmRef{Name: "a", Namespace: "n"}})
	if err == nil || err.Error() != "GitOps SQS timeout after 30ms for requestId=rid" {
		t.Fatalf("%v", err)
	}
}

// mute accepts a send and never answers.
type mute struct{ *fakeSQS }

func (m *mute) SendMessage(context.Context, *sqs.SendMessageInput, ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	return &sqs.SendMessageOutput{}, nil
}

func TestNewPicksTheMode(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if c, err := New(config.Gitops{Mode: "worker"}, nil, env(nil), nil); c != nil || err != nil {
		t.Fatalf("disabled: %v %v", c, err)
	}
	d := sqsrpc.NewDispatcher(&mute{}, "r.fifo", sqsrpc.Options{PollWaitSeconds: 1})
	defer d.Shutdown()
	if c, err := New(config.Gitops{Enabled: true, Mode: "worker", RequestQueue: "g.fifo"}, d, env(nil), nil); err != nil || c == nil {
		t.Fatalf("worker: %v %v", c, err)
	} else if _, ok := c.(*sqsClient); !ok {
		t.Fatalf("worker mode gave %T", c)
	}
	// I6: worker mode without the dispatcher fails the start, never the first request with a nil panic
	if c, err := New(config.Gitops{Enabled: true, Mode: "worker", RequestQueue: "g.fifo"}, nil, env(nil), nil); c != nil || err == nil || !strings.Contains(err.Error(), "dispatcher") {
		t.Fatalf("worker without a dispatcher: %v %v", c, err)
	}
	on := config.Gitops{Enabled: true, Mode: "in-process"}
	if c, err := New(on, nil, env(map[string]string{"GITHUB_TOKEN": "t", "GITOPS_REPO": "o/r"}), &http.Client{}); err != nil || c == nil {
		t.Fatalf("in-process: %v %v", c, err)
	} else if _, ok := c.(inProcess); !ok {
		t.Fatalf("in-process mode gave %T", c)
	}
	for name, m := range map[string]map[string]string{"nothing": {}, "no repo": {"GITHUB_TOKEN": "t"}, "no creds": {"GITOPS_REPO": "o/r"}} {
		if c, err := New(on, nil, env(m), nil); c != nil || err == nil || !strings.Contains(err.Error(), "GITOPS_REPO") {
			t.Errorf("%s: %v %v, want a boot error naming GITOPS_REPO", name, c, err)
		}
	}
}
