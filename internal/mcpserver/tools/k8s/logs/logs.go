package logs

import (
	"context"
	"io"
	"regexp"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Tools returns k8s_get_pod_logs.
func Tools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool { return []mcpserver.Tool{podLogs(c)} }

// mustNameContainer is the exact refusal Kubernetes gives for an unnamed container on a
// multi-container pod.
var mustNameContainer = regexp.MustCompile(`(?i)a container name must be specified`)

type plainLogs struct {
	Logs string `json:"logs"`
}

type pickedLogs struct {
	Container       string   `json:"container"`
	PickedBecause   string   `json:"pickedBecause"`
	OtherContainers []string `json:"otherContainers"`
	InitContainers  []string `json:"initContainers,omitempty"`
	Logs            string   `json:"logs"`
}

type logArgs struct {
	pod, ns, container string
	tail               int64
	previous           bool
	since              *int64
}

func parseArgs(a mcpserver.Args) (logArgs, error) {
	l := logArgs{pod: a.Str("pod_name"), ns: k8s.Namespace(a), container: a.Str("container"), tail: 100} // "" is a model saying "whichever"
	if l.pod == "" {
		return l, &mcpserver.ValidationError{Msg: "pod_name: Too small: expected string to have >=1 characters"}
	}
	tail, err := mcpserver.PositiveInt(a, "tail_lines", 100)
	if err != nil {
		return l, err
	}
	since, err := mcpserver.PositiveInt(a, "since_seconds", 0)
	if err != nil {
		return l, err
	}
	l.tail = int64(tail)
	if since > 0 {
		l.since = new(int64(since))
	}
	l.previous, _ = a.Bool("previous")
	return l, nil
}

func (l logArgs) read(ctx context.Context, kc kubernetes.Interface, container string) (string, error) {
	opts := &corev1.PodLogOptions{Container: container, TailLines: &l.tail, Previous: l.previous, SinceSeconds: l.since}
	// Stream, not DoRaw: only Stream turns an error answer into the API's own Status message.
	body, err := kc.CoreV1().Pods(l.ns).GetLogs(l.pod, opts).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer body.Close()
	b, err := io.ReadAll(body)
	return string(b), err
}

func podLogs(c *k8s.Clients) mcpserver.Tool {
	label := func(a mcpserver.Args) string { return "Failed to get logs for pod " + a.Str("pod_name") }
	return k8s.DefNSL(c, "k8s_get_pod_logs", label,
		func(a mcpserver.Args) string { return k8s.Path("/api/v1", "pods/"+a.Str("pod_name")+"/log")(a) }, func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			l, err := parseArgs(a)
			if err != nil {
				return nil, err
			}
			if l.container != "" {
				logs, err := l.read(ctx, kc, l.container)
				return plainLogs{logs}, err
			}
			// Try the plain call first: a single-container pod, most of them, pays nothing for this.
			logs, err := l.read(ctx, kc, "")
			if err == nil {
				return plainLogs{logs}, nil
			}
			if !mustNameContainer.MatchString(err.Error()) {
				return nil, err
			}
			pod, perr := kc.CoreV1().Pods(l.ns).Get(ctx, l.pod, metav1.GetOptions{})
			if perr != nil {
				return nil, perr
			}
			p := pickContainer(pod, l.previous)
			if p == nil {
				return nil, err
			}
			if logs, err = l.read(ctx, kc, p.container); err != nil {
				return nil, err
			}
			return pickedLogs{p.container, p.because, p.otherContainers, p.initContainers, logs}, nil
		})
}
