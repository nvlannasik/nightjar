// Package gitops finds a HelmRelease's files in a GitOps repository, locates the YAML key holding
// a running value and detects drift. Shared: the worker serves it over SQS (private GitHub
// Enterprise), the agent calls it in-process (public GitHub). Port of the worker's
// src/gitops/resolve.ts; edits are line-level text edits, never a re-serialised document.
package gitops

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

// Tree is read access to one GitOps repository branch (implemented over GitHub by Task 7).
type Tree interface {
	// List returns the YAML file paths under prefix; "" means the configured default prefix.
	List(ctx context.Context, prefix string) ([]string, error)
	// Read returns one file; ref "" means the configured branch.
	Read(ctx context.Context, path, ref string) (string, error)
	// Head returns the configured branch's head commit (the revision `locate` read).
	Head(ctx context.Context) (string, error)
}

// RepoFile is one repository file with its content.
type RepoFile struct{ Path, Content string }

// Resolved is the HelmRelease's own files: those whose metadata.name matches, in the overlay
// prefix and in the base prefix derived from it. More than one in a set is an ambiguity the
// caller refuses on.
type Resolved struct{ Overlay, Base []RepoFile }

var releaseLike = regexp.MustCompile(`(?i)(^|/)[^/]*(release|helmrelease)[^/]*\.ya?ml$`)

const readConcurrency = 8

// Candidates lists prefix, narrows to release-like YAML files (all YAML when none match) and
// reads them fresh, at most readConcurrency at a time. Never nil on success.
func Candidates(ctx context.Context, t Tree, prefix string) ([]RepoFile, error) {
	all, err := t.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	chosen := make([]string, 0, len(all))
	for _, p := range all {
		if releaseLike.MatchString(p) {
			chosen = append(chosen, p)
		}
	}
	if len(chosen) == 0 {
		chosen = all
	}
	out := make([]RepoFile, len(chosen))
	errs := make([]error, len(chosen))
	sem := make(chan struct{}, readConcurrency)
	var wg sync.WaitGroup
	for i, p := range chosen {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			c, err := t.Read(ctx, p, "")
			out[i], errs[i] = RepoFile{Path: p, Content: c}, err
		}()
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// Resolve finds the files defining hr in pathPrefix and in the base prefix derived from it.
func Resolve(ctx context.Context, t Tree, hr HelmRef, pathPrefix string) (Resolved, error) {
	over, base, err := candidatePair(ctx, t, pathPrefix)
	if err != nil {
		return Resolved{}, err
	}
	return Resolved{Overlay: ofName(over, hr.Name), Base: ofName(base, hr.Name)}, nil
}

// candidatePair reads the overlay and (when derivable) base candidates in parallel.
func candidatePair(ctx context.Context, t Tree, pathPrefix string) (over, base []RepoFile, err error) {
	basePrefix, hasBase := "", false
	if pathPrefix != "" {
		basePrefix, hasBase = DeriveBasePrefix(pathPrefix)
	}
	var baseErr error
	var wg sync.WaitGroup
	if hasBase {
		wg.Add(1)
		go func() {
			defer wg.Done()
			base, baseErr = Candidates(ctx, t, basePrefix)
		}()
	}
	over, err = Candidates(ctx, t, pathPrefix)
	wg.Wait()
	return over, base, errors.Join(err, baseErr)
}

func ofName(files []RepoFile, name string) []RepoFile {
	out := []RepoFile{}
	for _, f := range files {
		if IsHelmReleaseFile(f.Content, name) {
			out = append(out, f)
		}
	}
	return out
}

var kindHelmRelease = regexp.MustCompile(`(?m)^\s*kind:\s*HelmRelease\s*$`)

// IsHelmReleaseFile reports whether content holds a document of kind HelmRelease whose
// metadata.name is name. Parsed, not line-matched: loadgen's values carry `name: "storefront"`
// and a line match read that as a second HelmRelease (live 2026-10-09). The namespace is not
// matched on purpose. An unparseable document is not a match.
func IsHelmReleaseFile(content, name string) bool {
	if !kindHelmRelease.MatchString(content) {
		return false
	}
	dec := yaml.NewDecoder(strings.NewReader(content))
	for {
		var o struct {
			Kind     any `yaml:"kind"`
			Metadata struct {
				Name any `yaml:"name"`
			} `yaml:"metadata"`
		}
		err := dec.Decode(&o)
		if errors.Is(err, io.EOF) || err != nil {
			return false // a document that fails to parse ends the stream
		}
		if o.Kind == "HelmRelease" && o.Metadata.Name == name {
			return true
		}
	}
}

// TagOf is the image tag: the part after the last ':' with any @digest stripped; "" and false
// when the ref carries no tag.
func TagOf(ref string) (string, bool) {
	noDigest, _, _ := strings.Cut(ref, "@")
	i := strings.LastIndex(noDigest, ":")
	if i == -1 || i == len(noDigest)-1 {
		return "", false
	}
	return noDigest[i+1:], true
}

// DeriveBasePrefix maps an overlay prefix (apps/dev/systems) to its base (apps/base/systems):
// the env segment (2nd) becomes "base". False when the shape does not fit.
func DeriveBasePrefix(overlayPrefix string) (string, bool) {
	parts := strings.Split(strings.TrimRight(overlayPrefix, "/"), "/")
	if len(parts) < 2 || parts[1] == "base" {
		return "", false
	}
	parts[1] = "base"
	return strings.Join(parts, "/"), true
}

// decodeDocs parses every document of content into nodes; it stops at the first error.
func decodeDocs(content string) []*yaml.Node {
	var out []*yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader([]byte(content)))
	for {
		var n yaml.Node
		if err := dec.Decode(&n); err != nil {
			return out
		}
		if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
			out = append(out, n.Content[0])
		}
	}
}
