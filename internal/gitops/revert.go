package gitops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// revertEdit is one file restored to the commit's parent. headSHA is the HEAD blob sha read
// during the clean-revert check, never re-read: a fresh sha at write time could belong to a
// commit that landed in between, and GitHub's precondition would then let the write overwrite it.
type revertEdit struct{ path, head, parent, headSHA string }

// readAt is ReadFile where "absent at that ref" is a result, not an error.
func (h *Handler) readAt(ctx context.Context, path, ref string) (content, sha string, found bool, err error) {
	content, sha, err = h.repo.ReadFile(ctx, path, ref)
	if errors.Is(err, ErrNotFound) {
		return "", "", false, nil
	}
	return content, sha, err == nil, err
}

// revert restores a HelmRelease's files to `sha`'s parent, only when the revert is clean: every
// touched file reads the same at HEAD as at `sha`, or a later commit changed it and restoring
// the parent would undo that one too. Always reads fresh, never the history memo.
func (h *Handler) revert(ctx context.Context, req sqsgitops.Request) (sqsgitops.Payload, error) {
	short := cutUTF16(req.SHA, 7)
	hr := *req.HelmRelease
	res, err := Resolve(ctx, h.repo, hr, req.PathPrefix)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	info, err := h.repo.CommitInfo(ctx, req.SHA)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	// info.Parent is the FIRST parent: like `git revert -m 1`, a merge undoes what the merged
	// branch changed, not what mainline already had.
	if info.Parent == "" {
		return refusal(fmt.Sprintf("commit %s has no parent (a root commit) — nothing to revert to", short)), nil
	}
	touched := slices.DeleteFunc(uniquePaths(res.Overlay, res.Base), func(p string) bool { return !slices.Contains(info.Files, p) })
	if len(touched) == 0 {
		return refusal(fmt.Sprintf("commit %s does not touch HelmRelease `%s`'s files", short, hr.Name)), nil
	}
	edits := make([]revertEdit, 0, len(touched))
	for _, p := range touched {
		e, reason, err := h.cleanEdit(ctx, p, req.SHA, short, info)
		if err != nil || reason != "" {
			return refusal(reason), err
		}
		edits = append(edits, e)
	}
	paths := make([]string, len(edits))
	diffs := make([]string, len(edits))
	for i, e := range edits {
		paths[i], diffs[i] = e.path, fileDiff(e.path, e.head, e.parent)
	}
	if req.DryRun != nil && *req.DryRun {
		return sqsgitops.Payload{OK: true, Op: sqsgitops.OpRevertPR, DryRun: new(true), Paths: paths, Diff: strings.Join(diffs, "\n")}, nil
	}
	return h.openRevert(ctx, req, short, info, edits, paths)
}

// cleanEdit checks one touched file; a non-empty reason is the refusal.
func (h *Handler) cleanEdit(ctx context.Context, path, sha, short string, info CommitInfo) (revertEdit, string, error) {
	head, headSHA, found, err := h.readAt(ctx, path, "")
	if err != nil {
		return revertEdit{}, "", err
	}
	if !found {
		return revertEdit{}, fmt.Sprintf("not a clean revert: %s no longer exists", path), nil
	}
	atSha, _, atFound, err := h.readAt(ctx, path, sha)
	if err != nil {
		return revertEdit{}, "", err
	}
	if !atFound || head != atSha {
		return revertEdit{}, h.changedAfter(ctx, path, sha, short, info.Date), nil
	}
	parent, _, parentFound, err := h.readAt(ctx, path, info.Parent)
	if err != nil {
		return revertEdit{}, "", err
	}
	switch {
	case !parentFound:
		return revertEdit{}, fmt.Sprintf("not a clean revert: %s was created by %s (no file deletes)", path, short), nil
	case parent == head:
		return revertEdit{}, fmt.Sprintf("nothing to revert: %s already reads as before %s", path, short), nil
	}
	return revertEdit{path, head, parent, headSHA}, "", nil
}

// changedAfter words the refusal, naming the later commit when one can be found.
func (h *Handler) changedAfter(ctx context.Context, path, sha, short, date string) string {
	since, _ := parseSince(date) // zero when the commit has no date: the window is then open
	later, _ := h.repo.CommitsForPaths(ctx, []string{path}, since)
	by := ""
	for _, c := range later {
		if c.SHA != sha {
			by = fmt.Sprintf(" (by %s)", cutUTF16(c.SHA, 7))
			break
		}
	}
	return fmt.Sprintf("not a clean revert: %s changed after %s%s", path, short, by)
}

func (h *Handler) openRevert(ctx context.Context, req sqsgitops.Request, short string, info CommitInfo, edits []revertEdit, paths []string) (sqsgitops.Payload, error) {
	hr := req.HelmRelease
	first, _, _ := strings.Cut(info.Message, "\n")
	title := fmt.Sprintf("Revert %s: %s", short, cutUTF16(first, 80))
	branch := fmt.Sprintf("revert/%s-%s-%s", slug(hr.Name), short, cutUTF16(req.RequestID, 8))
	files := make(map[string]FileEdit, len(edits))
	for _, e := range edits {
		files[e.path] = FileEdit{Content: e.parent, SHA: e.headSHA}
	}
	slog.Info("gitops revert_pr", "requestId", req.RequestID, "branch", branch, "files", paths)
	url, err := h.repo.OpenPR(ctx, branch, title, revertBody(req), files)
	if err != nil {
		return sqsgitops.Payload{}, err
	}
	return sqsgitops.Payload{OK: true, Op: sqsgitops.OpRevertPR, DryRun: new(false), Paths: paths, PRURL: url}, nil
}

func revertBody(req sqsgitops.Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Reverts %s for HelmRelease `%s/%s`.", req.SHA, req.HelmRelease.Namespace, req.HelmRelease.Name)
	if inc := req.Incident; inc != nil {
		if inc.Summary != "" {
			b.WriteString("\nIncident: " + inc.Summary)
		}
		if inc.ThreadURL != "" {
			b.WriteString("\nThread: " + inc.ThreadURL)
		}
	}
	if c := checksSection(req.Incident); c != "" {
		b.WriteString("\n" + c)
	}
	b.WriteString("\n\n_Proposed by the **DevOps AI agent** from the incident's change timeline. Review & merge to apply — Flux reconciles the cluster after merge._")
	return b.String()
}

// fileDiff is a whole-file line diff for the card: release files are small, so trimming the
// common prefix and suffix is enough.
func fileDiff(path, from, to string) string {
	a, b := strings.Split(from, "\n"), strings.Split(to, "\n")
	s := 0
	for s < len(a) && s < len(b) && a[s] == b[s] {
		s++
	}
	e := 0
	for e < len(a)-s && e < len(b)-s && a[len(a)-1-e] == b[len(b)-1-e] {
		e++
	}
	out := []string{"--- a/" + path, "+++ b/" + path, fmt.Sprintf("@@ line %d @@", s+1)}
	for _, l := range a[s : len(a)-e] {
		out = append(out, "-"+l)
	}
	for _, l := range b[s : len(b)-e] {
		out = append(out, "+"+l)
	}
	return strings.Join(out, "\n")
}
