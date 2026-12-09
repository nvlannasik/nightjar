package llm

import "github.com/nvlannasik/nightjar/pkg/jsstr"

// jsNumber is JS Number(s) for a string: ok=false is NaN.
func jsNumber(s string) (float64, bool) { return jsstr.ToNumber(s) }

// jsQuote is JSON.stringify(string): no HTML escaping, and U+2028/2029 left raw.
func jsQuote(s string) string { return jsstr.Quote(s) }
