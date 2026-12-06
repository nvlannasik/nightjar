// Package k8s ports devops-mcp-server/src/tools/kubernetes: the client, the write guardrails and
// the helpers the Kubernetes tool families share. The tools themselves live in sub-packages.
package k8s

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// Clients are the Kubernetes API clients every tool shares.
type Clients struct {
	Kube      kubernetes.Interface
	Dynamic   dynamic.Interface
	Discovery discovery.DiscoveryInterface
	err       error // why the clients could not be built; every call then fails with it
}

// NewClients builds the clients from K8S_AUTH_MODE: "incluster" (the pod's service account) or a
// kubeconfig file (K8S_KUBECONFIG_PATH, "~" read as $HOME, as client.ts does).
func NewClients(cfg mcpserver.Config) (*Clients, error) {
	rc, err := restConfig(cfg)
	if err != nil {
		return nil, err
	}
	return FromREST(rc)
}

func restConfig(cfg mcpserver.Config) (*rest.Config, error) {
	if cfg.K8sAuthMode == "incluster" {
		return rest.InClusterConfig()
	}
	path := strings.Replace(cfg.KubeconfigPath, "~", os.Getenv("HOME"), 1)
	rules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: path}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{}).ClientConfig()
}

// FromREST builds the clients from an explicit rest config (tests point it at an httptest server).
func FromREST(rc *rest.Config) (*Clients, error) {
	rc = rest.CopyConfig(rc)
	// client-node has no client-side rate limit; client-go's default (5 qps) would make a
	// multi-call tool crawl.
	rc.QPS, rc.Burst = 50, 100
	// client-go prints API warnings ("v1 Endpoints is deprecated") as plain klog lines on stderr,
	// which the JSON log stream cannot parse; client-node dropped them.
	rc.WarningHandler = rest.NoWarnings{}
	// client-node never retries; client-go retries a 429 or a 5xx that carries Retry-After (up to 10
	// times), and a write the apiserver answered 500 + Retry-After may already have committed.
	// Dropping the header from every answer turns the retry path off for every client built here.
	prev := rc.WrapTransport
	rc.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
		if prev != nil {
			rt = prev(rt)
		}
		// The span wraps the stripper; client-go still sees the answer without Retry-After.
		return telemetry.Transport(noRetryAfter{rt})
	}
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("kubernetes client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("dynamic client: %w", err)
	}
	return &Clients{Kube: kube, Dynamic: dyn, Discovery: kube.Discovery()}, nil
}

// Unavailable is the Clients of a server whose Kubernetes configuration could not be loaded.
// client.ts built its client on the first call, so a missing kubeconfig failed that call and the
// server kept serving every other tool; this does the same, per call.
func Unavailable(err error) *Clients { return &Clients{err: err} }

// Ready is nil when the clients work, else the reason they could not be built.
func (c *Clients) Ready() error {
	if c == nil {
		return errors.New("kubernetes client not configured")
	}
	return c.err
}

// Raw is the REST client for GETs by absolute path (the one reader for kinds without a typed API).
func (c *Clients) Raw() rest.Interface { return c.Kube.CoreV1().RESTClient() }

// noRetryAfter removes Retry-After from every response so client-go sends each request once.
type noRetryAfter struct{ next http.RoundTripper }

func (n noRetryAfter) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := n.next.RoundTrip(r)
	if resp != nil {
		resp.Header.Del("Retry-After")
	}
	return resp, err
}
