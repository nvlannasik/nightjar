// Package bench holds the benchmark's committed score history. The Go runner appends to the file; the
// dashboard reads it from the binary, so what it shows is the history as of the image.
package bench

import _ "embed"

// History is results/history.jsonl, one JSON run per line, oldest first.
//
//go:embed results/history.jsonl
var History []byte
