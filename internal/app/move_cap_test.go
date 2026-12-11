package app

import (
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// Whatever symbols git's diff and rgit's move detection pick, diff and the
// dry run give each row the same counts, and committing every row's symbol
// leaves HEAD identical to the worktree.
func TestRun_CommitMovesAgreeWithDiff(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, file, head, work string }{
		{
			name: "two symbols moved in one commit", file: "s.go",
			head: "package s\n\nfunc A() {\n\t_ = 1\n}\n\nfunc B() {\n\t_ = 2\n}\n\nfunc C() {}\n\nfunc D() {}\n\nfunc E() {\n\t_ = 5\n}\n",
			work: "package s\n\nfunc C() {}\n\nfunc D() {}\n\nfunc A() {\n\t_ = 1\n}\n\nfunc B() {\n\t_ = 2\n}\n\nfunc E() {\n\t_ = 5\n}\n",
		},
		{
			name: "crlf file", file: "s.go",
			head: "package s\r\n\r\nfunc A() {\r\n\t_ = 1\r\n}\r\n\r\nfunc B() {\r\n\t_ = 2\r\n}\r\n\r\nfunc C() {}\r\n",
			work: "package s\r\n\r\nfunc C() {}\r\n\r\nfunc A() {\r\n\t_ = 1\r\n}\r\n\r\nfunc B() {\r\n\t_ = 2\r\n}\r\n",
		},
		{
			name: "equal-line swap", file: "s.py",
			head: "def one():\n    return 1\n\n\ndef two():\n    return 2\n",
			work: "def two():\n    return 2\n\n\ndef one():\n    return 1\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := gittest.New(t.Context(), t)
			gitOut(t, dir, "config", "core.autocrlf", "false")
			writeAppFile(t, dir, tt.file, tt.head)
			gitOut(t, dir, "add", tt.file)
			gitOut(t, dir, "commit", "-q", "-m", "chore: init")
			writeAppFile(t, dir, tt.file, tt.work)

			stdout, stderr, code := runApp(t, "-C", dir, "diff", "--porcelain")
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
			args := []string{"-C", dir, "commit", "-m", "refactor: move"}
			for _, line := range strings.Split(strings.TrimSuffix(stdout, "\n"), "\n") {
				f := strings.Split(line, "\t")
				qt.Assert(t, qt.HasLen(f, 5), qt.Commentf("row %q", line))
				anchor := f[0] + ":" + f[1]
				out, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", anchor)
				qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s: %s", anchor, stderr))
				qt.Assert(t, qt.StringContains(out, "+"+f[3]+"/-"+f[4]), qt.Commentf("%s: %s", anchor, out))
				args = append(args, anchor)
			}
			_, stderr, code = runApp(t, args...)
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
			qt.Assert(t, qt.Equals(gitOut(t, dir, "show", "HEAD:"+tt.file), tt.work))
		})
	}
}

// A symbol moved within its file commits by name: diff and the dry run give it
// both hunks of the move, the commit leaves the file identical to the
// worktree, and naming a neighbour that stayed put commits nothing.
func TestRun_CommitSymbolMovedWithinItsFile(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, file, head, work, moved, stays string
		lines                                string
	}{
		{
			name: "go declaration moved up", file: "s.go", moved: "C", stays: "A", lines: "2",
			head: "package s\n\nfunc A() {\n\t_ = 1\n}\n\nfunc B() {\n\t_ = 2\n}\n\nfunc C() {}\n",
			work: "package s\n\nfunc C() {}\n\nfunc A() {\n\t_ = 1\n}\n\nfunc B() {\n\t_ = 2\n}\n",
		},
		{
			name: "python def moved to the bottom", file: "s.py", moved: "one", stays: "two", lines: "4",
			head: "def one():\n    return 1\n\n\ndef two():\n    x = 2\n    return x\n\n\ndef three():\n    x = 3\n    return x\n",
			work: "def two():\n    x = 2\n    return x\n\n\ndef three():\n    x = 3\n    return x\n\n\ndef one():\n    return 1\n",
		},
		{
			name: "typescript method moved within its class", file: "s.ts", moved: "K.a", stays: "K.b", lines: "1",
			head: "class K {\n  a() { return 1 }\n  b() {\n    return 2\n  }\n  c() {\n    return 3\n  }\n}\n",
			work: "class K {\n  b() {\n    return 2\n  }\n  c() {\n    return 3\n  }\n  a() { return 1 }\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := gittest.New(t.Context(), t)
			writeAppFile(t, dir, tt.file, tt.head)
			gitOut(t, dir, "add", tt.file)
			gitOut(t, dir, "commit", "-q", "-m", "chore: init")
			writeAppFile(t, dir, tt.file, tt.work)

			stdout, stderr, code := runApp(t, "-C", dir, "diff", "--porcelain")
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
			qt.Assert(t, qt.Equals(stdout, tt.file+"\t"+tt.moved+"\tMOD\t"+tt.lines+"\t"+tt.lines+"\n"))

			stdout, stderr, code = runApp(t, "-C", dir, "commit", "--dry-run", tt.file+":"+tt.moved)
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
			qt.Assert(t, qt.StringContains(stdout, "+"+tt.lines+"/-"+tt.lines))

			_, stderr, code = runApp(t, "-C", dir, "commit", "--dry-run", tt.file+":"+tt.stays)
			qt.Assert(t, qt.Equals(code, exitcode.NothingToCommit), qt.Commentf("stderr: %s", stderr))

			_, stderr, code = runApp(t, "-C", dir, "commit", "-m", "refactor: move", tt.file+":"+tt.moved)
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
			qt.Assert(t, qt.Equals(gitOut(t, dir, "show", "HEAD:"+tt.file), tt.work))
		})
	}
}
