package gitops

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// MaxLocateTargets: a request with more targets is dropped by the TS message parser as poison.
const MaxLocateTargets = 50

// ResolveEdit is the dry_run / open_pr resolution: it reads the overlay candidates and, when
// the value is only in base and the overlay prefix is known, retries with the base files.
func ResolveEdit(ctx context.Context, t Tree, hr HelmRef, spec ChangeSpec, pathPrefix string) (EditResult, error) {
	files, err := Candidates(ctx, t, pathPrefix)
	if err != nil {
		return EditResult{}, err
	}
	res := Edit(files, hr, spec, nil)
	if res.OK || !res.TryBase || pathPrefix == "" {
		return withOriginal(res, files), nil
	}
	basePrefix, ok := DeriveBasePrefix(pathPrefix)
	if !ok {
		return withOriginal(res, files), nil
	}
	base, err := Candidates(ctx, t, basePrefix)
	if err != nil {
		return EditResult{}, err
	}
	return withOriginal(Edit(files, hr, spec, base), files), nil
}

// withOriginal records the overlay file the edit was computed from.
func withOriginal(res EditResult, files []RepoFile) EditResult {
	if i := slices.IndexFunc(files, func(f RepoFile) bool { return f.Path == res.Path }); res.OK && i >= 0 {
		res.Original = files[i].Content
	}
	return res
}

// Locate answers a locate request: read-only and batched — every target is answered from ONE
// overlay listing and ONE base listing, read fresh (a stale file is a wrong line). Ambiguity is
// a note, never a guess; a declared but different value is drift at its declared line.
func Locate(ctx context.Context, t Tree, req sqsgitops.Request) (sqsgitops.Payload, error) {
	if n := len(req.Targets); n == 0 || n > MaxLocateTargets {
		return sqsgitops.Payload{}, fmt.Errorf("locate takes 1 to %d targets, got %d", MaxLocateTargets, n)
	}
	revision, err := t.Head(ctx)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	overlay, base, err := candidatePair(ctx, t, req.PathPrefix)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	releases := make([]sqsgitops.Release, len(req.Targets))
	for i, tg := range req.Targets {
		releases[i] = locateKeys(overlay, base, tg)
	}
	return sqsgitops.Payload{OK: true, Op: sqsgitops.OpLocate, Revision: revision, Releases: releases}, nil
}

func locateKeys(overlay, base []RepoFile, t sqsgitops.Target) sqsgitops.Release {
	ref := t.Namespace + "/" + t.Name
	out := sqsgitops.Release{Name: t.Name, Namespace: t.Namespace, Files: []sqsgitops.File{}, Notes: []string{}}
	o, b := ofName(overlay, t.Name), ofName(base, t.Name)
	for _, set := range []struct {
		files []RepoFile
		label string
	}{{o, "overlay"}, {b, "base"}} {
		if len(set.files) > 1 {
			out.Notes = append(out.Notes, fmt.Sprintf("ambiguous: %d files define a HelmRelease named `%s` in %s (%s) — not guessing", len(set.files), t.Name, set.label, joinPaths(set.files)))
		}
	}
	if len(o) > 1 {
		return out
	}
	var oFile, bFile *RepoFile
	if len(o) == 1 {
		oFile = &o[0]
		out.Files = append(out.Files, sqsgitops.File{Path: oFile.Path, Role: "overlay"})
	}
	if len(b) == 1 {
		bFile = &b[0]
		out.Files = append(out.Files, sqsgitops.File{Path: bFile.Path, Role: "base"})
	}
	if oFile == nil && bFile == nil {
		out.Notes = append(out.Notes, fmt.Sprintf("no HelmRelease file for `%s` found in the repo", ref))
		return out
	}
	if t.Current.Image != "" {
		locateOne(&out, "image", ref, oFile, bFile, ChangeSpec{Action: "set_image", Changes: change("image", t.Current.Image)}, t.Component)
	}
	if t.Current.Replicas != nil {
		locateOne(&out, "replicas", ref, oFile, bFile, ChangeSpec{Action: "scale", Changes: change("replicas", strconv.Itoa(*t.Current.Replicas))}, t.Component)
	}
	return out
}

func change(field, v string) []sqsgitops.Change {
	return []sqsgitops.Change{{Field: field, From: v, To: v}}
}

// locateOne finds the line holding the RUNNING value (the search the PR flow edits with), or the
// declared line when Git says something else. Overlay first, then base.
func locateOne(out *sqsgitops.Release, what, ref string, oFile, bFile *RepoFile, spec ChangeSpec, comp string) {
	specs, _ := searchSpecs(spec)
	var hit sqsgitops.GitKey
	var amb bool
	for _, f := range []*RepoFile{oFile, bFile} {
		if f == nil {
			continue
		}
		if hit, amb = locateLeaves(scanLeaves(f.Content), f.Path, specs, comp); amb || hit.Line > 0 {
			break
		}
	}
	switch {
	case amb:
		out.Notes = append(out.Notes, fmt.Sprintf("ambiguous: several lines in `%s`'s files could hold its %s — not guessing", ref, what))
	case hit.Line > 0 && what == "image":
		out.Keys.Image = &hit
	case hit.Line > 0:
		out.Keys.Replicas = &hit
	default:
		out.Notes = append(out.Notes, fmt.Sprintf("%s of `%s` is not declared in the overlay or base — the chart default applies", what, ref))
	}
}
