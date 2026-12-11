package app

import (
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// Committing a symbol that needs an import only the worktree has still
// succeeds, and says which import the commit lacks.
func TestRun_CommitWarnsOfAnImportOnlyTheWorktreeHas(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	writeAppFile(t, dir, "s.go", "package s\n\nimport (\n\t\"fmt\"\n)\n\nfunc Old() { fmt.Println(1) }\n")
	gitOut(t, dir, "add", "s.go")
	gitOut(t, dir, "commit", "-q", "-m", "chore: init")
	writeAppFile(t, dir, "s.go", "package s\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\nfunc Old() { fmt.Println(1) }\n\nfunc New0() string { return strings.ToUpper(\"a\") }\n")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "feat: New0", "s.go:New0")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	qt.Assert(t, qt.StringContains(stderr, "[warning] s.go:New0 uses strings, imported only in the worktree; add s.go:@imports\n"))
	qt.Assert(t, qt.Not(qt.StringContains(gitOut(t, dir, "show", "HEAD:s.go"), "strings\"")))
}
