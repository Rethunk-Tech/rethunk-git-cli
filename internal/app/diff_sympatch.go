package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	udiff "github.com/aymanbagabas/go-udiff"

	diffpkg "github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/synth"
)

// symPatchWriter returns the -p writer for a symbol-filtered diff: the patch
// between each file's base blob and the blob `rgit commit FILE:SYMBOL` would
// stage (internal/synth), so what is shown is what would be committed. It
// returns nil when the scope or targets are not ones commit stages from the
// worktree, leaving the patch to git. Planning happens at write time, after
// diffpkg.Run has already validated every anchor.
func (f *diffFlags) symPatchWriter(ctx context.Context, repo *gitx.Repo, root string, opts diffpkg.Options) func(io.Writer) error {
	if len(opts.Syms) == 0 || len(opts.Files) > 0 || len(opts.RevPaths) > 0 {
		return nil
	}
	if f.staged || f.rangeFlag != "" || opts.PositionalRange != "" || len(opts.Revisions) > 0 {
		return f.symHunkWriter(ctx, repo, root, opts)
	}
	targets := make([]synth.Target, len(opts.Syms))
	for i, s := range opts.Syms {
		targets[i] = synth.AnchorTarget(s.File, s.Name)
	}
	// The unstaged scope compares the index with the worktree, so symbols
	// are spliced into the index blob, as `commit --include` does.
	planner := synth.PlanStage
	if f.unstaged {
		planner = synth.PlanStageOnIndex
	}
	lines := 3
	if f.unifiedSet {
		lines = f.unified
	}
	return func(w io.Writer) error {
		plan, err := planner(ctx, repo, root, targets)
		if err != nil {
			return err
		}
		for _, b := range plan.Blobs() {
			if err := writeBlobPatch(w, b, lines); err != nil {
				return err
			}
		}
		return nil
	}
}

// writeBlobPatch writes one file's patch in git's unified shape.
func writeBlobPatch(w io.Writer, b synth.FileBlob, contextLines int) error {
	oldLabel, newLabel := "a/"+b.Path, "b/"+b.Path
	if b.Created {
		oldLabel = "/dev/null"
	}
	if b.Deleted {
		newLabel = "/dev/null"
	}
	edits := udiff.Lines(string(b.Old), string(b.New))
	body, err := udiff.ToUnified(oldLabel, newLabel, string(b.Old), edits, contextLines)
	if err != nil {
		return fmt.Errorf("patch %s: %w", b.Path, err)
	}
	if body == "" {
		return nil
	}
	_, err = fmt.Fprintf(w, "diff --git a/%s b/%s\n%s", b.Path, b.Path, body)
	return err
}

// symSides names the two sides a --staged, range or revision scope compares:
// a revision, or "" for the index; newWorktree reads the new side from disk.
type symSides struct {
	oldRev, newRev string
	newWorktree    bool
}

func (f *diffFlags) symSides(ctx context.Context, repo *gitx.Repo, opts diffpkg.Options) (symSides, error) {
	if f.staged {
		base, err := repo.CommittableBase(ctx)
		return symSides{oldRev: base}, err
	}
	token := f.rangeFlag
	if opts.PositionalRange != "" {
		token = opts.PositionalRange
	}
	if token == "" {
		if len(opts.Revisions) == 2 {
			return symSides{oldRev: opts.Revisions[0], newRev: opts.Revisions[1]}, nil
		}
		return symSides{oldRev: opts.Revisions[0], newWorktree: true}, nil
	}
	end := func(s string) string {
		if s == "" {
			return "HEAD"
		}
		return s
	}
	if a, b, ok := strings.Cut(token, "..."); ok {
		a, b = end(a), end(b)
		base, found, err := repo.MergeBase(ctx, a, b)
		if err == nil && !found {
			err = fmt.Errorf("no merge base between %q and %q", a, b)
		}
		return symSides{oldRev: base, newRev: b}, err
	}
	if a, b, ok := strings.Cut(token, ".."); ok {
		return symSides{oldRev: end(a), newRev: end(b)}, nil
	}
	return symSides{oldRev: token, newWorktree: true}, nil
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// symHunkWriter is symPatchWriter's path for the scopes with no synthesized
// blob (--staged, ranges, revisions): git's own patch, cut to the hunks that
// overlap a named symbol's extent. A symbol present in the new blob is
// matched against hunks' new-side lines, a deleted one against old-side lines.
func (f *diffFlags) symHunkWriter(ctx context.Context, repo *gitx.Repo, root string, opts diffpkg.Options) func(io.Writer) error {
	lines := 3
	if f.unifiedSet {
		lines = f.unified
	}
	return func(w io.Writer) error {
		sides, err := f.symSides(ctx, repo, opts)
		if err != nil {
			return err
		}
		ignoreCase, err := repo.IgnoreCase(ctx)
		if err != nil {
			return err
		}
		newExt, oldExt := map[string][]symSpan{}, map[string][]symSpan{}
		for _, s := range opts.Syms {
			lang, ok, _, err := resolve.LanguageForPathFolding(root, s.File, ignoreCase, resolve.FirstShebangSample())
			if err != nil || !ok {
				return err
			}
			if err := sides.collect(ctx, repo, root, lang, s, newExt, oldExt); err != nil {
				return err
			}
		}
		scope, err := diffpkg.ResolveScope(ctx, repo, opts)
		if err != nil {
			return err
		}
		files := make([]string, 0, len(opts.Syms))
		for _, s := range opts.Syms {
			files = append(files, s.File)
		}
		args := slices.Concat(opts.ExtraDiffArgs, []string{"--no-color", "-U" + strconv.Itoa(lines)}, scope.NumstatArgs, []string{"--"}, files)
		patch, err := repo.DiffPatch(ctx, args...)
		if err != nil {
			return err
		}
		return filterHunks(w, patch, func(file string, oldStart, oldN, newStart, newN int) bool {
			return slices.ContainsFunc(newExt[file], func(r symSpan) bool { return overlaps(newStart, newN, r) }) ||
				slices.ContainsFunc(oldExt[file], func(r symSpan) bool { return overlaps(oldStart, oldN, r) })
		})
	}
}

type symSpan struct{ start, end int }

// collect records s's extent lines: on the new side when the symbol exists
// there, otherwise (deleted) on the old side.
func (sides symSides) collect(ctx context.Context, repo *gitx.Repo, root string, lang resolve.Language, s diffpkg.SymRef, newExt, oldExt map[string][]symSpan) error {
	for _, side := range []struct {
		isNew bool
		dst   map[string][]symSpan
	}{{true, newExt}, {false, oldExt}} {
		src, exists, err := sides.read(ctx, repo, root, s.File, side.isNew)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if r, err := resolve.ResolveContext(ctx, lang, src, s.Name); err == nil {
			side.dst[s.File] = append(side.dst[s.File], extentLines(src, r.Extent))
			return nil
		}
	}
	return nil
}

func (sides symSides) read(ctx context.Context, repo *gitx.Repo, root, path string, newSide bool) ([]byte, bool, error) {
	if newSide && sides.newWorktree {
		b, err := os.ReadFile(filepath.Join(root, path)) //nolint:gosec // an anchor file diffpkg.Run already resolved inside the repo
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return b, err == nil, err
	}
	rev := sides.oldRev
	if newSide {
		rev = sides.newRev
	}
	return repo.CatFile(ctx, rev, path)
}

// extentLines is the 1-based inclusive line span of a byte extent.
func extentLines(src []byte, e resolve.Extent) symSpan {
	start := min(e.Start, uint(len(src)))
	last := min(max(e.End, start+1)-1, uint(len(src)))
	return symSpan{
		start: 1 + bytes.Count(src[:start], []byte{'\n'}),
		end:   1 + bytes.Count(src[:last], []byte{'\n'}),
	}
}

// overlaps reports whether the n lines from first intersect r. An empty
// range (n == 0) is the gap after line first.
func overlaps(first, n int, r symSpan) bool {
	if n == 0 {
		return first >= r.start && first < r.end
	}
	return first <= r.end && first+n-1 >= r.start
}

// filterHunks copies git's patch keeping, per file section, the header and
// the hunks keep accepts; a section with no kept hunk is dropped.
func filterHunks(w io.Writer, patch []byte, keep func(file string, oldStart, oldN, newStart, newN int) bool) error {
	num := func(s string, def int) int {
		if s == "" {
			return def
		}
		n, _ := strconv.Atoi(s)
		return n
	}
	for sec := range strings.SplitSeq("\n"+string(patch), "\ndiff --git ") {
		parts := strings.Split(sec, "\n@@ ")
		if len(parts) == 1 {
			continue
		}
		header := "diff --git " + parts[0]
		file := ""
		if _, rest, ok := strings.Cut(strings.SplitN(header, "\n", 2)[0], " b/"); ok {
			file = rest
		}
		var out strings.Builder
		for _, h := range parts[1:] {
			h = "@@ " + h
			m := hunkHeader.FindStringSubmatch(h)
			if m != nil && keep(file, num(m[1], 0), num(m[2], 1), num(m[3], 0), num(m[4], 1)) {
				out.WriteString(strings.TrimSuffix(h, "\n") + "\n")
			}
		}
		if out.Len() == 0 {
			continue
		}
		if _, err := io.WriteString(w, header+"\n"+out.String()); err != nil {
			return err
		}
	}
	return nil
}
