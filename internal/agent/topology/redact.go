package topology

import "github.com/nvlannasik/nightjar/pkg/redact"

const notConfigured = "not configured"

// Redact is redact.URL: the one redaction in the codebase.
func Redact(raw string) string { return redact.URL(raw) }
