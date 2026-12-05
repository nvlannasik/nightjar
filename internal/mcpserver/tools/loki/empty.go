package loki

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/nvlannasik/nightjar/internal/contracts/tools"
)

// namespaceMatcher: only an exact `namespace="x"` matcher names one namespace. `=~` could match
// several, and saying "namespace X is silent" about a regex would be a guess.
var namespaceMatcher = regexp.MustCompile(`\bnamespace\s*=\s*"([^"]+)"`)

// explainEmptyLogs is utils/loki explainEmptyLogs: what an EMPTY log answer means, a fact about
// the pipeline or the query and never about the workload. The result carries `"noLogLines":true`,
// a contract with the agent's returnedLogLines() (see tools.LokiEmpty).
func explainEmptyLogs(query string, namespacesWithLogs []string) tools.LokiEmpty {
	n := len(namespacesWithLogs)
	if n == 0 {
		return tools.NewLokiEmpty(tools.VerdictPipelineSilent, 0,
			"Loki holds NO log lines from ANY namespace in this window — the log pipeline was not ingesting. "+
				"This empty result is NOT evidence that the workload logged nothing. Read the container's own "+
				"logs with k8s_get_pod_logs (previous: true for a restarted container), and say in the answer that "+
				"Loki was unavailable as a source.")
	}
	var ns string
	if m := namespaceMatcher.FindStringSubmatch(query); m != nil {
		ns = m[1]
	}
	if ns != "" && !slices.Contains(namespacesWithLogs, ns) {
		return tools.NewLokiEmpty(tools.VerdictNamespaceSilent, n,
			fmt.Sprintf("Loki is receiving logs from %d namespace(s) in this window, but none from ", n)+
				fmt.Sprintf("`%s`. Either nothing there wrote to stdout/stderr, the namespace name is wrong, or its containers ", ns)+
				"exited before the shipper picked up their log files — a crash-looping container that dies within "+
				"seconds is the usual case. k8s_get_pod_logs reads the kubelet's copy directly (previous: true for "+
				"a restarted container).")
	}
	including := ""
	if ns != "" {
		including = fmt.Sprintf(" (including from `%s`)", ns)
	}
	return tools.NewLokiEmpty(tools.VerdictNoMatch, n,
		"Loki is ingesting"+including+", but nothing matched this query. That is a "+
			"fact about the selector or the line filter, not proof the event never happened: drop the |= / |~ "+
			"or level filter and widen the selector before concluding the logs are clean.")
}
