package app

import (
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// A glob or magic pathspec that matches only unchanged tracked files warns and
// exits 11 in the dry run and the real run alike, as the literal path does.
func TestRun_CommitGlobMatchingOnlyUnchangedFilesExitsNothingToCommit(t *testing.T) {
	t.Parallel()
	for _, spec := range []string{"*.txt", ":(glob)*.txt", ":(top)notes.txt"} {
		t.Run(spec, func(t *testing.T) {
			t.Parallel()
			dir, _ := gittest.New(t.Context(), t)
			writeAppFile(t, dir, "notes.txt", "n\n")
			writeAppFile(t, dir, "a.go", "package a\n")
			gitOut(t, dir, "add", ".")
			gitOut(t, dir, "commit", "-q", "-m", "chore: init")
			writeAppFile(t, dir, "a.go", "package a\n\nfunc A() {}\n")
			before := gittest.Head(t.Context(), t, dir)

			for _, args := range [][]string{{"--dry-run"}, {"-m", "chore: glob"}} {
				_, stderr, code := runApp(t, append(append([]string{"-C", dir, "commit"}, args...), spec)...)
				qt.Assert(t, qt.Equals(code, exitcode.NothingToCommit), qt.Commentf("%v stderr: %s", args, stderr))
				qt.Assert(t, qt.StringContains(stderr, "target '"+spec+"' has no uncommitted changes; skipping"))
			}
			qt.Assert(t, qt.Equals(gittest.Head(t.Context(), t, dir), before))
		})
	}
}
