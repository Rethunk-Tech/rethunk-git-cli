// Unit coverage for rgit's command surface. This package exists outside
// main precisely so every entry point is reachable without building and
// executing a binary (see app.go), and these cases are what makes that
// claim pay: rgit_e2e_test.go is the slow lane and skips under -short, so
// anything only it proves is a gap rather than coverage.
//
// Run drives real git against a real temporary repository -- no gitx
// stand-in -- so a case fails here for the same reason it would fail for a
// user. Every case changes directory, since openRepo resolves the
// repository from the working directory, which is also why none of them
// call t.Parallel: t.Chdir forbids it.
package app

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	diffpkg "github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsptest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

// runApp invokes the command surface exactly as main does and returns what
// a caller would see.
func runApp(t *testing.T, args ...string) (stdout, stderr string, code exitcode.Code) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code = Run(t.Context(), "v0.0.0-test", args, &out, &errBuf)
	return out.String(), errBuf.String(), code
}

// tempRepo creates a real repository with one committed Go file. Tests
// reach it with `-C dir` rather than t.Chdir so they can run in parallel.
func tempRepo(t *testing.T) string {
	t.Helper()
	return copyFixture(t, tempRepoTemplate(t))
}

// tempRepoTemplate builds the tempRepo fixture once per test binary.
var tempRepoTemplate = onceFixture(func(t *testing.T, dir string) {
	gittest.Git(t.Context(), t, dir, "init", "-q", "-b", "main")
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
})

// onceFixture runs build once, in a directory that outlives every test, and
// returns the accessor for it.
func onceFixture(build func(t *testing.T, dir string)) func(t *testing.T) string {
	var once sync.Once
	var dir string
	return func(t *testing.T) string {
		t.Helper()
		once.Do(func() {
			sweepStaleFixtures()
			var err error
			// Outlives the first test that builds it, so t.TempDir would be wrong.
			if dir, err = os.MkdirTemp("", "rgit-app-fixture-"); err != nil { //nolint:usetesting // shared by every test in the binary
				t.Fatal(err)
			}
			fixtureDirsMu.Lock()
			fixtureDirs = append(fixtureDirs, dir)
			fixtureDirsMu.Unlock()
			build(t, dir)
		})
		if dir == "" {
			t.Fatal("fixture build failed")
		}
		return dir
	}
}

var (
	fixtureDirsMu sync.Mutex
	fixtureDirs   []string
)

// removeFixtures deletes this binary's template directories; TestMain calls it after m.Run.
func removeFixtures() {
	fixtureDirsMu.Lock()
	defer fixtureDirsMu.Unlock()
	for _, d := range fixtureDirs {
		_ = os.RemoveAll(d)
	}
}

// sweepStaleFixtures removes template directories that killed test binaries
// left behind; an hour is far longer than any run, so a concurrent binary's
// templates are never touched.
func sweepStaleFixtures() {
	old, _ := filepath.Glob(filepath.Join(os.TempDir(), "rgit-app-fixture-*"))
	for _, p := range old {
		if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > time.Hour {
			_ = os.RemoveAll(p)
		}
	}
}

// copyFixture gives the test its own filesystem copy of a template
// repository. The copy has fresh mtimes, so the index is refreshed to keep
// the stat cache truthful.
func copyFixture(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		gittest.Git(t.Context(), t, dir, "update-index", "-q", "--refresh")
	}
	return dir
}

// chdirTempRepo is tempRepo made the working directory, for the cases that
// exercise cwd resolution itself or need t.Setenv.
func chdirTempRepo(t *testing.T) string {
	t.Helper()
	dir := tempRepo(t)
	t.Chdir(dir)
	return dir
}

// writeAppFile is a thin wrapper over gittest.Write, kept rather than
// calling gittest.Write directly at its many call sites across this package
// for the same reason gitOut wraps gittest.Git below it: both take a
// variadic or positional shape this package leans on heavily, so a change
// to either signature is one edit here rather than one per call site.
// Fixtures with a fixed shape -- gittest.Commit, gittest.RepoWithFile --
// are called directly; wrapping them would buy nothing.
func writeAppFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	gittest.Write(t, dir, rel, content)
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return gittest.Git(t.Context(), t, dir, args...)
}

// TestRun_TopLevelDispatch covers every route that returns before a
// repository is ever opened: the three help spellings, --version, an
// unknown command, and the bare invocation docs/CODES.md pins at 129.
func TestRun_TopLevelDispatch(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	for _, tc := range []struct {
		name       string
		args       []string
		wantCode   exitcode.Code
		wantStdout string
		wantStderr string
	}{
		{name: "--help", args: []string{"--help"}, wantStdout: "usage: rgit"},
		{name: "-h", args: []string{"-h"}, wantStdout: "usage: rgit"},
		{name: "help", args: []string{"help"}, wantStdout: "usage: rgit"},
		{name: "help --help", args: []string{"help", "--help"}, wantStdout: "usage: rgit"},
		{name: "help -h", args: []string{"help", "-h"}, wantStdout: "usage: rgit"},
		{
			name: "help unknown command", args: []string{"help", "frobnicate"},
			wantCode: exitcode.InvalidUsage, wantStderr: `unknown command "frobnicate"`,
		},
		{name: "--version", args: []string{"--version"}, wantStdout: "rgit v0.0.0-test"},
		{name: "version", args: []string{"version"}, wantStdout: "rgit v0.0.0-test"},
		{
			name: "unknown command", args: []string{"frobnicate"},
			wantCode: exitcode.InvalidUsage, wantStderr: `unknown command "frobnicate"`,
		},
		{
			name: "no command at all", args: nil,
			wantCode: exitcode.InvalidUsage, wantStderr: "rgit: no command given",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runApp(t, append([]string{"-C", cwd}, tc.args...)...)
			qt.Assert(t, qt.Equals(code, tc.wantCode))
			if tc.wantStdout != "" {
				qt.Assert(t, qt.StringContains(stdout, tc.wantStdout))
			}
			if tc.wantStderr != "" {
				qt.Assert(t, qt.StringContains(stderr, tc.wantStderr))
			}
		})
	}
}

// TestRun_SubcommandHelp pins that each subcommand's help prints to stdout
// at exit 0 rather than being treated as the usage error every other parse
// failure produces -- pflag reports both as an error from Parse.
func TestRun_SubcommandHelp(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	for _, args := range [][]string{
		{"diff", "--help"},
		{"diff", "-h"},
		{"commit", "--help"},
		{"commit", "-h"},
		{"help", "diff"},
		{"help", "commit"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			stdout, _, code := runApp(t, append([]string{"-C", cwd}, args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			cmd := args[0]
			if cmd == "help" {
				cmd = args[1]
			}
			qt.Assert(t, qt.StringContains(stdout, "usage: rgit "+cmd))
			qt.Assert(t, qt.StringContains(stdout, "--sym"))
		})
	}
}

func TestRun_HelpCommandMatchesFlagHelp(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()
	for _, cmd := range []string{
		"diff", "commit", "show", "blame", "log",
		"context", "languages", "doctor", "completion", "symbols", "find", "land", "release",
	} {
		t.Run(cmd, func(t *testing.T) {
			t.Parallel()
			wantOut, wantErr, wantCode := runApp(t, "-C", cwd, cmd, "--help")
			gotOut, gotErr, gotCode := runApp(t, "-C", cwd, "help", cmd)
			qt.Assert(t, qt.Equals(gotCode, wantCode))
			qt.Assert(t, qt.Equals(gotOut, wantOut))
			qt.Assert(t, qt.Equals(gotErr, wantErr))
			qt.Assert(t, qt.Equals(gotCode, exitcode.Success))
		})
	}
}

// TestRun_UsageErrors covers every validation that fires before a
// repository is opened. They share one case list because they share one
// exit code: docs/CODES.md gives 129 to bad flags, no targets and invalid
// combinations alike. A missing commit message is checked after openRepo
// (TestRun_CommitWithoutMessageOutsideSequencerIsUsageError).
func TestRun_UsageErrors(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{{
		name: "commit: -m and -F are mutually exclusive",
		args: []string{"commit", "-m", "feat(x): y", "-F", "msg.txt", "a.go"},
		want: "-m and -F are mutually exclusive; " + stdinMessageHint,
	}, {
		name: "commit: -F - and --pathspec-from-file=- are mutually exclusive",
		args: []string{"commit", "-F", "-", "--pathspec-from-file=-"},
		want: "-F - and --pathspec-from-file=- are mutually exclusive",
	}, {
		name: "commit: --push was removed",
		args: []string{"commit", "--push", "-m", "feat(x): y", "a.go"},
		want: "--push was removed: run `rgit land` after committing",
	}, {
		name: "commit: --porcelain and --quiet are mutually exclusive",
		args: []string{"commit", "--porcelain", "--quiet", "-m", "feat(x): y", "a.go"},
		want: "--porcelain and --quiet are mutually exclusive",
	}, {
		name: "commit: at least one target is required",
		args: []string{"commit", "-m", "feat(x): y"},
		want: "commit requires at least one target",
	}, {
		name: "commit: -a names the whole-repo target",
		args: []string{"commit", "-a", "-m", "feat(x): y", "a.go"},
		want: "name . for the tracked whole-repo target",
	}, {
		name: "commit: -c is refused with the reuse-message remedy",
		args: []string{"commit", "-c", "HEAD", "a.go"},
		want: "use --reuse-message",
	}, {
		name: "unknown command: typo gets a suggestion",
		args: []string{"comit"},
		want: "did you mean: commit?",
	}, {
		name: "unknown command: git verb gets its counterpart",
		args: []string{"push"},
		want: "use rgit land",
	}, {
		name: "land: --jobs= and --repo parse like their spaced forms",
		args: []string{"land", "--jobs=0", "--repo", "."},
		want: "--jobs needs a positive count",
	}, {
		name: "commit: an unknown flag is a usage error",
		args: []string{"commit", "--no-such-flag", "-m", "feat(x): y", "a.go"},
		want: "unknown flag",
	}, {
		name: "diff: --staged and --range are mutually exclusive",
		args: []string{"diff", "--staged", "--range", "HEAD~1..HEAD"},
		want: "--staged and --range are mutually exclusive",
	}, {
		name: "diff: --staged and --unstaged are mutually exclusive",
		args: []string{"diff", "--staged", "--unstaged"},
		want: "--staged and --unstaged are mutually exclusive",
	}, {
		// docs/USAGE.md's "Invalid combinations" table lists this pair
		// generically, not scoped to commit: unenforced on diff, `rgit
		// diff --porcelain --quiet` would exit 0 printing nothing,
		// indistinguishable from "nothing to commit".
		name: "diff: --porcelain and --quiet are mutually exclusive",
		args: []string{"diff", "--porcelain", "--quiet"},
		want: "--porcelain and --quiet are mutually exclusive",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, stderr, code := runApp(t, append([]string{"-C", cwd}, tc.args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
			qt.Assert(t, qt.StringContains(stderr, tc.want))
		})
	}
}

// TestRun_ChdirBeforeCommand pins the global -C flag against git's own: the
// repository is resolved from <path> instead of the process working
// directory, on every command that opens one. Each case runs from a
// directory that is not a repository at all, so a subcommand that still
// reached for the working directory fails rather than quietly agreeing --
// which is why one test covers all five: the threading is per-call-site,
// and a call site left passing the working directory compiles fine.
func TestRun_ChdirBeforeCommand(t *testing.T) {
	repo := chdirTempRepo(t)
	writeAppFile(t, repo, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	writeAppFile(t, repo, "pkg/deep/c.go", "package deep\n\nfunc C() int {\n\treturn 1\n}\n")
	gitOut(t, repo, "add", "-A")

	// Still standing in the repository: git documents `-C ""` as a no-op,
	// not as an error and not as "the root".
	t.Run(`-C "" is a no-op`, func(t *testing.T) {
		stdout, _, code := runApp(t, "-C", "", "diff", "--porcelain")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "a.go"))
	})

	outside := t.TempDir()
	t.Chdir(outside)

	t.Run("diff", func(t *testing.T) {
		stdout, _, code := runApp(t, "-C", repo, "diff", "--porcelain")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "a.go\tA"))
	})

	// Two -C options are cumulative, the second read relative to the first,
	// and the pair lands on a subdirectory -- so this also pins that the
	// invocation prefix comes from where -C put us: a bare "c.go" resolves
	// against pkg/deep while output stays root-relative, exactly as it does
	// for a caller who actually stood there (TestRun_DiffFromSubdirectory).
	t.Run("cumulative, second relative to the first", func(t *testing.T) {
		stdout, _, code := runApp(t, "-C", repo, "-C", "pkg/deep", "diff", "--porcelain", "c.go")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "pkg/deep/c.go"))
	})

	t.Run("blame", func(t *testing.T) {
		stdout, _, code := runApp(t, "-C", repo, "blame", "a.go:B")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "func B()"))
	})

	t.Run("log", func(t *testing.T) {
		stdout, _, code := runApp(t, "-C", repo, "log", "a.go:B")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
	})

	t.Run("context", func(t *testing.T) {
		stdout, _, code := runApp(t, "-C", repo, "context")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
	})

	// Last: this one writes, so every read-only case above sees the same
	// worktree.
	t.Run("commit", func(t *testing.T) {
		stdout, _, code := runApp(t, "-C", repo, "commit", "-m", "fix(a): bump A", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "a.go:A"))
		qt.Assert(t, qt.StringContains(gitOut(t, repo, "cat-file", "-p", "HEAD:a.go"), "return 111"))
	})
}

// TestRun_ChdirRefusals pins the shapes -C refuses, and the code each
// exits with: git reports a missing directory argument as a usage error
// (129) and a directory it cannot enter as a fatal (128), and rgit's own
// table already spells both. The bad directory is validated whatever
// follows it, including a command that never opens a repository -- git
// chdirs before it dispatches, so `doctor` cannot be the one invocation
// where a broken -C passes silently.
func TestRun_ChdirRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gittest.Write(t, dir, "a.go", "")

	for _, tc := range []struct {
		name string
		args []string
		want string
		code exitcode.Code
	}{{
		name: "no directory given",
		args: []string{"-C"},
		want: "no directory given for '-C'",
		code: exitcode.InvalidUsage,
	}, {
		// git rejects the glued spelling as an unknown option; rgit exits
		// the same 129 but names the fix, since -C exists here precisely
		// for callers writing git-shaped commands from memory.
		name: "glued -C<path>",
		args: []string{"-C" + dir, "diff"},
		want: "separate argument",
		code: exitcode.InvalidUsage,
	}, {
		name: "nonexistent directory",
		args: []string{"-C", filepath.Join(dir, "no-such-dir"), "diff"},
		want: "cannot change to",
		code: exitcode.GitFailure,
	}, {
		name: "not a directory",
		args: []string{"-C", filepath.Join(dir, "a.go"), "doctor"},
		want: "not a directory",
		code: exitcode.GitFailure,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, stderr, code := runApp(t, tc.args...)
			qt.Assert(t, qt.Equals(code, tc.code))
			qt.Assert(t, qt.StringContains(stderr, tc.want))
		})
	}
}

// TestRun_CommitStagesOneSymbol is the happy path through the whole
// surface: classification, target building, synthesis, the real git commit,
// and the per-target listing git cannot produce itself.
func TestRun_CommitStagesOneSymbol(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 222\n}\n")

	stdout, _, code := runApp(t, "-C", dir, "commit", "-m", "fix(a): bump A", "a.go:A")

	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "a.go:A"))

	// Only A's extent was staged; B's worktree edit stayed behind.
	committed := gitOut(t, dir, "cat-file", "-p", "HEAD:a.go")
	qt.Assert(t, qt.StringContains(committed, "return 111"))
	qt.Assert(t, qt.StringContains(committed, "return 2\n"))
	qt.Assert(t, qt.Not(qt.StringContains(committed, "return 222")))
}

// TestRun_CommitDryRunAndPorcelain pins the two output modes against each
// other on the same targets: --dry-run must write nothing, and --porcelain
// must emit records with no human preamble.
func TestRun_CommitDryRunAndPorcelain(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	before := gittest.Head(t.Context(), t, dir)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	plain, _, code := runApp(t, "-C", dir, "commit", "--dry-run", "-m", "fix(a): bump", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(plain, "dry run:"))

	records, _, code := runApp(t, "-C", dir, "commit", "--dry-run", "--porcelain", "-m", "fix(a): bump", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Not(qt.StringContains(records, "dry run:")))
	qt.Assert(t, qt.StringContains(records, "a.go\tA\t"))
	for line := range strings.SplitSeq(strings.TrimRight(records, "\n"), "\n") {
		qt.Assert(t, qt.Equals(len(strings.Split(line, "\t")), 4))
	}

	// Neither wrote anything: HEAD is where it was.
	qt.Assert(t, qt.Equals(gittest.Head(t.Context(), t, dir), before))
}

// TestRun_CommitQuietSuppressesStdoutOnly separates output from
// diagnostics: -q silences the summary and the listing, while the warning
// for a target with nothing to commit still reaches stderr.
func TestRun_CommitQuietSuppressesStdoutOnly(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	stdout, stderr, code := runApp(t, "-C", dir, "commit", "-q", "-m", "fix(a): bump", "a.go:A", "a.go:B")

	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, ""))
	qt.Assert(t, qt.StringContains(stderr, "has no uncommitted changes"))
	qt.Assert(t, qt.StringContains(gitOut(t, dir, "cat-file", "-p", "HEAD:a.go"), "return 111"))
}

// TestRun_CommitExitCodes covers the mapped failures that need a real
// repository to reach: a contradiction between the two spellings of one
// path, an unresolvable anchor, and every named target already clean.
func TestRun_CommitExitCodes(t *testing.T) {
	t.Parallel()

	t.Run("one path named both ways is exit 5", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 3\n}\n\nfunc B() int {\n\treturn 2\n}\n")
		_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "fix(a): x", "a.go", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.ContradictoryAnchors))
		qt.Assert(t, qt.StringContains(stderr, "named both as a path and as a symbol anchor"))
	})

	// A directory pathspec is the same contradiction as naming the file
	// itself: `git add src` stages every byte of src/f.go, and the anchor
	// target then overwrites that entry with its synthesized blob.
	t.Run("a directory pathspec covering the anchored file is exit 5", func(t *testing.T) {
		t.Parallel()
		dir, _ := gittest.RepoWithFile(t.Context(), t, "src/f.go", "package a\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n", "chore: initial")
		writeAppFile(t, dir, "src/f.go", "package a\n\nfunc A() int {\n\treturn 3\n}\n\nfunc B() int {\n\treturn 4\n}\n")
		_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "fix(a): x", "src", "src/f.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.ContradictoryAnchors))
		qt.Assert(t, qt.StringContains(stderr, "named both as a path and as a symbol anchor"))
	})

	t.Run("an unresolvable anchor is exit 3", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "fix(a): x", "a.go:NoSuchSymbol")
		qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
		qt.Assert(t, qt.StringContains(stderr, "NoSuchSymbol"))
	})

	// "NoSuchSymbol" above is beyond suggest's maxDistance=3 from either
	// A or B, so it never produces a candidate at all -- it cannot catch a
	// regression that only drops did-you-mean candidates while leaving the
	// bare exit-3 unresolved case intact. "DoesExit" is one insertion away
	// from "DoesExist" (edit distance 1, well inside maxDistance), so
	// synth's classify actually has a candidate to lose here (fix(synth):
	// keep did-you-mean candidates on the commit path).
	t.Run("an unresolvable anchor close to a real one suggests it", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		writeAppFile(t, dir, "b.go", "package a\n\nfunc DoesExist() int {\n\treturn 1\n}\n")
		_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "fix(a): x", "b.go:DoesExit")
		qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
		qt.Assert(t, qt.StringContains(stderr, "did you mean: DoesExist?"))
	})

	t.Run("every target unchanged is exit 11 and names each skipped target", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n")
		_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "fix(a): x", "a.go:A", "a.go:B")
		qt.Assert(t, qt.Equals(code, exitcode.NothingToCommit))
		qt.Assert(t, qt.StringContains(stderr, "target 'a.go:A' has no uncommitted changes"))
		qt.Assert(t, qt.StringContains(stderr, "target 'a.go:B' has no uncommitted changes"))
	})

	t.Run("--allow-empty suppresses exit 11", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		_, _, code := runApp(t, "-C", dir, "commit", "--allow-empty", "-m", "chore: empty", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
	})

	t.Run("gitignored untracked file is exit 7", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		writeAppFile(t, dir, ".gitignore", "secret.log\n")
		gittest.Commit(t.Context(), t, dir, "chore: ignore secrets")
		writeAppFile(t, dir, "secret.log", "token\n")
		_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: leak", "secret.log")
		qt.Assert(t, qt.Equals(code, exitcode.PathRefused))
		qt.Assert(t, qt.StringContains(stderr, "gitignored and untracked"))
		qt.Assert(t, qt.StringContains(stderr, "git add -f secret.log"))
	})
}

// TestRun_CommitWarnsOnNonConventionalMessage pins the advisory: the shape
// check writes to stderr and must never change the outcome.
func TestRun_CommitWarnsOnNonConventionalMessage(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 9\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "just some words", "a.go:A")

	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stderr, "does not look like"))
}

// TestRun_PathEscapeIsRefused covers the one piece of path safety rgit owns
// rather than delegating to git, on both subcommands and in both spellings.
//
// The escape check runs on a path that classified successfully, so a
// nonexistent "../outside.go" never reaches it -- rule 6 rejects it first,
// for a different reason and with a different message. --file skips
// classification entirely and goes straight to it; the positional case
// needs a file that genuinely exists above the root to get that far.
func TestRun_AbsoluteWorktreePathIsAccepted(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "sub/a.go", "package a\n\nfunc A() int {\n\treturn 1\n}\n")
	gittest.Commit(t.Context(), t, dir, "chore: sub")
	writeAppFile(t, dir, "sub/a.go", "package a\n\nfunc A() int {\n\treturn 2\n}\n")
	abs := filepath.Join(dir, "sub", "a.go")

	_, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "-m", "chore: x", abs)
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	_, stderr, code = runApp(t, "-C", dir, "diff", abs)
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	_, stderr, code = runApp(t, "-C", dir, "diff", abs+":A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	_, stderr, code = runApp(t, "-C", filepath.Join(dir, "sub"), "commit", "--dry-run", "-m", "chore: x", abs)
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	_, stderr, code = runApp(t, "-C", dir, "log", abs+":A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
}

func TestRun_PathEscapeIsRefused(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	outside := filepath.Join(filepath.Dir(dir), "outside.go")
	if err := os.WriteFile(outside, []byte("package outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"commit", "-m", "feat(x): y", "--file", "../outside.go"},
		{"diff", "--file", "../outside.go"},
		{"commit", "-m", "feat(x): y", "--sym", "../outside.go:Thing"},
		{"commit", "-m", "feat(x): y", "../outside.go"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			_, stderr, code := runApp(t, append([]string{"-C", dir}, args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
			qt.Assert(t, qt.StringContains(stderr, "escapes the repository root"))
		})
	}
}

// TestRun_MalformedSymIsRefused pins that a --sym value with no name is
// rejected on both commands rather than silently ignored, which would
// leave a caller reading an unfiltered diff believing it was filtered.
func TestRun_MalformedSymIsRefused(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	for _, args := range [][]string{
		{"commit", "-m", "feat(x): y", "--sym", "a.go"},
		{"diff", "--sym", "a.go"},
	} {
		_, stderr, code := runApp(t, append([]string{"-C", cwd}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "malformed --sym value"))
	}
}

// TestRun_DiffScopesAndOutput walks the diff surface: the default scope,
// --porcelain's records, --sym filtering, and the --quiet/--exit-code pair
// that makes it scriptable.
func TestRun_DiffScopesAndOutput(t *testing.T) {
	t.Parallel()
	setupDirty := func(t *testing.T) string {
		t.Helper()
		dir := tempRepo(t)
		writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
		return dir
	}
	setupDirtyWithDuplicate := func(t *testing.T) string {
		t.Helper()
		dir := setupDirty(t)
		writeAppFile(t, dir, "dup.go", "package a\n\nfunc init() { println(1) }\n\nfunc init() { println(2) }\n")
		return dir
	}

	t.Run("clean tree prints nothing and exits 0", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		stdout, _, code := runApp(t, "-C", dir, "diff")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stdout, ""))
	})

	t.Run("--quiet on a clean tree exits 0", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		stdout, _, code := runApp(t, "-C", dir, "diff", "--quiet")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stdout, ""))
	})

	t.Run("default scope attributes the hunk to its symbol", func(t *testing.T) {
		t.Parallel()
		dir := setupDirty(t)
		stdout, _, code := runApp(t, "-C", dir, "diff")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "a.go"))
		qt.Assert(t, qt.StringContains(stdout, "A"))
	})

	t.Run("--porcelain emits five tab-separated fields", func(t *testing.T) {
		t.Parallel()
		dir := setupDirty(t)
		stdout, _, code := runApp(t, "-C", dir, "diff", "--porcelain")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		for line := range strings.SplitSeq(strings.TrimRight(stdout, "\n"), "\n") {
			qt.Assert(t, qt.Equals(len(strings.Split(line, "\t")), 5))
		}
		qt.Assert(t, qt.StringContains(stdout, "a.go\tA\tMOD\t"))
	})

	t.Run("--sym filters to one anchor", func(t *testing.T) {
		t.Parallel()
		dir := setupDirty(t)
		stdout, _, code := runApp(t, "-C", dir, "diff", "--porcelain", "--sym", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "a.go\tA\t"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "\tB\t")))
	})

	t.Run("--exit-code reports a dirty tree as 1", func(t *testing.T) {
		t.Parallel()
		dir := setupDirty(t)
		_, _, code := runApp(t, "-C", dir, "diff", "--exit-code")
		qt.Assert(t, qt.Equals(code, exitcode.Code(1)))
	})

	t.Run("--quiet implies --exit-code and prints nothing", func(t *testing.T) {
		t.Parallel()
		dir := setupDirty(t)
		stdout, _, code := runApp(t, "-C", dir, "diff", "--quiet")
		qt.Assert(t, qt.Equals(code, exitcode.Code(1)))
		qt.Assert(t, qt.Equals(stdout, ""))
	})

	t.Run("an unresolvable --sym is refused, not reported clean", func(t *testing.T) {
		t.Parallel()
		dir := setupDirty(t)
		_, stderr, code := runApp(t, "-C", dir, "diff", "--sym", "a.go:NoSuchSymbol")
		qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
		qt.Assert(t, qt.StringContains(stderr, "NoSuchSymbol"))
	})

	// docs/ANCHORS.md's ordinal-anchor advisory, mirrored from commit onto
	// diff's own --sym form: an anchor resolved by position warns on
	// stderr, but only when it is actually ordinal-shaped.
	t.Run("an ordinal --sym anchor warns", func(t *testing.T) {
		t.Parallel()
		dir := setupDirtyWithDuplicate(t)
		_, stderr, code := runApp(t, "-C", dir, "diff", "--sym", "dup.go:init#2")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stderr, "dup.go:init#2"))
		qt.Assert(t, qt.StringContains(stderr, "positional"))
	})

	t.Run("a uniquely named --sym anchor does not warn", func(t *testing.T) {
		t.Parallel()
		dir := setupDirtyWithDuplicate(t)
		_, stderr, code := runApp(t, "-C", dir, "diff", "--sym", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Not(qt.StringContains(stderr, "positional")))
	})
}

// TestRun_DiffDialsNoLanguageServer: diff rows come from tree-sitter alone,
// so a server that cannot be reached leaves no ts-only notice behind.
func TestRun_DiffDialsNoLanguageServer(t *testing.T) {
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 222\n}\n")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("RGIT_LSP_SOCKET", "")

	_, stderr, code := runApp(t, "-C", dir, "diff")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, tsOnlyNotice)))
}

func TestRun_DiffStatIsAcceptedNoOp(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	plain, plainErr, code := runApp(t, "-C", dir, "diff")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Not(qt.Equals(plain, "")))

	withStat, stderr, code := runApp(t, "-C", dir, "diff", "--stat")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "unknown flag")))
	qt.Assert(t, qt.Equals(withStat, plain))
	qt.Assert(t, qt.Equals(stderr, plainErr))
}

// TestRun_DiffNamesAndParentShorthand covers --name-only/--name-status, built
// from the report's own rows, and git's REV^! spelling of one commit's diff.
func TestRun_DiffNamesAndParentShorthand(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 222\n}\n")
	writeAppFile(t, dir, "new.txt", "new\n")

	stdout, stderr, code := runApp(t, "-C", dir, "diff", "--name-only")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Equals(stdout, "a.go\nnew.txt\n"))

	stdout, _, code = runApp(t, "-C", dir, "diff", "--name-status")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, "a.go\tMOD\nnew.txt\tUNTRACKED\n"))

	_, _, code = runApp(t, "-C", dir, "diff", "--name-only", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))

	gittest.Commit(t.Context(), t, dir, "fix: bump both")
	shorthand, stderr, code := runApp(t, "-C", dir, "diff", "--porcelain", "HEAD^!")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	ranged, _, _ := runApp(t, "-C", dir, "diff", "--porcelain", "HEAD^..HEAD")
	qt.Assert(t, qt.Equals(shorthand, ranged))
	qt.Assert(t, qt.StringContains(shorthand, "a.go\tA\tMOD"))
}

// TestRun_DiffForwardsWhitespaceAndContext: -w and -U<n> reach both git
// calls, so the patch is git's own for those flags and a file whose only
// change is whitespace leaves the report as it leaves the patch.
func TestRun_DiffForwardsWhitespaceAndContext(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "ws.go", "package a\n\nfunc W() int {\n\treturn 1\n}\n")
	gittest.Commit(t.Context(), t, dir, "chore: add ws")
	writeAppFile(t, dir, "ws.go", "package a\n\nfunc W() int {\n\t\treturn 1\n}\n")
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 222\n}\n")

	stdout, stderr, code := runApp(t, "-C", dir, "diff", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, "ws.go\t"))

	stdout, stderr, code = runApp(t, "-C", dir, "diff", "--porcelain", "-w")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Equals(stdout, "a.go\tB\tMOD\t1\t1\n"))

	// -U implies the patch, as in git.
	stdout, stderr, code = runApp(t, "-C", dir, "diff", "--ignore-all-space", "-U0")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	patch := gitOut(t, dir, "diff", "-w", "-U0")
	qt.Assert(t, qt.Not(qt.StringContains(patch, "ws.go")))
	qt.Assert(t, qt.IsTrue(strings.HasSuffix(stdout, patch)), qt.Commentf("%s", stdout))

	_, stderr, code = runApp(t, "-C", dir, "diff", "-U0", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, "-U/--unified implies --patch"))

	// -b is forwarded like -w; colour flags are accepted and never colour.
	stdout, stderr, code = runApp(t, "-C", dir, "diff", "--porcelain", "-b", "--no-color", "--color=never")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "ws.go")))

	// An unknown revision gives one line, not the git invocation.
	_, stderr, code = runApp(t, "-C", dir, "diff", "--range", "nosuch..HEAD")
	qt.Assert(t, qt.Equals(code, exitcode.GitFailure))
	qt.Assert(t, qt.Equals(stderr, "rgit: not a valid revision range: nosuch..HEAD\n"))

	help, _, _ := runApp(t, "diff", "--help")
	qt.Assert(t, qt.Not(qt.StringContains(help, "default -1")))
}

// TestRun_DiffPatchFlag covers -p/--patch on rgit diff: it reaches git and
// carries real content, is mutually exclusive with --porcelain the same way
// --quiet already is, and -- the requirement the design settled on --
// leaves the non--patch default output completely untouched. That last
// case is proven structurally rather than by a hand-copied expected
// string: runDiff's own render block is `RenderText(report)` plus, only
// when -p was given, the patch appended after it -- so calling
// diffpkg.Run/RenderText directly with the identical Options (Patch left
// false) and comparing byte-for-byte against the CLI's own default output
// is what would catch an accidental extra byte on the non-patch path,
// without this test also being the thing that goes stale the next time
// RenderText's own format changes.
func TestRun_DiffPatchFlag(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	t.Run("default output is unchanged by the patch feature's existence", func(t *testing.T) {
		t.Parallel()
		stdout, _, code := runApp(t, "-C", dir, "diff")
		qt.Assert(t, qt.Equals(code, exitcode.Success))

		repo := gitx.New(dir)
		report, err := diffpkg.Run(t.Context(), repo, dir, diffpkg.Options{})
		if err != nil {
			t.Fatalf("diffpkg.Run: %v", err)
		}
		qt.Assert(t, qt.Equals(stdout, diffpkg.RenderText(report)))
	})

	t.Run("-p/--patch includes the real patch body after the report", func(t *testing.T) {
		t.Parallel()
		for _, flag := range []string{"-p", "--patch"} {
			t.Run(flag, func(t *testing.T) {
				t.Parallel()
				stdout, _, code := runApp(t, "-C", dir, "diff", flag)
				qt.Assert(t, qt.Equals(code, exitcode.Success))
				qt.Assert(t, qt.StringContains(stdout, "a.go"))
				qt.Assert(t, qt.StringContains(stdout, "diff --git"))
				qt.Assert(t, qt.StringContains(stdout, "return 111"))
			})
		}
	})

	t.Run("--porcelain and --patch are mutually exclusive", func(t *testing.T) {
		t.Parallel()
		_, stderr, code := runApp(t, "-C", dir, "diff", "--porcelain", "--patch")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "mutually exclusive"))
	})

	t.Run("--quiet suppresses the patch body too", func(t *testing.T) {
		t.Parallel()
		stdout, _, code := runApp(t, "-C", dir, "diff", "--patch", "--quiet")
		qt.Assert(t, qt.Equals(code, exitcode.Code(1)))
		qt.Assert(t, qt.Equals(stdout, ""))
	})
}

// TestRun_DiffPatchIsGitPatchByteForByte is the regression for the
// control-byte strip reaching the patch body: -p promises git's own patch,
// so a changed line holding a form feed must arrive with it. Before, the
// strip deleted the byte and the patch was a patch git never produced --
// and could no longer be applied.
func TestRun_DiffPatchIsGitPatchByteForByte(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int {\n\tprintln(\"x\f y\")\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	stdout, stderr, code := runApp(t, "-C", dir, "diff", "-p")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	patch := gitOut(t, dir, "-c", "core.quotePath=false", "diff")
	qt.Assert(t, qt.StringContains(stdout, patch))
	qt.Assert(t, qt.IsTrue(strings.HasSuffix(stdout, patch)), qt.Commentf("patch tail = %q; want %q", stdout, patch))
}

// TestRun_DiffFromSubdirectory pins git's own rule: a path is relative to
// where you stand, while output stays root-relative.
// TestRun_DiffVerifiesARevisionOnce pins that a positional is asked of
// rev-parse once, not once to collect range ends and again to classify it.
func TestRun_DiffVerifiesARevisionOnce(t *testing.T) {
	dir := tempRepo(t)
	bin, countFile := gittest.CountingGit(t, "--verify")
	t.Setenv("PATH", bin)

	_, stderr, code := runApp(t, "-C", dir, "diff", "HEAD")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr = %q", stderr))
	info, err := os.Stat(countFile)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(info.Size(), int64(1)))
}

func TestRun_DiffFromSubdirectory(t *testing.T) {
	dir := chdirTempRepo(t)
	writeAppFile(t, dir, "pkg/deep/c.go", "package deep\n\nfunc C() int {\n\treturn 1\n}\n")
	gitOut(t, dir, "add", "-A")

	t.Chdir(filepath.Join(dir, "pkg", "deep"))
	stdout, _, code := runApp(t, "diff", "--porcelain", "c.go")

	qt.Assert(t, qt.Equals(code, exitcode.Success))
	// Named as c.go from pkg/deep, reported as pkg/deep/c.go.
	qt.Assert(t, qt.StringContains(stdout, "pkg/deep/c.go"))
}

// TestExpandGPGSignShorthand pins the argv rewrite that makes git's own -S
// spelling work. pflag resolves an optional-value shorthand's NoOptDefVal
// before it looks for an attached value, so registering -S directly makes
// git's idiomatic -Skeyid parse as a chain of nonexistent single-letter
// flags. Rewriting the token before Parse sidesteps that entirely.
//
// The rule is getopt's, which is git's: for a short option taking an
// optional argument, whatever follows in the same token IS the argument.
// So -Ss means the key "s", not "sign plus signoff" -- the reason this
// cannot be a general shorthand-chain expansion.
// TestExtForFailedSym pins the lookup directly against
// *resolve.ResolveError's own Path field, which validateSym
// (internal/diff/run.go) populates: two ResolveErrors naming the
// identical bare anchor but different Paths must resolve to their own
// file's extension, the exact collision the prior allSyms-name-matching
// implementation could not tell apart.
func TestExtForFailedSym(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		rerr    *resolve.ResolveError
		wantExt string
		wantOK  bool
	}{
		{
			name:    "path present",
			rerr:    &resolve.ResolveError{Code: exitcode.UnsupportedLanguage, Anchor: "Shared", Path: "a.sql"},
			wantExt: ".sql",
			wantOK:  true,
		},
		{
			name:    "a different file sharing the same bare anchor name",
			rerr:    &resolve.ResolveError{Code: exitcode.UnsupportedLanguage, Anchor: "Shared", Path: "b.sql"},
			wantExt: ".sql",
			wantOK:  true,
		},
		{
			name:   "no path set",
			rerr:   &resolve.ResolveError{Code: exitcode.UnsupportedLanguage, Anchor: "Shared"},
			wantOK: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ext, ok := extForFailedSym(tc.rerr)
			qt.Assert(t, qt.Equals(ok, tc.wantOK))
			qt.Assert(t, qt.Equals(ext, tc.wantExt))
		})
	}
}

func TestExpandGPGSignShorthand(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   []string
		want []string
	}{
		{"bare -S", []string{"-S", "a.go"}, []string{"--gpg-sign", "a.go"}},
		{"attached key id", []string{"-SDEADBEEF"}, []string{"--gpg-sign=DEADBEEF"}},
		{"single-letter key id", []string{"-Ss"}, []string{"--gpg-sign=s"}},
		{"long form untouched", []string{"--gpg-sign=X"}, []string{"--gpg-sign=X"}},
		{"other shorthands untouched", []string{"-s", "-m", "x"}, []string{"-s", "-m", "x"}},
		{"nothing after -- is rewritten", []string{"--", "-Sfile"}, []string{"--", "-Sfile"}},
		{"a lone dash is not a flag", []string{"-"}, []string{"-"}},
		// -m takes a separate value, so the token after it is a message and
		// not a flag: git commits the subject "-S" here, and so must rgit.
		{"-S as -m's value is a message", []string{"-m", "-S", "a.go"}, []string{"-m", "-S", "a.go"}},
		{"-Sfoo as -m's value is a message", []string{"-m", "-Sfoo", "a.go"}, []string{"-m", "-Sfoo", "a.go"}},
		{"-S after an inline -m value", []string{"--message=x", "-S"}, []string{"--message=x", "--gpg-sign"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var f commitFlags
			fs := newTargetFlagSet("commit", &f.syms, &f.files)
			registerCommitFlags(fs, &f)
			got := expandGPGSignShorthand(fs, tc.in)
			qt.Assert(t, qt.DeepEquals(got, tc.want))
		})
	}
}

// TestRestoreDoubleDash_ReconstructsThroughRealPflag proves the actual
// wiring cli.ClassifyArgs's rule 1 depends on. fs.Args() alone loses the
// fact that "--" was ever present; only a real pflag.FlagSet's own
// ArgsLenAtDash says where it was, and internal/cli's own precedence_test.go
// covers rule 1 with a hand-built slice that already contains "--" --
// never touching this function at all. A regression here (say, pflag
// changing what ArgsLenAtDash reports, or an off-by-one in the splice)
// would still pass `go test -short ./...` without this.
func TestRestoreDoubleDash_ReconstructsThroughRealPflag(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"-- present after a flag value", []string{"--sym", "a.go:A", "--", "b.go:B", "weird"}, []string{"--", "b.go:B", "weird"}},
		{"-- absent leaves positionals untouched", []string{"--sym", "a.go:A", "pathspec.go"}, []string{"pathspec.go"}},
		{"-- with nothing after it", []string{"a.go", "--"}, []string{"a.go", "--"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var syms, files []string
			fs := newTargetFlagSet("test", &syms, &files)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatalf("Parse(%v): %v", tc.args, err)
			}
			qt.Assert(t, qt.DeepEquals(restoreDoubleDash(fs), tc.want))
		})
	}
}

// TestRun_GPGSignShorthandReachesGit closes the loop through the real
// command surface: -S must trigger signing exactly as --gpg-sign does.
// gpg.program pointed at a binary that always fails turns any signing
// attempt into a deterministic failure, which is proof the flag arrived.
func TestRun_GPGSignShorthandReachesGit(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	gittest.Git(t.Context(), t, dir, "config", "gpg.program", "/bin/false")
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 5\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-SDEADBEEF", "-m", "feat(a): signed", "a.go:A")

	qt.Assert(t, qt.Equals(code, exitcode.GitFailure))
	qt.Assert(t, qt.StringContains(stderr, "sign"))
}

// TestRun_PathspecListsEveryFileItStages asserts a pathspec naming a
// directory lists one row per file it stages, not one aggregate row for
// the whole pathspec, so a caller can see what moved under it, not merely
// that something did. `rgit diff` already breaks the same change down per
// file, and the two are supposed to agree.
//
// Each row also has to match git's own numstat for that file, since the
// aggregate it replaced did.
func TestRun_PathspecListsEveryFileItStages(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "apps/svc/one.go", "package svc\n\nfunc One() int {\n\treturn 1\n}\n")
	writeAppFile(t, dir, "apps/svc/notes.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "chore: fixture")

	writeAppFile(t, dir, "apps/svc/one.go", "package svc\n\nfunc One() int {\n\treturn 111\n}\n")
	writeAppFile(t, dir, "apps/svc/notes.txt", "x\ny\nz\n")
	writeAppFile(t, dir, "apps/svc/two.go", "package svc\n\nfunc Two() int {\n\treturn 2\n}\n")

	stdout, _, code := runApp(t, "-C", dir, "commit", "--dry-run", "--porcelain", "-m", "chore: svc", "apps/svc")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	got := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimRight(stdout, "\n"), "\n") {
		f := strings.Split(line, "\t")
		qt.Assert(t, qt.Equals(len(f), 4))
		got[f[0]] = f[2] + "/" + f[3]
	}
	want := map[string]string{
		"apps/svc/one.go":    "1/1",
		"apps/svc/notes.txt": "2/0",
		"apps/svc/two.go":    "5/0",
	}
	qt.Assert(t, qt.DeepEquals(got, want))
}

// TestRun_CleanPathspecIsUnchanged pins that an existing clean tracked file, directory or "."
// is an unchanged target (exit 11, omitted from the listing), and that a path matching nothing
// fails in a dry run as git add does.
func TestRun_CleanPathspecIsUnchanged(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "kept/keep.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "chore: fixture")

	for _, target := range []string{"kept", "kept/keep.txt", "."} {
		stdout, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "--porcelain", "-m", "chore: none", target)
		qt.Assert(t, qt.Equals(code, exitcode.NothingToCommit), qt.Commentf("%s: %s", target, stderr))
		qt.Assert(t, qt.Equals(stdout, ""))
	}

	_, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "-m", "chore: none", "--", "missing.txt")
	qt.Assert(t, qt.Equals(code, exitcode.GitFailure))
	qt.Assert(t, qt.StringContains(stderr, "did not match any files"))
}

// assertShellParses feeds script through "<shell> -n", the cheapest
// possible proof an emitted completion script is not garbage -- a script
// that fails to parse is the most obvious way this feature could break,
// and it costs one process fork to rule out. Skips when the shell binary
// is not on PATH, the same way resolver_test.go treats a missing gopls:
// a missing cross-check is never a failure.
func assertShellParses(t *testing.T, shell, script string) {
	t.Helper()
	path, err := exec.LookPath(shell)
	if err != nil {
		t.Skipf("%s not on PATH", shell)
	}
	f := filepath.Join(t.TempDir(), "rgit-completion")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), path, "-n", f).CombinedOutput(); err != nil { //nolint:gosec // parser test invokes the discovered shell with a generated fixture
		t.Fatalf("%s -n %s: %v: %s", shell, f, err, out)
	}
}

// assertPwshParses asks PowerShell's own parser to validate the emitted script.
// PowerShell has no shellcheck-style -n switch, so this uses the parser API
// without executing the registration or completer.
func assertPwshParses(t *testing.T, script string) {
	t.Helper()
	path, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not on PATH")
	}

	file := filepath.Join(t.TempDir(), "rgit-completion.ps1")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}

	const parseScript = `
$tokens = $null
$errors = $null
[void][System.Management.Automation.Language.Parser]::ParseFile(
    $env:RGIT_COMPLETION_SCRIPT,
    [ref]$tokens,
    [ref]$errors)
if ($null -ne $errors -and $errors.Count -gt 0) {
    $errors | ForEach-Object { $_.ToString() }
    exit 1
}
`
	cmd := exec.CommandContext(t.Context(), path, "-NoProfile", "-NonInteractive", "-Command", parseScript) //nolint:gosec // parser test invokes the discovered PowerShell with generated input
	cmd.Env = append(os.Environ(), "RGIT_COMPLETION_SCRIPT="+file)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pwsh parser: %v: %s", err, output)
	}
}

// TestRun_Completion covers the completion subcommand: a script for each
// supported shell, syntactically valid by its own shell's judgment, and
// the usage error docs/CODES.md gives every other malformed argument for
// anything else.
func TestRun_Completion(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	t.Run("bash", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", cwd, "completion", "bash")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "complete -F _rgit_completion rgit"))
		qt.Assert(t, qt.StringContains(stdout, "rgit symbols"))
		// docs/USAGE.md § Help: -h is --help's equivalent at the top level
		// and on every subcommand -- fifteen word lists (rgitSubcommands at
		// the first word and again after help, plus each of
		// diff/commit/show/blame/log/context/languages/doctor/
		// completion/symbols/find/land/release's own flags).
		qt.Assert(t, qt.Equals(strings.Count(stdout, "-h --help"), 15))
		assertShellParses(t, "bash", stdout)
	})

	t.Run("zsh", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", cwd, "completion", "zsh")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "compdef _rgit rgit"))
		qt.Assert(t, qt.StringContains(stdout, "rgit symbols"))
		qt.Assert(t, qt.Equals(strings.Count(stdout, "-h --help"), 15))
		assertShellParses(t, "zsh", stdout)
	})

	t.Run("fish", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", cwd, "completion", "fish")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "complete -c rgit -f -a '(__rgit_complete)'"))
		qt.Assert(t, qt.StringContains(stdout, "rgit symbols"))
		qt.Assert(t, qt.Equals(strings.Count(stdout, "-h --help"), 15))
		assertShellParses(t, "fish", stdout)
	})

	t.Run("pwsh", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", cwd, "completion", "pwsh")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "Register-ArgumentCompleter -Native -CommandName rgit"))
		qt.Assert(t, qt.StringContains(stdout, "param($wordToComplete, $commandAst, $cursorPosition)"))
		qt.Assert(t, qt.StringContains(stdout, "[System.Management.Automation.CompletionResult]::new"))
		qt.Assert(t, qt.StringContains(stdout, "--follow-rename"))
		qt.Assert(t, qt.Equals(strings.Count(stdout, "-h --help"), 14))
		assertPwshParses(t, stdout)
	})

	t.Run("--help prints usage and exits 0", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", cwd, "completion", "--help")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stdout, completionHelp))
		qt.Assert(t, qt.Equals(stderr, ""))
	})

	t.Run("help after shell prints usage and exits 0", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			shell string
			help  string
		}{
			{"bash --help", "bash", "--help"},
			{"bash -h", "bash", "-h"},
			{"zsh --help", "zsh", "--help"},
			{"zsh -h", "zsh", "-h"},
			{"fish --help", "fish", "--help"},
			{"fish -h", "fish", "-h"},
			{"pwsh --help", "pwsh", "--help"},
			{"pwsh -h", "pwsh", "-h"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				stdout, stderr, code := runApp(t, "-C", cwd, "completion", tc.shell, tc.help)
				qt.Assert(t, qt.Equals(code, exitcode.Success))
				qt.Assert(t, qt.Equals(stdout, completionHelp))
				qt.Assert(t, qt.Equals(stderr, ""))
			})
		}
	})

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"unknown shell", []string{"completion", "csh"}},
		{"missing shell", []string{"completion"}},
		{"too many args", []string{"completion", "bash", "zsh"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runApp(t, append([]string{"-C", cwd}, tc.args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
			qt.Assert(t, qt.Equals(stdout, ""))
			qt.Assert(t, qt.Not(qt.Equals(stderr, "")))
			if tc.name == "unknown shell" {
				qt.Assert(t, qt.StringContains(stderr, "pwsh"))
			}
		})
	}
}

// TestRun_Languages pins the always-present part of the listing -- the
// eleven grammars every build carries regardless of -tags rgit_sql. Whether
// "sql" itself appears is build-specific and covered separately
// (languages_sql_test.go, languages_nosql_test.go), which is exactly why
// this case avoids asserting either way about it.
func TestRun_Languages(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	stdout, stderr, code := runApp(t, "-C", cwd, "languages")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	for _, want := range []string{"go", ".go", "css", ".css", "typescript", ".ts"} {
		qt.Assert(t, qt.StringContains(stdout, want))
	}
}

// TestRun_LanguagesDocsDrift pins the USAGE.md console dump and ANCHORS.md
// Extensions column to resolve.Languages() / `rgit languages`. SQL is in
// the docs as a tagged-build sample; a binary without -tags rgit_sql
// drops that grammar from both checks so the same case holds in either
// lane.
func TestRun_LanguagesDocsDrift(t *testing.T) {
	t.Parallel()

	usage, err := os.ReadFile("../../docs/USAGE.md")
	qt.Assert(t, qt.IsNil(err))
	anchors, err := os.ReadFile("../../docs/ANCHORS.md")
	qt.Assert(t, qt.IsNil(err))

	dump, err := usageLanguagesConsole(string(usage))
	qt.Assert(t, qt.IsNil(err))
	langs := resolve.Languages()
	want := languagesDumpForBuild(dump, langs)

	stdout, stderr, code := runApp(t, "-C", t.TempDir(), "languages")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Equals(stdout, want))

	codeExts := languageExtensionSet(langs)
	docExts, err := anchorsTableExtensions(string(anchors))
	qt.Assert(t, qt.IsNil(err))
	haveSQL := false
	for _, l := range langs {
		if l.Name == "sql" {
			haveSQL = true
			break
		}
	}
	if !haveSQL {
		delete(docExts, ".sql")
	}
	for ext := range codeExts {
		if !docExts[ext] {
			t.Errorf("Languages() extension %s missing from ANCHORS.md Extensions column", ext)
		}
	}
	for ext := range docExts {
		if !codeExts[ext] {
			t.Errorf("ANCHORS.md extension %s missing from Languages()", ext)
		}
	}
}

func usageLanguagesConsole(md string) (string, error) {
	const heading = "## Languages"
	i := strings.Index(md, heading)
	if i < 0 {
		return "", fmt.Errorf("docs/USAGE.md: missing %s", heading)
	}
	rest := md[i:]
	const fence = "```console"
	j := strings.Index(rest, fence)
	if j < 0 {
		return "", fmt.Errorf("docs/USAGE.md: missing languages console fence")
	}
	rest = rest[j+len(fence):]
	if n := strings.Index(rest, "\n"); n >= 0 {
		rest = rest[n+1:]
	}
	k := strings.Index(rest, "```")
	if k < 0 {
		return "", fmt.Errorf("docs/USAGE.md: unclosed languages console fence")
	}
	block := rest[:k]
	const prompt = "$ rgit languages\n"
	if !strings.HasPrefix(block, prompt) {
		return "", fmt.Errorf("docs/USAGE.md: languages console missing %q prompt", strings.TrimSuffix(prompt, "\n"))
	}
	return block[len(prompt):], nil
}

func languagesDumpForBuild(dump string, langs []resolve.LanguageInfo) string {
	names := make(map[string]bool, len(langs))
	for _, l := range langs {
		names[l.Name] = true
	}
	var keep []string
	for line := range strings.SplitSeq(strings.TrimRight(dump, "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if names[fields[0]] {
			keep = append(keep, line)
		}
	}
	if len(keep) == 0 {
		return ""
	}
	return strings.Join(keep, "\n") + "\n"
}

func languageExtensionSet(langs []resolve.LanguageInfo) map[string]bool {
	out := map[string]bool{}
	for _, l := range langs {
		for _, ext := range l.Extensions {
			out[ext] = true
		}
	}
	return out
}

func anchorsTableExtensions(md string) (map[string]bool, error) {
	const heading = "## Language support"
	i := strings.Index(md, heading)
	if i < 0 {
		return nil, fmt.Errorf("docs/ANCHORS.md: missing %s", heading)
	}
	rest := md[i:]
	lines := strings.Split(rest, "\n")
	out := map[string]bool{}
	inTable := false
	for _, line := range lines {
		if !strings.HasPrefix(line, "|") {
			if inTable {
				break
			}
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		extCell := strings.TrimSpace(cells[2])
		header := strings.TrimSpace(cells[1])
		if header == "Grammar" || strings.HasPrefix(header, "---") {
			inTable = true
			continue
		}
		inTable = true
		for tok := range strings.SplitSeq(extCell, ",") {
			tok = strings.TrimSpace(tok)
			tok = strings.Trim(tok, "`")
			if strings.HasPrefix(tok, ".") {
				out[tok] = true
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("docs/ANCHORS.md: no extensions in Language support table")
	}
	return out, nil
}

// TestRun_LanguagesPorcelain pins the record shape docs/CODES.md commits to
// -- four tab-separated fields, no header -- against the "go" entry every
// build carries, so this case holds regardless of -tags rgit_sql. Whether a
// "sql" record appears, and what its GATED field reads, is build-specific
// and covered separately (languages_sql_test.go, languages_nosql_test.go).
func TestRun_LanguagesPorcelain(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	stdout, stderr, code := runApp(t, "-C", cwd, "languages", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	// No stray human decoration leaking into the machine form.
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "(build-tag gated)")))

	found := false
	for line := range strings.SplitSeq(strings.TrimRight(stdout, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		qt.Assert(t, qt.Equals(len(fields), 4))
		if fields[0] == "go" {
			found = true
			qt.Assert(t, qt.Equals(fields[1], ".go"))
			qt.Assert(t, qt.Equals(fields[2], "0"))
			qt.Assert(t, qt.Equals(fields[3], "wired"))
		}
	}
	qt.Assert(t, qt.IsTrue(found))
}

// TestRun_LanguagesInRepo pins the advisory filter: a repo with only a
// tracked .go file lists "go" and omits "python" (a grammar this binary
// always compiles in, per TestRun_Languages's own always-present list),
// even though the underlying binary still contains every grammar regardless.
func TestRun_LanguagesInRepo(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t) // commits a.go, a Go file, and nothing else

	stdout, stderr, code := runApp(t, "-C", cwd, "languages", "--in-repo")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "go"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "python")))
}

// TestRun_LanguagesInRepoOutsideRepoErrors pins the other half of the
// contract: --in-repo needs a real repository to scan, unlike plain
// "rgit languages" (TestRun_Languages), and fails clearly rather than
// silently listing nothing or every grammar.
func TestRun_LanguagesInRepoOutsideRepoErrors(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	_, stderr, code := runApp(t, "-C", cwd, "languages", "--in-repo")
	qt.Assert(t, qt.Not(qt.Equals(code, exitcode.Success)))
	qt.Assert(t, qt.Not(qt.Equals(stderr, "")))
}

// TestRun_LanguagesHelpAndUsage covers the non-listing usage error path.
func TestRun_LanguagesHelpAndUsage(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	stdout, stderr, code := runApp(t, "-C", cwd, "languages", "extra")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.Equals(stdout, ""))
	wantUsage := "rgit: languages: unrecognized argument \"extra\"\n" + usageHint(languagesHelp)
	qt.Assert(t, qt.Equals(stderr, wantUsage))
}

// TestRun_Doctor covers the happy path: every section prints, and a real
// test environment always has git on PATH, so the essential check passes
// regardless of which optional tools happen to be installed.
func TestRun_Doctor(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	stdout, stderr, code := runApp(t, "-C", cwd, "doctor")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "[ok]"))
	qt.Assert(t, qt.StringContains(stdout, "git"))
	qt.Assert(t, qt.StringContains(stdout, "Language servers"))
	qt.Assert(t, qt.StringContains(stdout, "Grammars compiled in"))
	qt.Assert(t, qt.StringContains(stdout, "go"))

	// Every resolved row's path starts at the same column, across the
	// Environment and Language servers sections both -- doctor measures one
	// width over the two rather than letting each align only against
	// itself. The byte-exact line shape, including the ok/MISSING status
	// padding, is pinned in internal/prereq's own test; what this adds is
	// that doctor shares a single width across sections.
	//
	// Only found tools are compared: a MISSING row's detail is a prose note,
	// not a path, so " /" would not locate its column. git is always found
	// here, and every language server present on the machine joins it.
	var cols []int
	for line := range strings.SplitSeq(stdout, "\n") {
		if !strings.HasPrefix(line, "  [ok]") {
			continue
		}
		if i := strings.Index(line, " /"); i >= 0 {
			cols = append(cols, i+1)
		}
	}
	qt.Assert(t, qt.IsTrue(len(cols) >= 1))
	for _, c := range cols[1:] {
		qt.Assert(t, qt.Equals(c, cols[0]))
	}
}

// TestRun_DoctorPorcelain pins docs/CODES.md's stable record shape: one
// KIND/NAME/STATUS/DETAIL row per check, no header, and no grammar rows --
// "rgit languages --porcelain" already owns that listing.
func TestRun_DoctorPorcelain(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	stdout, stderr, code := runApp(t, "-C", cwd, "doctor", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "Environment:")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "Grammars compiled in")))

	sawGit := false
	for line := range strings.SplitSeq(strings.TrimRight(stdout, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		qt.Assert(t, qt.Equals(len(fields), 4))
		qt.Assert(t, qt.IsTrue(fields[0] == "env" || fields[0] == "server"))
		if fields[0] == "env" && fields[1] == "git" {
			sawGit = true
			qt.Assert(t, qt.Equals(fields[2], "ok"))
		}
	}
	qt.Assert(t, qt.IsTrue(sawGit))
}

// TestRun_DoctorReportsGitVersion pins that doctor checks git's version, not
// only its presence: the real git on this machine (CONTRIBUTING.md's own
// hard requirement) always meets internal/prereq.MinGitVersion, so both
// output forms carry an "ok" git version row alongside the plain git row.
func TestRun_DoctorReportsGitVersion(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	stdout, _, code := runApp(t, "-C", cwd, "doctor")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "git version"))

	stdout, _, code = runApp(t, "-C", cwd, "doctor", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "env\tgit version\tok\t"))
}

// TestRun_DoctorPorcelainMissingGitIsFatalWithMissingStatus pins that a
// fatal check still gets its normal MISSING record, on top of the usual
// exit 128 -- the porcelain stream is not suppressed by the failure.
func TestRun_DoctorPorcelainMissingGitIsFatalWithMissingStatus(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PATH", t.TempDir())

	stdout, stderr, code := runApp(t, "doctor", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.GitFailure))
	qt.Assert(t, qt.StringContains(stderr, "git"))
	qt.Assert(t, qt.StringContains(stdout, "env\tgit\tMISSING\t"))
}

// TestRun_DoctorDeepReportsReachable pins --deep's own success path: a
// managed socket that actually completes the initialize/initialized
// handshake reports "(reachable)" in the server's Detail column, on top of
// the unchanged on-PATH check. lsptest.ServeMockLSP serves exactly that
// handshake and nothing past it (dial.go's own Dial/Close never sends a
// didOpen), so the mock loop returns cleanly the moment Close tears the
// connection down.
func TestRun_DoctorDeepReportsReachable(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PATH", gittest.PathWithGitOnly(t, "gopls"))
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir()) // never reach a real, already-running daemon at the managed default

	sockPath := filepath.Join(t.TempDir(), "gopls.sock")
	lsptest.Listen(t, sockPath, func(conn net.Conn) {
		_ = lsptest.ServeMockLSP(conn, "[]", lsptest.MockServerHooks{})
	})
	t.Setenv("RGIT_LSP_SOCKET", sockPath)

	stdout, stderr, code := runApp(t, "doctor", "--porcelain", "--deep")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "gopls"))
	qt.Assert(t, qt.StringContains(stdout, "(reachable)"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "degraded")))
}

// TestRun_DoctorDeepReportsDegraded is the other half: a socket that
// accepts but never answers the handshake (the shape a stuck or
// incompatible daemon leaves) reports "(degraded ...)" instead --
// "on PATH" alone is not proof of reachability, which is the whole point
// of --deep existing.
func TestRun_DoctorDeepReportsDegraded(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PATH", gittest.PathWithGitOnly(t, "gopls"))
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir()) // never reach a real, already-running daemon at the managed default

	sockPath := filepath.Join(t.TempDir(), "gopls.sock")
	lsptest.Listen(t, sockPath, lsptest.HangUp)
	t.Setenv("RGIT_LSP_SOCKET", sockPath)

	stdout, _, code := runApp(t, "doctor", "--porcelain", "--deep")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "(degraded"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "(reachable)")))
}

// TestRun_DoctorDeepLeavesMissingServersUnchanged pins the skip guard: a
// server not on PATH at all is never dialed under --deep either -- there is
// nothing to dial, and MISSING already says everything --deep could add.
func TestRun_DoctorDeepLeavesMissingServersUnchanged(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", gittest.PathWithGitOnly(t))

	stdout, _, code := runApp(t, "doctor", "--porcelain", "--deep")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	for line := range strings.SplitSeq(strings.TrimRight(stdout, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if fields[0] != "server" {
			continue
		}
		qt.Assert(t, qt.Equals(fields[2], "MISSING"))
		qt.Assert(t, qt.Not(qt.StringContains(fields[3], "reachable")))
		qt.Assert(t, qt.Not(qt.StringContains(fields[3], "degraded")))
	}
}

// TestRun_DoctorMissingGitIsFatal pins the one check doctor treats as fatal:
// git is what rgit shells out to for everything, so its absence is the
// "genuinely cannot function" case docs/CODES.md's exit 128 covers -- unlike
// a missing language server or the tree-sitter CLI, both informational.
func TestRun_DoctorMissingGitIsFatal(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PATH", t.TempDir()) // a PATH with nothing on it, git included

	_, stderr, code := runApp(t, "doctor")
	qt.Assert(t, qt.Equals(code, exitcode.GitFailure))
	qt.Assert(t, qt.StringContains(stderr, "git"))
}

// TestRun_VersionReportsGrammars pins the first line staying
// byte-identical to what scripts and cmd/rgit-install already parse, and a
// second line reporting optional/gated grammars -- present or explicitly
// "none", so a caller can tell a SQL-enabled binary from a plain one
// without a separate `rgit languages` call. Which word that second line
// carries is build-specific (languages_sql_test.go, languages_nosql_test.go).
func TestRun_VersionReportsGrammars(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	stdout, _, code := runApp(t, "-C", cwd, "--version")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	lines := strings.SplitN(stdout, "\n", 2)
	qt.Assert(t, qt.Equals(lines[0], "rgit v0.0.0-test"))
	qt.Assert(t, qt.StringContains(stdout, "optional grammars:"))

	// A third line names the toolchain and platform. Two binaries can report
	// the same version and still differ here, which is the ambiguity a bug
	// report has to resolve and the reporter never thinks to include. It goes
	// after the grammar line, never on the first, which stays a parsed
	// contract.
	qt.Assert(t, qt.StringContains(stdout, "built with go"))
	qt.Assert(t, qt.StringContains(stdout, runtime.GOOS+"/"+runtime.GOARCH))
}

// TestRun_UnsupportedLanguageGetsNoRebuildHint pins the negative case: a
// language this resolver has never supported (no grammar exists at all,
// gated or otherwise) gets the plain exit-9 refusal with no rebuild
// suggestion -- unlike a genuinely gated miss (languages_sql_test.go,
// languages_nosql_test.go), which does. True regardless of -tags rgit_sql,
// so it belongs in the untagged file rather than either build-specific one.
func TestRun_UnsupportedLanguageGetsNoRebuildHint(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "main.rb", "def main; end\n")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "feat(x): y", "main.rb:main")

	qt.Assert(t, qt.Equals(code, exitcode.UnsupportedLanguage))
	qt.Assert(t, qt.StringContains(stderr, "no grammar registered for main.rb"))
	qt.Assert(t, qt.StringContains(stderr, `extension ".rb"`))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "rgit_sql")))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "rebuild")))
}

// TestRun_UnclassifiableArgReportsRulesConsidered pins the user-visible
// surface of cli.UnresolvedArgError: commit.go's mapStageError-adjacent
// path (its ClassifyArgs call) prints the error verbatim behind "rgit: "
// at exit 129, so a target rule 6 rejects reads as this and not a bare
// "invalid argument" -- with "rules considered" in the message.
func TestRun_UnclassifiableArgReportsRulesConsidered(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	_, stderr, code := runApp(t, "-C", cwd, "commit", "-m", "feat(x): y", "nosuch.go:Nope")

	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, `rgit: cannot classify "nosuch.go:Nope": rules considered:`))
}

// TestRun_ClassifyGitLookupFailureIsExit128 pins that a git path lookup
// dying mid-classification (ls-files) is 128, not 129, for commit, diff,
// the shared FILE:SYMBOL commands, and --sym.
func TestRun_ClassifyGitLookupFailureIsExit128(t *testing.T) {
	dir := tempRepo(t)
	t.Setenv("PATH", gittest.GitShim(t, `case " $* " in *" ls-files "*) echo 'injected ls-files failure' >&2; exit 128 ;; esac`))

	for _, args := range [][]string{
		{"commit", "-m", "feat(x): y", "missing.go:Nope"},
		{"diff", "missing.go:Nope"},
		{"show", "missing.go:Nope"},
		{"blame", "missing.go:Nope"},
		{"log", "missing.go:Nope"},
		{"commit", "-m", "feat(x): y", "--sym", "missing.go:Nope"},
		{"diff", "--sym", "missing.go:Nope"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			_, stderr, code := runApp(t, append([]string{"-C", dir}, args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.GitFailure), qt.Commentf("%s", stderr))
			qt.Assert(t, qt.StringContains(stderr, "injected ls-files failure"))
		})
	}
}

// TestRun_HelpIsPlainText guards a defect that only shows up when something
// reads the output rather than a person skimming it: pflag renders a string
// flag's NoOptDefVal into the usage line as [="<value>"], so --gpg-sign's
// bare-vs-absent sentinel lands in `rgit commit --help`. A NUL-prefixed
// sentinel therefore printed a raw control byte, which made grep treat the
// help as a binary file and knocked the column alignment out for every flag
// below it.
func TestRun_HelpIsPlainText(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	for _, args := range [][]string{{"--help"}, {"commit", "--help"}, {"diff", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			stdout, _, code := runApp(t, append([]string{"-C", cwd}, args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			if i := strings.IndexFunc(stdout, func(r rune) bool {
				return r < 0x20 && r != '\n' && r != '\t'
			}); i >= 0 {
				t.Errorf("help contains control byte %q at offset %d", stdout[i], i)
			}
		})
	}
}

// TestRun_CommitStageOnlyStagesASymbolWithoutCommitting pins --stage-only:
// the named symbol's edit lands in the real index (and only that symbol's),
// HEAD does not move, and no message is needed.
func TestRun_CommitStageOnlyStagesASymbolWithoutCommitting(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	before := gittest.Head(t.Context(), t, dir)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 222\n}\n")

	stdout, _, code := runApp(t, "-C", dir, "commit", "--stage-only", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "staged, not committed"))
	qt.Assert(t, qt.StringContains(stdout, "a.go"))

	qt.Assert(t, qt.Equals(gittest.Head(t.Context(), t, dir), before))
	staged := gitOut(t, dir, "show", ":a.go")
	qt.Assert(t, qt.StringContains(staged, "return 111"))
	qt.Assert(t, qt.Not(qt.StringContains(staged, "return 222")))
	qt.Assert(t, qt.StringContains(gitOut(t, dir, "diff"), "return 222"))
}

func TestRun_CommitStageOnlyRefusals(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 111\n}\n")
	for name, args := range map[string][]string{
		"no target": {"commit", "--stage-only"},
		"a message": {"commit", "--stage-only", "-m", "fix(a): x", "a.go"},
		"--only":    {"commit", "--stage-only", "--only", "a.go"},
		"--include": {"commit", "--stage-only", "--include", "a.go"},
		"--amend":   {"commit", "--stage-only", "--amend", "a.go"},
	} {
		_, _, code := runApp(t, append([]string{"-C", dir}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage), qt.Commentf("%s", name))
	}
	qt.Assert(t, qt.Equals(strings.TrimSpace(gitOut(t, dir, "diff", "--cached", "--name-only")), ""))
}

// bracketRepo commits app/[id]/page.py beside siblings app/i and app/d that a
// glob reading of "[id]" would also match.
func bracketRepo(t *testing.T) string {
	t.Helper()
	dir := tempRepo(t)
	for _, p := range []string{"app/[id]/page.py", "app/i/page.py", "app/d/page.py"} {
		writeAppFile(t, dir, p, "def A():\n    return 1\n")
	}
	gittest.Commit(t.Context(), t, dir, "chore: fixture")
	return dir
}

func TestRun_CommitBracketPathUnchangedIsNotAGlob(t *testing.T) {
	t.Parallel()
	dir := bracketRepo(t)
	writeAppFile(t, dir, "app/d/page.py", "def A():\n    return 2\n")

	_, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "--porcelain", "-m", "chore: none", "app/[id]/page.py")
	qt.Assert(t, qt.Equals(code, exitcode.NothingToCommit), qt.Commentf("%s", stderr))

	stdout, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "--porcelain", "-m", "chore: none", "app/[id]/page.py", "app/d/page.py")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.IsFalse(strings.Contains(stdout, "[id]")), qt.Commentf("%s", stdout))
}

func TestRun_CommitBracketPathDeletedStaysLiteral(t *testing.T) {
	t.Parallel()
	dir := bracketRepo(t)
	writeAppFile(t, dir, "app/i/page.py", "def A():\n    return 2\n")
	qt.Assert(t, qt.IsNil(os.Remove(filepath.Join(dir, "app/[id]/page.py"))))

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: del", "app/[id]/page.py")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	files := gittest.Git(t.Context(), t, dir, "show", "--name-only", "--format=", "HEAD")
	qt.Assert(t, qt.Equals(strings.TrimSpace(files), "app/[id]/page.py"))
}

func TestRun_CommitBracketPathBesideAnchorInSibling(t *testing.T) {
	t.Parallel()
	dir := bracketRepo(t)
	writeAppFile(t, dir, "app/[id]/page.py", "def A():\n    return 3\n")
	writeAppFile(t, dir, "app/i/page.py", "def A():\n    return 2\n")

	_, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "-m", "chore: both", "app/[id]/page.py", "app/i/page.py:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
}

func TestRun_CommitBracketPathStagedDeletionStaysLiteral(t *testing.T) {
	t.Parallel()
	dir := bracketRepo(t)
	writeAppFile(t, dir, "app/i/page.py", "def A():\n    return 2\n")
	writeAppFile(t, dir, "app/d/page.py", "def A():\n    return 2\n")
	gittest.Git(t.Context(), t, dir, "rm", "-q", ":(literal)app/[id]/page.py")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: rm", "app/[id]/page.py")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	files := gittest.Git(t.Context(), t, dir, "show", "--name-only", "--format=", "HEAD")
	qt.Assert(t, qt.Equals(strings.TrimSpace(files), "app/[id]/page.py"))
}

func TestRun_CommitBracketPathRenamedAwayStaysLiteral(t *testing.T) {
	t.Parallel()
	dir := bracketRepo(t)
	writeAppFile(t, dir, "app/i/page.py", "def A():\n    return 2\n")
	gittest.Git(t.Context(), t, dir, "mv", "app/[id]/page.py", "app/new.py")

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: mv", "app/[id]/page.py", "app/new.py")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	files := gittest.Git(t.Context(), t, dir, "show", "--name-only", "--format=", "--no-renames", "HEAD")
	qt.Assert(t, qt.Equals(strings.TrimSpace(files), "app/[id]/page.py\napp/new.py"))
}

// TestRun_DiffPatchSymIsTheStagedBlobPatch: -p under --sym shows the patch
// `rgit commit FILE:SYMBOL` would stage, so the other symbol's edit is absent
// and applying it to HEAD reproduces the staged blob.
func TestRun_DiffPatchSymIsTheStagedBlobPatch(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 222\n}\n")

	stdout, stderr, code := runApp(t, "-C", dir, "diff", "-p", "--sym", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, "+\treturn 222"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 111")))
	qt.Assert(t, qt.StringContains(stdout, "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n"))

	_, stderr, code = runApp(t, "-C", dir, "commit", "a.go:B", "-m", "feat: b")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	committed := gitOut(t, dir, "show", "--format=", "HEAD")
	qt.Assert(t, qt.StringContains(committed, "+\treturn 222"))
	qt.Assert(t, qt.Not(qt.StringContains(committed, "return 111")))
}

// TestRun_DiffPatchSymHunksInStagedAndRange: under --staged and A..B, -p
// --sym keeps only git's hunks that overlap the named symbol.
func TestRun_DiffPatchSymHunksInStagedAndRange(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	pad := "\nfunc P() {\n\t_ = 1\n\t_ = 2\n\t_ = 3\n\t_ = 4\n\t_ = 5\n\t_ = 6\n\t_ = 7\n\t_ = 8\n}\n\n"
	body := func(a, b string) string {
		return "package a\n\nfunc A() int {\n\treturn " + a + "\n}\n" + pad + "func B() int {\n\treturn " + b + "\n}\n"
	}
	writeAppFile(t, dir, "a.go", body("1", "2"))
	gittest.Commit(t.Context(), t, dir, "chore: pad")
	writeAppFile(t, dir, "a.go", body("111", "222"))
	gitOut(t, dir, "add", "a.go")

	stdout, stderr, code := runApp(t, "-C", dir, "diff", "-p", "--staged", "--sym", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, "+\treturn 222"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 111")))
	qt.Assert(t, qt.StringContains(stdout, "diff --git a/a.go b/a.go\n"))

	gittest.Commit(t.Context(), t, dir, "feat: edit")
	stdout, stderr, code = runApp(t, "-C", dir, "diff", "-p", "--sym", "a.go:A", "HEAD~1..HEAD")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, "+\treturn 111"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "return 222")))
}
