package redact

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// Hidden is what a secret's value is shown as. The change timeline compares raw values first, so a changed
// secret is still listed as a change.
const Hidden = "(hidden)"

// Env is a literal env value as it may be shown: hidden under a secret-like name, else through Secrets. A
// reference (secret:<name>/<key>) is a name, not a value: do not pass one.
func Env(name, value string) string {
	if SecretValue(name, value) {
		return Hidden
	}
	return Secrets(value)
}

// Args is a container's command or args, the JSON.stringify of an array, with the value of a secret-like flag
// hidden (both `--password=x` and `"--password","x"`) and the rest through Secrets. Text that is no array
// goes through Secrets whole; an array with nothing to change comes back byte for byte.
func Args(s string) string {
	var list []string
	if json.Unmarshal([]byte(s), &list) != nil {
		return Secrets(s)
	}
	changed, flag := false, "" // flag: the name of a bare secret-like flag whose value may be the next argument
	for i, a := range list {
		v, isFlag := a, strings.HasPrefix(a, "-")
		name, val, eq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch {
		case strings.ContainsAny(a, " \t\n"): // a command line in one argument
			v, flag = hideInLine(Secrets(a)), "" // Secrets first: it would overwrite a hidden value
		case flag != "" && !isFlag:
			if SecretValue(flag, a) {
				v = Hidden
			}
			flag = ""
		case isFlag && eq && SecretValue(name, val):
			v, flag = a[:strings.Index(a, "=")+1]+Hidden, ""
		case isFlag:
			v, flag = Secrets(a), ""
			if !eq {
				flag = name
			}
		default:
			v, flag = Secrets(a), ""
		}
		if v != a {
			list[i], changed = v, true
		}
	}
	if !changed {
		return s
	}
	b, _ := response.Marshal(list)
	return string(b)
}

// lineFlag is a flag and its value inside one string: --flag value, --flag=value, a quoted value included.
var lineFlag = regexp.MustCompile(`(^|\s)(--?[A-Za-z][\w-]*)(=|[ \t]+)("[^"]*"|'[^']*'|[^\s"']+)`)

// hideInLine hides the value of every flag of a command line that SecretValue says holds a secret; a value that is
// itself a flag is no value.
func hideInLine(line string) string {
	return lineFlag.ReplaceAllStringFunc(line, func(m string) string {
		g := lineFlag.FindStringSubmatch(m)
		if strings.HasPrefix(g[4], "-") || !SecretValue(strings.TrimLeft(g[2], "-"), strings.Trim(g[4], `"'`)) {
			return m
		}
		return g[1] + g[2] + g[3] + Hidden
	})
}

// Field is the value of one stored diff field ("<container>.env.<NAME>", "<container>.args", "<container>.command")
// as it may be shown: the rule of Env and Args, for rows stored before they applied it. A reference or an
// absent side stays.
func Field(field, v string) string {
	_, rest, _ := strings.Cut(field, ".")
	switch {
	case rest == "args" || rest == "command":
		return Args(v)
	case strings.HasPrefix(rest, "env."):
		for _, p := range []string{"secret:", "configmap:", "field:", "(none)", "(from source)"} {
			if strings.HasPrefix(v, p) {
				return v
			}
		}
		return Env(strings.TrimPrefix(rest, "env."), v)
	}
	return v
}

// Masked: a diff field's value that is no longer the real one (hidden, redacted, or a real secret of a row
// stored before the rule), so nothing can wait for it or compare it with the live object.
func Masked(field, v string) bool {
	return strings.Contains(v, Hidden) || strings.Contains(v, "[REDACTED") || Field(field, v) != v
}
