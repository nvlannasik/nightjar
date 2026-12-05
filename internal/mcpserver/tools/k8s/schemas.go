package k8s

import (
	"fmt"
	"regexp"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Namespace is NS.parse(input).namespace: "default" when the key is omitted. An empty string
// stays empty, as zod's default() only fills an absent key.
func Namespace(a mcpserver.Args) string {
	if _, ok := a["namespace"]; !ok {
		return "default"
	}
	return a.Str("namespace")
}

// Optional is blankToUndefined(z.string().regex(re).optional()): an optional argument a model
// fills with "" instead of omitting. "" reads as absent (returned as ""), so a model's spelling of
// "not applicable" is not a ZodError; a real value is validated exactly as before, and whitespace
// is a typo, not blank.
func Optional(a mcpserver.Args, key string, re *regexp.Regexp) (string, error) {
	return Pattern(a, key, re, "")
}

// Pattern is blankToUndefined(z.string().regex(re).default(def)): "" or absent gives def.
func Pattern(a mcpserver.Args, key string, re *regexp.Regexp, def string) (string, error) {
	v := a.Str(key)
	if v == "" {
		return def, nil
	}
	if !re.MatchString(v) {
		return "", &mcpserver.ValidationError{Msg: fmt.Sprintf("%s: Invalid string: must match pattern %s", key, re)}
	}
	return v, nil
}
