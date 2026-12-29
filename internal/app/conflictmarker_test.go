package app

import (
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

const (
	twoWay = "one\n<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n"
	diff3  = "one\n<<<<<<< HEAD\nx\n||||||| base\nw\n=======\ny\n>>>>>>> topic\n"
)

func TestCommit_RefusesAddedConflictMarkers(t *testing.T) {
	t.Parallel()
	for content, lines := range map[string]string{twoWay: "f.txt: lines 2, 4, 6", diff3: "f.txt: lines 2, 6, 8"} {
		for _, args := range [][]string{{"-m", "fix: x", "f.txt"}, {"--stage-only", "f.txt"}} {
			dir := tempRepo(t)
			writeAppFile(t, dir, "f.txt", content)
			head := gitOut(t, dir, "rev-parse", "HEAD")

			_, stderr, code := runApp(t, append([]string{"-C", dir, "commit"}, args...)...)

			qt.Assert(t, qt.Equals(code, exitcode.GitFailure), qt.Commentf("%v: %s", args, stderr))
			qt.Assert(t, qt.StringContains(stderr, lines))
			qt.Assert(t, qt.StringContains(stderr, "--allow-conflict-markers"))
			qt.Assert(t, qt.Equals(gitOut(t, dir, "rev-parse", "HEAD"), head))
			qt.Assert(t, qt.Equals(gitOut(t, dir, "diff", "--cached", "--name-only"), ""))

			_, stderr, code = runApp(t, append([]string{"-C", dir, "commit", "--allow-conflict-markers"}, args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%v: %s", args, stderr))
		}
	}
}

func TestCommit_AllowsUnderlinesAndMarkersAlreadyThere(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "doc.rst", "Title\n=======\n")
	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "docs: x", "doc.rst")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))

	writeAppFile(t, dir, "f.txt", diff3)
	gittest.Commit(t.Context(), t, dir, "fixture")
	writeAppFile(t, dir, "f.txt", diff3+"more\n=======\n")
	_, stderr, code = runApp(t, "-C", dir, "commit", "-m", "fix: x", "f.txt")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
}

// The rebase that committed markers: stage the still-conflicted file, then continue.
func TestCommit_StageOnlyLeavesRefusedFileUnmerged(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	ctx := t.Context()
	writeAppFile(t, dir, "f.txt", "base\n")
	gittest.Commit(ctx, t, dir, "base")
	gittest.Git(ctx, t, dir, "checkout", "-q", "-b", "topic")
	writeAppFile(t, dir, "f.txt", "topic\n")
	gittest.Commit(ctx, t, dir, "topic")
	gittest.Git(ctx, t, dir, "checkout", "-q", "main")
	writeAppFile(t, dir, "f.txt", "main\n")
	gittest.Commit(ctx, t, dir, "main")
	_, err := gittest.GitErr(ctx, t, dir, "rebase", "main", "topic")
	qt.Assert(t, qt.IsNotNil(err))

	_, stderr, code := runApp(t, "-C", dir, "commit", "--stage-only", "f.txt")

	qt.Assert(t, qt.Equals(code, exitcode.GitFailure), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Equals(gitOut(t, dir, "diff", "--name-only", "--diff-filter=U"), "f.txt\n"))
}

// A merge brings the other side's fixtures; only text new to both sides counts.
func TestCommit_MergeKeepsOtherSidesMarkers(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	ctx := t.Context()
	gittest.Git(ctx, t, dir, "checkout", "-q", "-b", "topic")
	writeAppFile(t, dir, "fixture.txt", twoWay)
	gittest.Commit(ctx, t, dir, "fixture")
	gittest.Git(ctx, t, dir, "checkout", "-q", "main")
	gittest.Git(ctx, t, dir, "merge", "-q", "--no-ff", "--no-commit", "topic")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: merge topic")

	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
}

func TestLand_RefusesAddedConflictMarkers(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		dir, bare := repoWithOrigin(t)
		args := []string{dir}
		if branch {
			wt, _ := featWorktree(t, dir)
			writeAppFile(t, wt, "f.txt", twoWay)
			gittest.Commit(t.Context(), t, wt, "markers")
			args = append(args, "--branch", "feat")
		} else {
			writeAppFile(t, dir, "f.txt", twoWay)
			gittest.Commit(t.Context(), t, dir, "markers")
		}
		main, origin := gittest.Head(t.Context(), t, dir), gittest.Head(t.Context(), t, bare)

		d, stdout, stderr := landDepsOut(t)
		code := runLandWith(t.Context(), "", args, d)

		qt.Assert(t, qt.Not(qt.Equals(code, exitcode.Success)))
		qt.Assert(t, qt.StringContains(stdout.String()+stderr.String(), "f.txt: lines 2, 4, 6"))
		qt.Assert(t, qt.Equals(gittest.Head(t.Context(), t, dir), main))
		qt.Assert(t, qt.Equals(gittest.Head(t.Context(), t, bare), origin))

		d, stdout, stderr = landDepsOut(t)
		code = runLandWith(t.Context(), "", append(args, "--allow-conflict-markers"), d)
		qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s%s", stdout, stderr))
	}
}
