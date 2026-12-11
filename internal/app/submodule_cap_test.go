package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// A submodule whose pointer is committed and whose own worktree is dirty has
// nothing the parent can commit, and a path below it belongs to the submodule.
func TestRun_CommitSubmoduleWithUncommittedChangesInside(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	sub := filepath.Join(dir, "vendor", "sub")
	qt.Assert(t, qt.IsNil(os.MkdirAll(sub, 0o750)))
	gitOut(t, sub, "init", "-q")
	gitOut(t, sub, "config", "user.email", "sub@example.com")
	gitOut(t, sub, "config", "user.name", "Sub")
	writeAppFile(t, dir, "vendor/sub/m.go", "package m\n\nfunc A() {}\n")
	gitOut(t, sub, "add", ".")
	gitOut(t, sub, "commit", "-q", "-m", "chore: sub")
	gitOut(t, dir, "add", "vendor/sub")
	gitOut(t, dir, "commit", "-q", "-m", "chore: pin sub")
	writeAppFile(t, dir, "vendor/sub/m.go", "package m\n\nfunc A() { _ = 1 }\n")
	before := gittest.Head(t.Context(), t, dir)

	for _, args := range [][]string{{"--dry-run"}, {"-m", "chore: sub"}} {
		stdout, stderr, code := runApp(t, append(append([]string{"-C", dir, "commit"}, args...), "vendor/sub")...)
		qt.Assert(t, qt.Equals(code, exitcode.NothingToCommit), qt.Commentf("%v stdout: %s stderr: %s", args, stdout, stderr))
		qt.Assert(t, qt.StringContains(stderr, "commit inside vendor/sub"))
	}

	for _, target := range []string{"vendor/sub/m.go:A", "vendor/sub/m.go"} {
		_, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", target)
		qt.Assert(t, qt.Equals(code, exitcode.SpecialPathRefused), qt.Commentf("%s stderr: %s", target, stderr))
		qt.Assert(t, qt.StringContains(stderr, "inside submodule vendor/sub; run rgit -C vendor/sub commit"))
	}
	qt.Assert(t, qt.Equals(gittest.Head(t.Context(), t, dir), before))

	// Deinitialised: the directory stays but its .git is gone; the gitlink in
	// the index and .gitmodules still name the submodule.
	writeAppFile(t, dir, ".gitmodules", "[submodule \"vendor/sub\"]\n\tpath = vendor/sub\n\turl = ./sub\n")
	qt.Assert(t, qt.IsNil(os.RemoveAll(filepath.Join(sub, ".git"))))
	_, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "vendor/sub/m.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.SpecialPathRefused), qt.Commentf("stderr: %s", stderr))
	qt.Assert(t, qt.StringContains(stderr, "inside submodule vendor/sub"))
}
