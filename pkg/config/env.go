// Package config reads environment variables with the TypeScript server's semantics.
package config

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
)

// String returns the variable, or def when unset or empty.
func String(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Int returns the variable as an int, or def when unset or unparsable (the latter warns).
func Int(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		slog.Warn("invalid integer in environment, using default", "key", key, "default", def)
		return def
	}
	return n
}

// Bool is true only for the exact string "true".
func Bool(key string) bool { return os.Getenv(key) == "true" }

// List splits a comma-separated variable, trimming and dropping empty items.
func List(key string) []string {
	out := []string{}
	for _, p := range strings.Split(os.Getenv(key), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
