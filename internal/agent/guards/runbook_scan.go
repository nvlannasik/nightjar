package guards

import (
	"regexp"
	"strings"
)

// What the Runbook filter understands of one command line: not a shell (no expansion, no here-docs,
// no aliases), so whatever it cannot place fails closed.

// ScanCommand is one command line the way a POSIX shell would split it into a pipeline: the
// segments between unquoted `|`, and whether anything could chain, redirect or substitute. Single
// quotes make everything literal; double quotes still run `$(…)` and backticks, so those are unsafe
// anywhere outside single quotes. An unterminated quote is unsafe too — the shell would read on.
func ScanCommand(cmd string) (segments []string, unsafe bool) {
	var quote byte
	start := 0
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '`' || (c == '$' && at(cmd, i+1) == '('):
			unsafe = true
		case c == '\\':
			i++ // the next character is literal, in or out of double quotes
		case quote == '"':
			if c == '"' {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ';' || c == '&' || c == '<' || c == '>':
			unsafe = true
		case c == '|' && at(cmd, i+1) == '|':
			unsafe = true
			i++
		case c == '|':
			segments = append(segments, jsTrim(cmd[start:i]))
			start = i + 1
		}
	}
	segments = append(segments, jsTrim(cmd[start:]))
	return segments, unsafe || quote != 0
}

// at is s[i], or 0 past the end.
func at(s string, i int) byte {
	if i < 0 || i >= len(s) {
		return 0
	}
	return s[i]
}

// Flags that may precede the verb, all of which take a value. Anything else ahead of the verb is
// refused: treating an unknown flag as valueless is how `kubectl --request-timeout get delete ns
// prod` would read `get` as the verb while kubectl runs `delete`.
type tool struct {
	flags map[string]bool
	reads func(verb, sub string) bool
}

func in(v string, set ...string) bool {
	for _, s := range set {
		if s == v {
			return true
		}
	}
	return false
}

var cliTools = map[string]tool{
	"kubectl": {
		flags: map[string]bool{"-n": true, "--namespace": true, "--context": true, "--kubeconfig": true},
		reads: func(v, sub string) bool {
			return in(v, "get", "describe", "logs", "top", "events", "explain", "api-resources", "version", "cluster-info", "diff", "wait") ||
				(v == "rollout" && (sub == "status" || sub == "history")) || (v == "auth" && sub == "can-i")
		},
	},
	"helm": {
		flags: map[string]bool{"-n": true, "--namespace": true, "--kube-context": true, "--kubeconfig": true},
		reads: func(v, _ string) bool { return in(v, "list", "ls", "status", "history", "get", "show") },
	},
	"flux": {
		flags: map[string]bool{"-n": true, "--namespace": true, "--context": true, "--kubeconfig": true},
		reads: func(v, _ string) bool {
			return in(v, "get", "logs", "tree", "trace", "events", "stats", "check", "diff", "version")
		},
	},
}

// What a read may be piped into. No sed/awk: both can execute.
var filters = map[string]bool{"grep": true, "egrep": true, "head": true, "tail": true, "jq": true, "sort": true, "uniq": true, "wc": true, "less": true, "column": true}

var (
	sortOutFlag = regexp.MustCompile(`^-[a-zA-Z]*o`)
	jctlFlag    = regexp.MustCompile(`^--(vacuum|rotate|flush|sync|relinquish-var|smart-relinquish-var|update-catalog|setup-keys)`)
	dmesgShort  = regexp.MustCompile(`^-[a-zA-Z]*[cCDEn]`)
	dmesgLong   = regexp.MustCompile(`^--(clear|read-clear|console-off|console-on|console-level)`)
	ssKill      = regexp.MustCompile(`^-[a-zA-Z]*K`)
)

// filterWrites: a filter reads, except where it can name an output file (`sort -o FILE`, `uniq IN OUT`).
func filterWrites(p []string) bool {
	if len(p) == 0 {
		return false
	}
	rest := p[1:]
	switch p[0] {
	case "sort":
		for _, t := range rest {
			if sortOutFlag.MatchString(t) || strings.HasPrefix(t, "--output") {
				return true
			}
		}
	case "uniq":
		n := 0
		for _, t := range rest {
			if !strings.HasPrefix(t, "-") {
				n++
			}
		}
		return n > 1
	}
	return false
}

// firstWord is the first argument that is not a flag, "" when there is none.
func firstWord(args []string) string {
	for _, t := range args {
		if !strings.HasPrefix(t, "-") {
			return t
		}
	}
	return ""
}

func none(args []string, re ...*regexp.Regexp) bool {
	for _, t := range args {
		for _, r := range re {
			if r.MatchString(t) {
				return false
			}
		}
	}
	return true
}

func always([]string) bool { return true }

// hostReads: read-only commands on the HOST. Each is a read only: the flags and subcommands that
// change something are refused (journalctl --vacuum-*, systemctl restart, dmesg -C, crictl rm,
// etcdctl del/defrag, ss -K). A map lookup on a command name never finds a Go builtin.
var hostReads = map[string]func([]string) bool{
	"journalctl": func(a []string) bool { return none(a, jctlFlag) },
	"systemctl": func(a []string) bool {
		return in(firstWord(a), "status", "show", "cat", "is-active", "is-enabled", "is-failed", "list-units", "list-unit-files", "list-timers", "list-dependencies")
	},
	"dmesg": func(a []string) bool { return none(a, dmesgShort, dmesgLong) },
	"crictl": func(a []string) bool {
		return in(firstWord(a), "ps", "pods", "images", "img", "logs", "inspect", "inspectp", "inspecti", "stats", "statsp", "info", "version")
	},
	"etcdctl": etcdctlReads,
	"ss": func(a []string) bool {
		for _, t := range a {
			if t == "--kill" || ssKill.MatchString(t) {
				return false
			}
		}
		return true
	},
	"sort": func(a []string) bool { return !filterWrites(append([]string{"sort"}, a...)) },
	"uniq": func(a []string) bool { return !filterWrites(append([]string{"uniq"}, a...)) },
}

func init() {
	for _, c := range []string{"df", "du", "free", "uptime", "vmstat", "iostat", "lsblk", "findmnt", "uname", "ps", "grep", "egrep", "head", "tail", "jq", "wc", "less", "column"} {
		hostReads[c] = always
	}
}

func etcdctlReads(a []string) bool {
	var words []string
	for _, t := range a {
		if !strings.HasPrefix(t, "-") {
			words = append(words, t)
		}
	}
	for len(words) < 2 {
		words = append(words, "")
	}
	w0, w1 := words[0], words[1]
	return (w0 == "endpoint" && (w1 == "health" || w1 == "status")) || ((w0 == "member" || w0 == "alarm") && w1 == "list") || w0 == "version"
}

// startsWithHostCommand: does this text start with a host command (after an optional `sudo`), i.e.
// is it a command, not prose?
func startsWithHostCommand(text string) bool {
	words := splitWS(jsTrim(text))
	w := words[0]
	if w == "sudo" {
		w = ""
		if len(words) > 1 {
			w = words[1]
		}
	}
	_, ok := hostReads[w]
	return ok
}

// ReadOnlyCommand: is this one command line a read, against the allowlist above.
func ReadOnlyCommand(line string) bool {
	cmd := dollarPrompt.ReplaceAllString(jsTrim(line), "")
	segments, unsafe := ScanCommand(cmd)
	if unsafe {
		return false
	}
	head := splitWS(segments[0])
	for _, s := range segments[1:] {
		p := splitWS(s)
		if !filters[p[0]] || filterWrites(p) {
			return false
		}
	}
	// A bare `sudo` may lead — a host read often needs it. An option of sudo's own (`-u`) is then the
	// command name and fails every lookup below.
	if head[0] == "sudo" {
		head = head[1:]
	}
	if len(head) == 0 {
		return false
	}
	if host, ok := hostReads[head[0]]; ok {
		return host(head[1:])
	}
	t, ok := cliTools[head[0]]
	if !ok {
		return false
	}
	i := 1
	for i < len(head) && strings.HasPrefix(head[i], "-") {
		name, _, hasValue := strings.Cut(head[i], "=")
		if !t.flags[name] {
			return false
		}
		if hasValue {
			i++
		} else {
			i += 2
		}
	}
	if i >= len(head) || head[i] == "" {
		return false
	}
	return t.reads(head[i], firstWord(head[min(i+1, len(head)):]))
}

var dollarPrompt = regexp.MustCompile(`^\$` + sp + `+`)
