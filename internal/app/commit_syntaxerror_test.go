package app

import (
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

const syntaxErrorHead = "package g\n\nfunc First() int {\n\treturn 1\n}\n\nfunc Second() int {\n\treturn 2\n}\n"

// A syntax error above a symbol hides it from the worktree parse. Committing
// it then must refuse, never stage the HEAD copy's removal.
func TestRunCommit_SymbolHiddenBySyntaxErrorIsNotADeletion(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "g.go", syntaxErrorHead, "feat: add g")
	head := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "g.go", "package g\n\nfunc First() int {\n\tif x {\n\treturn 1\n}\n\nfunc Second() int {\n\treturn 22\n}\n")

	var stdout, stderr strings.Builder
	code := runCommit(t.Context(), dir, []string{"-m", "fix: second", "g.go:Second"}, &stdout, &stderr)
	if code != exitcode.AnchorUnresolvable {
		t.Fatalf("commit = %v; want %v; stdout: %s; stderr: %s", code, exitcode.AnchorUnresolvable, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "g.go does not parse near line ") {
		t.Errorf("stderr = %q; want the file and its first error line", stderr.String())
	}
	if got := gittest.Head(t.Context(), t, dir); got != head {
		t.Errorf("HEAD moved to %s; want %s", got, head)
	}
	if staged := gittest.Git(t.Context(), t, dir, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("index changed: %q", staged)
	}
}

// A symbol that still resolves commits even though the file has a syntax
// error elsewhere.
func TestRunCommit_ResolvableSymbolCommitsDespiteSyntaxErrorElsewhere(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "g.go", syntaxErrorHead, "feat: add g")
	gittest.Write(t, dir, "g.go", "package g\n\nfunc First() int {\n\treturn 11\n}\n\nfunc Second() int {\n\tif x {\n\treturn 2\n}\n")

	var stdout, stderr strings.Builder
	code := runCommit(t.Context(), dir, []string{"-m", "fix: first", "g.go:First"}, &stdout, &stderr)
	if code != exitcode.Success {
		t.Fatalf("commit = %v; stdout: %s; stderr: %s", code, stdout.String(), stderr.String())
	}
	want := strings.Replace(syntaxErrorHead, "return 1\n", "return 11\n", 1)
	if got := gittest.Git(t.Context(), t, dir, "show", "HEAD:g.go"); strings.TrimRight(got, "\n") != strings.TrimRight(want, "\n") {
		t.Errorf("committed g.go = %q; want %q", got, want)
	}
}
