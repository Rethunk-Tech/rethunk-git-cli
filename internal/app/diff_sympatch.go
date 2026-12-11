package app

import (
	"context"
	"fmt"
	"io"

	udiff "github.com/aymanbagabas/go-udiff"

	diffpkg "github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/synth"
)

// symPatchWriter returns the -p writer for a symbol-filtered diff: the patch
// between each file's base blob and the blob `rgit commit FILE:SYMBOL` would
// stage (internal/synth), so what is shown is what would be committed. It
// returns nil when the scope or targets are not ones commit stages from the
// worktree, leaving the patch to git. Planning happens at write time, after
// diffpkg.Run has already validated every anchor.
func (f *diffFlags) symPatchWriter(ctx context.Context, repo *gitx.Repo, root string, opts diffpkg.Options) func(io.Writer) error {
	if len(opts.Syms) == 0 || len(opts.Files) > 0 || f.staged || f.rangeFlag != "" ||
		opts.PositionalRange != "" || len(opts.Revisions) > 0 || len(opts.RevPaths) > 0 {
		return nil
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
