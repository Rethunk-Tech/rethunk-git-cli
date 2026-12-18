// No t.Parallel here: every case changes directory (app_test.go's own
// package comment explains why), which t.Chdir forbids combining with it.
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

// assertAnchorUsageRefusals runs the usage-refusal matrix shared by
// blame_test.go and log_test.go: the six shapes
// every "one FILE:SYMBOL positional" command built on shared.go's
// parseAnchorCommandArgs must refuse the same way -- --help, no arguments,
// a bare pathspec, a bare "--", a second positional, and an unrecognized
// flag. One table instead of two hand-copies that could drift the moment
// only one of them is updated for a shared-loop change.
// singleAnchor says the command takes exactly one anchor, so a second
// positional is an error. show takes any number and opts out of that one
// case. refuseBarePath says a plain path is not a legal positional; log
// opts out because a path is its unanchored form.
func assertAnchorUsageRefusals(t *testing.T, cmd string, singleAnchor, refuseBarePath bool) {
	t.Helper()

	t.Chdir(t.TempDir())
	for _, flag := range []string{"--help", "-h"} {
		t.Run(flag, func(t *testing.T) {
			stdout, stderr, code := runApp(t, cmd, flag)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			qt.Assert(t, qt.Equals(stderr, ""))
			qt.Assert(t, qt.StringContains(stdout, "usage: rgit "+cmd))
		})
	}

	// log with no anchor is plain history (log_test.go), so these three
	// refusals belong to the anchor-only commands.
	anchorOnly := cmd != "log"
	if anchorOnly {
		t.Run("no arguments", func(t *testing.T) {
			t.Chdir(t.TempDir())
			_, stderr, code := runApp(t, cmd)
			qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
			qt.Assert(t, qt.StringContains(stderr, "requires a FILE:SYMBOL anchor"))
		})
	}

	if refuseBarePath {
		t.Run("bare pathspec is refused, not silently split", func(t *testing.T) {
			chdirTempRepo(t)
			_, stderr, code := runApp(t, cmd, "a.go")
			qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
			qt.Assert(t, qt.StringContains(stderr, "not a plain path"))
		})
	}

	// "bare -- does not panic" pins the regression: a lone "--" is consumed
	// whole by cli.ClassifyArgs's rule 1 (everything after "--" is a
	// pathspec, always) and yields zero classifications, so indexing
	// classified[0] blindly panicked instead of refusing like any other
	// non-anchor positional.
	if anchorOnly {
		t.Run("bare -- does not panic", func(t *testing.T) {
			chdirTempRepo(t)
			_, stderr, code := runApp(t, cmd, "--")
			qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
			qt.Assert(t, qt.StringContains(stderr, "requires a FILE:SYMBOL anchor"))
		})
	}

	if singleAnchor {
		t.Run("extra positional is refused", func(t *testing.T) {
			chdirTempRepo(t)
			_, stderr, code := runApp(t, cmd, "a.go:A", "a.go:B")
			qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
			qt.Assert(t, qt.StringContains(stderr, "unrecognized argument"))
		})
	}

	// "unknown flag is refused before positional classification" pins that
	// a "-"-prefixed token which is none of the command's own flags is
	// rejected outright, rather than silently falling through and being
	// treated as the FILE:SYMBOL positional itself.
	t.Run("unknown flag is refused before positional classification", func(t *testing.T) {
		chdirTempRepo(t)
		_, stderr, code := runApp(t, cmd, "--nope", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, `unrecognized argument "--nope"`))
	})
}

// assertAnchorResolutionRefusals is the shared exit-3 / exit-4 / help-text
// matrix for blame and log: an unresolvable name, a bare name that matches
// two members, and --help/-h printing the command's own help verbatim.
func assertAnchorResolutionRefusals(t *testing.T, cmd, help string) {
	t.Helper()

	t.Run("help equality", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		for _, flag := range []string{"--help", "-h"} {
			t.Run(flag, func(t *testing.T) {
				t.Parallel()
				stdout, stderr, code := runApp(t, "-C", cwd, cmd, flag)
				qt.Assert(t, qt.Equals(code, exitcode.Success))
				qt.Assert(t, qt.Equals(stdout, help))
				qt.Assert(t, qt.Equals(stderr, ""))
			})
		}
	})

	t.Run("unresolvable", func(t *testing.T) {
		t.Parallel()
		cwd := tempRepo(t)
		stdout, stderr, code := runApp(t, "-C", cwd, cmd, "a.go:NoSuchFunc")
		qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
		qt.Assert(t, qt.Equals(stdout, ""))
		qt.Assert(t, qt.StringContains(stderr, `"a.go:NoSuchFunc"`))
	})

	t.Run("ambiguous", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		writeAppFile(t, dir, "b.go", "package a\n\ntype X struct{}\n\nfunc (x X) Get() int { return 1 }\n\n"+
			"type Y struct{}\n\nfunc (y Y) Get() int { return 2 }\n")
		gittest.Commit(t.Context(), t, dir, "chore: two Gets")

		_, stderr, code := runApp(t, "-C", dir, cmd, "b.go:Get")
		qt.Assert(t, qt.Equals(code, exitcode.AnchorAmbiguous))
		qt.Assert(t, qt.StringContains(stderr, "ambiguous"))
	})
}

// assertSourceRefusals is the --source matrix shared by blame, show and log:
// unknown revision (git 128), path absent at a real revision (exit 3), and
// a flag with no value (usage 2).
func assertSourceRefusals(t *testing.T, cmd string) {
	t.Helper()
	t.Parallel()
	dir := tempRepo(t)

	_, stderr, code := runApp(t, "-C", dir, cmd, "--source", "nosuchrev", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.GitFailure))
	qt.Assert(t, qt.StringContains(stderr, "not a valid revision: nosuchrev"))

	writeAppFile(t, dir, "b.go", "package a\n\nfunc C() int {\n\treturn 3\n}\n")
	gittest.Commit(t.Context(), t, dir, "feat: add b.go")

	_, stderr, code = runApp(t, "-C", dir, cmd, "--source", "HEAD~1", "b.go:C")
	qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
	qt.Assert(t, qt.StringContains(stderr, "is absent at HEAD~1"))

	_, stderr, code = runApp(t, "-C", dir, cmd, "--source")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	if cmd != "log" { // log with no anchor is the path form, which words it as pflag does
		qt.Assert(t, qt.StringContains(stderr, "--source requires a value"))
	}
}

// renameReorderFixture is the three-commit history blame and log share for
// --follow-rename: old.go Foo/Bar, git mv to new.go with a reorder, then a
// later Foo bump. Dates are pinned so git's rename detection stays stable.
func renameReorderFixture(t *testing.T) string {
	t.Helper()
	dir := tempRepo(t)
	writeAppFile(t, dir, "old.go", "package p\n\nfunc Foo() int {\n\treturn 1\n}\n\nfunc Bar() int {\n\treturn 100\n}\n")
	gittest.CommitAt(t.Context(), t, dir, "feat: add old.go", "2020-01-01T00:00:00")

	gitOut(t, dir, "mv", "old.go", "new.go")
	writeAppFile(t, dir, "new.go", "package p\n\nfunc Bar() int {\n\treturn 100\n}\n\nfunc Foo() int {\n\treturn 2\n}\n")
	gittest.CommitAt(t.Context(), t, dir, "refactor: rename and reorder", "2025-01-01T00:00:00")

	writeAppFile(t, dir, "new.go", "package p\n\nfunc Bar() int {\n\treturn 100\n}\n\nfunc Foo() int {\n\treturn 3\n}\n")
	gittest.CommitAt(t.Context(), t, dir, "fix: bump Foo", "2030-01-01T00:00:00")
	return dir
}

func TestRun_BlameHelpAndUsage(t *testing.T) {
	assertAnchorUsageRefusals(t, "blame", false, true)
}

func TestRun_BlameAnchorResolutionRefusals(t *testing.T) {
	t.Parallel()
	assertAnchorResolutionRefusals(t, "blame", blameHelp)
}

// TestRun_BlameUnsupportedLanguage pins exit 9 for a file with no grammar
// registered at all, the same code rgit commit gives an identical anchor.
func TestRun_BlameUnsupportedLanguage(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "note.txt", "hello\n")
	gitOut(t, dir, "add", "note.txt")

	_, stderr, code := runApp(t, "-C", dir, "blame", "note.txt:Anything")
	qt.Assert(t, qt.Equals(code, exitcode.UnsupportedLanguage))
	qt.Assert(t, qt.StringContains(stderr, "unsupported language"))
}

// TestRun_BlameBoundsToTheSymbolExtent is the happy path and the token case
// that earns this command its place: the output must name the blamed
// symbol's own content and must NOT include the sibling function's,
// proving the -L bound actually narrowed git's own blame rather than
// covering the whole file.
func TestRun_BlameBoundsToTheSymbolExtent(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	stdout, stderr, code := runApp(t, "-C", cwd, "blame", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "return 1"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 2")))

	// Several anchors: each extent in the order named, and nothing after
	// the first that does not resolve.
	stdout, _, code = runApp(t, "-C", cwd, "blame", "a.go:B", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, gitOut(t, cwd, "blame", "-L8,10", "--", "a.go")+gitOut(t, cwd, "blame", "-L3,6", "--", "a.go")))
	stdout, _, code = runApp(t, "-C", cwd, "blame", "a.go:B", "a.go:Nope", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 1")))
}

func TestRun_BlameReusesRepository(t *testing.T) {
	dir := tempRepo(t)
	trace := filepath.Join(t.TempDir(), "git-trace")
	t.Setenv("GIT_TRACE", trace)
	_, stderr, code := runApp(t, "-C", dir, "blame", "a.go:A", "a.go:B", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	data, err := os.ReadFile(trace) //nolint:gosec // trace file under the test temp dir
	qt.Assert(t, qt.IsNil(err))
	for _, command := range []string{"rev-parse --show-toplevel", "config --bool --get core.ignorecase", "ls-files -v"} {
		if count := strings.Count(string(data), command); count > 1 {
			t.Errorf("%s ran %d times:\n%s", command, count, data)
		}
	}
}

// TestRun_BlameSourceRevisionBlamesThatExtent pins --source to the revision's
// own extent: the worktree has moved the symbol onto lines that, at HEAD~1,
// belong to its sibling. A range taken from the worktree would blame that
// sibling; the revision's range blames the old body.
func TestRun_BlameSourceRevisionBlamesThatExtent(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	writeAppFile(t, dir, "a.go", "package a\n\nfunc B() int {\n\treturn 9\n}\n\n// A returns two.\nfunc A() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "refactor: reorder A")
	writeAppFile(t, dir, "a.go", "package a\n\nfunc B() int {\n\treturn 9\n}\n\n// dirty\n// A returns two.\nfunc A() int {\n\treturn 2\n}\n")

	for _, args := range [][]string{
		{"blame", "--source", "HEAD~1", "a.go:A"},
		{"blame", "--source=HEAD~1", "a.go:A"},
		{"blame", "a.go:A", "--source", "HEAD~1"},
	} {
		stdout, stderr, code := runApp(t, append([]string{"-C", dir}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "return 1"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 2")))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 9")))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "dirty")))
	}

	stdout, stderr, code := runApp(t, "-C", dir, "blame", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "return 2"))
	qt.Assert(t, qt.StringContains(stdout, "dirty"))

	stdout, stderr, code = runApp(t, "-C", dir, "blame", "--source", "HEAD~1", "--porcelain", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "\nauthor "))
	qt.Assert(t, qt.StringContains(stdout, "return 1"))
}

// TestRun_BlameSourceRefusals pins the exits --source adds: an unknown
// revision is git's 128, and a path absent at a real revision stays 3.
func TestRun_BlameSourceRefusals(t *testing.T) {
	assertSourceRefusals(t, "blame")
}

// TestRun_BlameDeletedWorktreeUsesHEAD keeps blame and its line range tied to
// the same HEAD blob when the worktree copy is absent.
func TestRun_BlameDeletedWorktreeUsesHEAD(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	writeAppFile(t, dir, "gone.go", "package gone\n\nfunc Gone() int {\n\treturn 1\n}\n\nfunc Other() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "chore: add gone.go")

	if err := os.Remove(filepath.Join(dir, "gone.go")); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runApp(t, "-C", dir, "blame", "gone.go:Gone")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "return 1"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 2")))

	multiple, stderr, code := runApp(t, "-C", dir, "blame", "gone.go:Gone", "gone.go:Other")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(multiple, "return 1"))
	qt.Assert(t, qt.StringContains(multiple, "return 2"))
}

// TestRun_BlamePorcelainReachesGit pins that --porcelain is not swallowed:
// git's own porcelain blame format names the author on its own line, which
// the default human-readable format does not.
func TestRun_BlamePorcelainReachesGit(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	stdout, _, code := runApp(t, "-C", cwd, "blame", "a.go:A", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "\nauthor "))
}

// TestRun_BlameForwardsGitFlags pins that git blame's own read-only flags
// reach git: the output is what git prints for the same range.
func TestRun_BlameForwardsGitFlags(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	stdout, stderr, code := runApp(t, "-C", cwd, "blame", "-w", "-M", "-C", "-e", "--date=short", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Equals(stdout, gitOut(t, cwd, "blame", "-L3,6", "-w", "-M", "-C", "-e", "--date=short", "--", "a.go")))

	stdout, _, code = runApp(t, "-C", cwd, "blame", "-s", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, gitOut(t, cwd, "blame", "-L3,6", "-s", "--", "a.go")))
}

// TestRun_BlameOrdinalAnchorWarns pins docs/ANCHORS.md's ordinal-anchor
// advisory beyond commit: an anchor resolved by position ("init#2") warns
// on stderr, but only when the anchor is actually ordinal-shaped -- a
// uniquely named anchor on the same file must stay silent.
func TestRun_BlameOrdinalAnchorWarns(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "dup.go", "package main\n\nfunc init() { println(1) }\n\nfunc init() { println(2) }\n")
	gitOut(t, dir, "add", "dup.go")

	stdout, stderr, code := runApp(t, "-C", dir, "blame", "dup.go:init#2")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "println(2)"))
	qt.Assert(t, qt.StringContains(stderr, "dup.go:init#2"))
	qt.Assert(t, qt.StringContains(stderr, "positional"))

	_, stderr, code = runApp(t, "-C", dir, "blame", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "positional")))
}

// TestRun_BlameShortPorcelainFlagMatchesGit pins that "-p" is accepted as an
// alias for "--porcelain", exactly matching git blame's own flag (unlike
// "git log -p" or "git diff -p", git blame's "-p" already means porcelain,
// not patch -- blame has no patch mode to opt into).
func TestRun_BlameShortPorcelainFlagMatchesGit(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	long, _, longCode := runApp(t, "-C", cwd, "blame", "a.go:A", "--porcelain")
	short, _, shortCode := runApp(t, "-C", cwd, "blame", "a.go:A", "-p")
	qt.Assert(t, qt.Equals(shortCode, exitcode.Success))
	qt.Assert(t, qt.Equals(shortCode, longCode))
	qt.Assert(t, qt.Equals(short, long))
}

// TestRun_BlameFollowRenameCrossesARenameThatReordersTheSymbol pins the
// rename boundary: a reordered symbol needs a fresh extent in the old blob,
// so --follow-rename reaches the pre-rename path while the default form remains
// bounded to the current path.
func TestRun_BlameFollowRenameCrossesARenameThatReordersTheSymbol(t *testing.T) {
	t.Parallel()
	dir := renameReorderFixture(t)

	t.Run("without the flag, blame stops at the current name", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "blame", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "return 3"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 1")))
	})

	t.Run("--follow-rename reaches the pre-rename path", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "blame", "new.go:Foo", "--follow-rename")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "return 3"))
		qt.Assert(t, qt.StringContains(stdout, "return 1"))
	})

	t.Run("--source at HEAD with --follow-rename reaches the pre-rename path", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "blame", "--source", "HEAD", "--follow-rename", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "return 3"))
		qt.Assert(t, qt.StringContains(stdout, "return 1"))
	})

	t.Run("--source at the rename with --follow-rename still crosses it", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "blame", "--source", "HEAD~1", "--follow-rename", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "return 2"))
		qt.Assert(t, qt.StringContains(stdout, "return 1"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 3")))
	})

	t.Run("--source without --follow-rename stays on the current name", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "blame", "--source", "HEAD", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "return 3"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 1")))
	})

	t.Run("--follow-rename preserves porcelain across segments", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "blame", "new.go:Foo", "--follow-rename", "--porcelain")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Not(qt.Equals(stdout, "")))
		qt.Assert(t, qt.StringContains(stdout, "return 1"))
	})
}

// TestRun_BlameFollowRenameNoRenameMatchesDefault pins the no-rename path:
// the flag adds no second output segment when FindRename reports no boundary.
func TestRun_BlameFollowRenameNoRenameMatchesDefault(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	withoutFlag, _, code := runApp(t, "-C", cwd, "blame", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	withFlag, _, code := runApp(t, "-C", cwd, "blame", "a.go:A", "--follow-rename")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	qt.Assert(t, qt.Equals(withFlag, withoutFlag))
}

// TestRun_BlameFollowRenameResolvesAgainstHEADNotWorktree pins the extent
// source independently from the blame output source: a dirty leading edit
// must not shift the range passed to git blame for the HEAD blob.
func TestRun_BlameFollowRenameResolvesAgainstHEADNotWorktree(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	clean, stderr, code := runApp(t, "-C", dir, "blame", "a.go:A", "--follow-rename")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))

	src, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "a.go")))
	qt.Assert(t, qt.IsNil(err))
	writeAppFile(t, dir, "a.go", "// dirty leading edit\n\n"+string(src))

	dirty, stderr, code := runApp(t, "-C", dir, "blame", "a.go:A", "--follow-rename")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Equals(dirty, clean))
}

func TestRun_BlameHonorsCoreIgnoreCaseForExtensions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	gittest.Git(t.Context(), t, root, "init", "--quiet")
	gittest.Git(t.Context(), t, root, "config", "core.ignorecase", "true")
	writeAppFile(t, root, "Foo.GO", "package demo\n\nfunc First() {}\n")
	gittest.Git(t.Context(), t, root, "add", "Foo.GO")
	gittest.Git(t.Context(), t, root, "-c", "user.name=rgit test", "-c", "user.email=rgit@example.invalid", "commit", "--quiet", "-m", "initial")

	stdout, stderr, code := runApp(t, "-C", root, "blame", "Foo.GO:First")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "First"))

	gittest.Git(t.Context(), t, root, "config", "core.ignorecase", "false")
	_, _, code = runApp(t, "-C", root, "blame", "Foo.GO:First")
	qt.Assert(t, qt.Equals(code, exitcode.UnsupportedLanguage))
}

// TestRun_FollowRenameResolvesShebangLanguageBeforeTheRename pins
// docs/ANCHORS.md's shebang guarantee across a rename boundary, for both
// commands that walk one: the pre-rename name of an extensionless script has
// no extension to key on, so resolving the old blob's language from the path
// alone stranded history mid-walk with exit 9 while the current name resolved
// fine. One fixture covers blame, log, and show because each walk looks up
// the old name the same way.
func TestRun_FollowRenameResolvesShebangLanguageBeforeTheRename(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	script := "#!/usr/bin/env python3\n\n\ndef greet():\n    return \"hi\"\n\n\ndef other():\n    return 2\n"
	writeAppFile(t, dir, "oldtool", script)
	gitOut(t, dir, "add", "oldtool")
	gitOut(t, dir, "commit", "-m", "feat: add tool")

	gitOut(t, dir, "mv", "oldtool", "newtool")
	gitOut(t, dir, "commit", "-m", "refactor: rename tool")

	writeAppFile(t, dir, "newtool", script+"\n\ndef added():\n    return 3\n")
	gittest.Commit(t.Context(), t, dir, "feat: extend")

	t.Run("blame", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "blame", "newtool:greet", "--follow-rename")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Not(qt.StringContains(stderr, "unsupported language")))
		qt.Assert(t, qt.StringContains(stdout, "def greet():"))
	})

	t.Run("log", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "newtool:greet", "--follow-rename")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Not(qt.StringContains(stderr, "unsupported language")))
		qt.Assert(t, qt.StringContains(stdout, "feat: add tool"))
	})

	t.Run("show", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "show", "newtool:greet", "--follow-rename")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Not(qt.StringContains(stderr, "unsupported language")))
		qt.Assert(t, qt.StringContains(stdout, "def greet():"))
	})
}

// TestRun_AnchorErrorsNameTheFile pins that the unsupported-language and absent-at-HEAD refusals of
// show, blame and log name FILE:SYMBOL, not the bare symbol.
func TestRun_AnchorErrorsNameTheFile(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "note.xyz", "hello\n")
	gitOut(t, dir, "add", "note.xyz")
	for _, cmd := range []string{"show", "blame", "log"} {
		_, errOut, _ := runApp(t, "-C", dir, cmd, "note.xyz:foo")
		qt.Assert(t, qt.StringContains(errOut, `"note.xyz:foo": unsupported language`), qt.Commentf("%s: %s", cmd, errOut))
	}
	writeAppFile(t, dir, "new.go", "package a\n\nfunc New() {}\n")
	_, stderr, _ := runApp(t, "-C", dir, "log", "new.go:New")
	qt.Assert(t, qt.StringContains(stderr, `"new.go:New": unresolved`), qt.Commentf("%s", stderr))
}

// TestRun_LogOnUnbornBranchIsEmptyHistory pins that a repo with no commits has an empty history, not git's fatal.
func TestRun_LogOnUnbornBranchIsEmptyHistory(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	writeAppFile(t, dir, "a.go", "package a\n")
	stdout, stderr, code := runApp(t, "-C", dir, "log", "--json", "a.go")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, `"commits": []`))
	_, stderr, code = runApp(t, "-C", dir, "log", "a.go")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
}

// TestRun_BlamePorcelainKeepsFormFeed pins that git's porcelain bytes are
// not stripped: a form feed in the blamed source must survive.
func TestRun_BlamePorcelainKeepsFormFeed(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 1 // \f\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): form feed")

	stdout, stderr, code := runApp(t, "-C", dir, "blame", "--porcelain", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, "\f"))
}

// TestRun_BlameForwardsRepeatedAndGluedFlags pins that -C keeps its count
// (git gives each level a meaning), -M<n>/-C<n> are accepted, and the
// other pass-through flags reach the underlying blame as typed.
func TestRun_BlameForwardsRepeatedAndGluedFlags(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	for _, flags := range [][]string{{"-C", "-C", "-C"}, {"-M5", "-C20"}, {"--line-porcelain"}, {"-l", "-t", "-f", "-n", "-c"}, {"--root"}, {"--since=1.week"}, {"--ignore-rev", "HEAD"}} {
		stdout, stderr, code := runApp(t, append(append([]string{"-C", cwd, "blame"}, flags...), "a.go:A")...)
		qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%v: %s", flags, stderr))
		want := gitOut(t, cwd, append(append([]string{"blame", "-L3,6"}, flags...), "--", "a.go")...)
		qt.Assert(t, qt.Equals(stdout, want), qt.Commentf("%v", flags))
	}
}
