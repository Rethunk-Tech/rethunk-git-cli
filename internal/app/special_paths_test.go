package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func TestRun_CommitRefusesSkipWorktreeSymbol(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "tracked.go", "package p\n\nfunc Keep() {}\n")
	gitOut(t, dir, "add", "--", "tracked.go")
	gitOut(t, dir, "commit", "-q", "-m", "chore: add tracked fixture")
	gitOut(t, dir, "update-index", "--skip-worktree", "tracked.go")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "fix(p): keep", "tracked.go:Keep")

	assertSpecialPathRefusal(t, stderr, code, "skip-worktree")
}

func TestRun_CommitRefusesAssumeUnchangedSymbol(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "tracked.go", "package p\n\nfunc Keep() {}\n")
	gitOut(t, dir, "add", "--", "tracked.go")
	gitOut(t, dir, "commit", "-q", "-m", "chore: add tracked fixture")
	gitOut(t, dir, "update-index", "--assume-unchanged", "tracked.go")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "fix(p): keep", "tracked.go:Keep")

	assertSpecialPathRefusal(t, stderr, code, "assume-unchanged")
}

func TestRun_CommitRefusesUnmergedSymbol(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "conflict.go", "package p\n\nfunc Keep() {}\n")
	gitOut(t, dir, "add", "--", "conflict.go")
	gitOut(t, dir, "commit", "-q", "-m", "chore: add conflict fixture")
	blob := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD:conflict.go"))
	gittest.Unmerged(t.Context(), t, dir, blob, "conflict.go")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "fix(p): keep", "conflict.go:Keep")

	assertSpecialPathRefusal(t, stderr, code, "unmerged")
}

func TestRun_CommitPathspecOnSkipWorktreeDelegatesToGit(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "tracked.go", "package p\n\nfunc Keep() {}\n")
	gitOut(t, dir, "add", "--", "tracked.go")
	gitOut(t, dir, "commit", "-q", "-m", "chore: add tracked fixture")
	gitOut(t, dir, "update-index", "--skip-worktree", "tracked.go")
	writeAppFile(t, dir, "tracked.go", "package p\n\nfunc Keep() { println(\"updated\") }\n")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: path", "tracked.go")

	qt.Assert(t, qt.Equals(code, exitcode.GitFailure))
	qt.Assert(t, qt.StringContains(stderr, "git add -- tracked.go"))
}

func TestRun_SymbolsAndFindSkipTrackedSymlinkToSource(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc Target() {}\n")
	if err := os.Symlink("a.go", filepath.Join(dir, "link.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	gitOut(t, dir, "add", "--", "a.go", "link.go")
	gitOut(t, dir, "commit", "-q", "-m", "chore: tracked link")

	stdout, stderr, code := runApp(t, "-C", dir, "symbols", "--for-commit", "link.go")
	assertSpecialPathRefusal(t, stderr, code, "symlink")
	qt.Assert(t, qt.Equals(stdout, ""))

	stdout, stderr, code = runApp(t, "-C", dir, "find", "--names", "Target")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"Target"}))
	qt.Assert(t, qt.StringContains(stdout, "a.go:"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "link.go")))
}

func assertSpecialPathRefusal(t *testing.T, stderr string, code exitcode.Code, reason string) {
	t.Helper()
	qt.Assert(t, qt.Equals(code, exitcode.SpecialPathRefused))
	qt.Assert(t, qt.StringContains(stderr, "synth:"))
	qt.Assert(t, qt.StringContains(stderr, reason))
}
