// No t.Parallel here: every case changes directory (app_test.go's own
// package comment explains why), which t.Chdir forbids combining with it.
package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func TestRun_LogHelpAndUsage(t *testing.T) {
	assertAnchorUsageRefusals(t, "log", false, false) // shared with blame_test.go

	t.Run("--porcelain and --patch are mutually exclusive", func(t *testing.T) {
		chdirTempRepo(t)
		_, stderr, code := runApp(t, "log", "--porcelain", "-p", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "mutually exclusive"))
	})

	t.Run("--porcelain and --json are mutually exclusive", func(t *testing.T) {
		chdirTempRepo(t)
		_, stderr, code := runApp(t, "log", "--porcelain", "--json", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "--porcelain and --json are mutually exclusive"))
	})

	t.Run("--json and --patch are mutually exclusive", func(t *testing.T) {
		chdirTempRepo(t)
		_, stderr, code := runApp(t, "log", "--json", "-p", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "--json and --patch are mutually exclusive"))
	})
}

func TestRun_LogAnchorResolutionRefusals(t *testing.T) {
	t.Parallel()
	assertAnchorResolutionRefusals(t, "log", logHelp)
}

func TestRun_LogSourceRefusals(t *testing.T) {
	assertSourceRefusals(t, "log")
}

func TestRun_LogHelpEquality(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	for _, flag := range []string{"--help", "-h"} {
		t.Run("path-scoped "+flag, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runApp(t, "-C", cwd, "log", "--since=2000-01-01", flag)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			qt.Assert(t, qt.Equals(stdout, logHelp))
			qt.Assert(t, qt.Equals(stderr, ""))
		})
	}
}

// TestRun_LogOrdinalAnchorWarns mirrors blame's own case: log resolves
// against HEAD, so the dup file must be committed before the ordinal anchor
// warns.
func TestRun_LogOrdinalAnchorWarns(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "dup.go", "package main\n\nfunc init() { println(1) }\n\nfunc init() { println(2) }\n")
	gitOut(t, dir, "add", "dup.go")
	gitOut(t, dir, "commit", "-m", "chore: two inits")

	_, stderr, code := runApp(t, "-C", dir, "log", "dup.go:init#2")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stderr, "dup.go:init#2"))
	qt.Assert(t, qt.StringContains(stderr, "positional"))

	_, stderr, code = runApp(t, "-C", dir, "log", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "positional")))
}

// TestRun_LogUnsupportedLanguage pins exit 9 for a file with no grammar
// registered at all, the same code blame and commit give an identical
// anchor.
func TestRun_LogUnsupportedLanguage(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "note.txt", "hello\n")
	gitOut(t, dir, "add", "note.txt")

	_, stderr, code := runApp(t, "-C", dir, "log", "note.txt:Anything")
	qt.Assert(t, qt.Equals(code, exitcode.UnsupportedLanguage))
	qt.Assert(t, qt.StringContains(stderr, "unsupported language"))
}

// TestRun_LogDefaultIsPatchFreeAndListsOnlyTouchingCommits pins the
// non-negotiable guardrail: patches are opt-in, never default, and the
// stream is bounded by commit count, not code size.
// A commit that only touched B must never appear in A's own history, and
// no patch marker may leak into the default output no matter how many
// commits touched the symbol.
func TestRun_LogDefaultIsPatchFreeAndListsOnlyTouchingCommits(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t) // "chore: initial" already touches A and B

	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump A")

	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 222\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(b): bump B")

	stdout, stderr, code := runApp(t, "-C", dir, "log", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "diff --git")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "@@")))
	qt.Assert(t, qt.StringContains(stdout, "fix(a): bump A"))
	qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "fix(b): bump B")))

	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	qt.Assert(t, qt.Equals(len(lines), 2))
}

// TestRun_LogRangeFiltersAndCount covers what git log takes beside a path or
// anchor: one range, --author/--grep, -NUM, and a count with no path.
func TestRun_LogRangeFiltersAndCount(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	gitOut(t, dir, "tag", "v1")
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump A")
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 222\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(b): bump B")

	for _, args := range [][]string{{"v1..HEAD", "a.go:A"}, {"a.go:A", "v1..HEAD"}, {"--grep=bump A", "a.go:A"}, {"--grep", "bump A"}} {
		stdout, stderr, code := runApp(t, append([]string{"-C", dir, "log"}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%v: %s", args, stderr))
		qt.Assert(t, qt.Equals(strings.Count(stdout, "\n"), 1), qt.Commentf("%v: %s", args, stdout))
		qt.Assert(t, qt.StringContains(stdout, "fix(a): bump A"))
	}

	for _, args := range [][]string{{"-1"}, {"-n", "1"}, {"-1", "--first-parent", "a.go"}} {
		stdout, stderr, code := runApp(t, append([]string{"-C", dir, "log"}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%v: %s", args, stderr))
		qt.Assert(t, qt.Equals(strings.Count(stdout, "\n"), 1), qt.Commentf("%v: %s", args, stdout))
		qt.Assert(t, qt.StringContains(stdout, "fix(b): bump B"))
	}

	stdout, _, code := runApp(t, "-C", dir, "log", "--author=no-such-author", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, ""))

	stdout, _, code = runApp(t, "-C", dir, "log", "--json", "-1", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	var top struct {
		Commits []struct {
			Author string    `json:"author"`
			Date   time.Time `json:"date"`
		} `json:"commits"`
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
	qt.Assert(t, qt.Equals(len(top.Commits), 1))
	qt.Assert(t, qt.Equals(top.Commits[0].Author, strings.TrimSpace(gitOut(t, dir, "log", "-1", "--format=%an"))))
	qt.Assert(t, qt.IsFalse(top.Commits[0].Date.IsZero()))

	_, stderr, code := runApp(t, "-C", dir, "log", "v1..HEAD", "--source", "v1", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, "cannot be combined with --source"))
}

// TestRun_LogPorcelainEmitsTabSeparatedRecords pins docs/CODES.md's
// HASH<TAB>SUBJECT record shape: exactly two fields per line, no header.
func TestRun_LogPorcelainEmitsTabSeparatedRecords(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump A")

	stdout, stderr, code := runApp(t, "-C", dir, "log", "--porcelain", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))

	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	qt.Assert(t, qt.Equals(len(lines), 2))
	for _, line := range lines {
		fields := strings.Split(line, "\t")
		qt.Assert(t, qt.Equals(len(fields), 2))
		qt.Assert(t, qt.IsTrue(len(fields[0]) >= 7)) // a real commit hash, not truncated to nothing
	}
}

// TestRun_LogJSONAgreesWithPorcelain pins that --json lists the same
// HASH/SUBJECT pairs --porcelain prints, as one object.
func TestRun_LogJSONAgreesWithPorcelain(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump A")

	porcelain, stderr, code := runApp(t, "-C", dir, "log", "--porcelain", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))

	stdout, stderr, code := runApp(t, "-C", dir, "log", "--json", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))

	var top struct {
		Schema  int                 `json:"schema"`
		Commits []map[string]string `json:"commits"`
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
	qt.Assert(t, qt.Equals(top.Schema, 1))
	qt.Assert(t, qt.StringContains(stdout, "{\n  \"schema\": 1"))
	lines := strings.Split(strings.TrimRight(porcelain, "\n"), "\n")
	qt.Assert(t, qt.Equals(len(top.Commits), len(lines)))
	for i, line := range lines {
		hash, subject, ok := strings.Cut(line, "\t")
		qt.Assert(t, qt.IsTrue(ok))
		qt.Assert(t, qt.Equals(top.Commits[i]["hash"], hash))
		qt.Assert(t, qt.Equals(top.Commits[i]["subject"], subject))
	}
}

// TestRun_LogPatchFlagIncludesPatch pins that -p/--patch actually reaches
// git: unlike the default, its output carries the real patch body.
func TestRun_LogPatchFlagIncludesPatch(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump A")

	for _, flag := range []string{"-p", "--patch"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			stdout, _, code := runApp(t, "-C", dir, "log", flag, "a.go:A")
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			qt.Assert(t, qt.StringContains(stdout, "diff --git"))
			qt.Assert(t, qt.StringContains(stdout, "return 111"))
		})
	}
}

// TestRun_LogPatchKeepsFormFeed pins that a patch body is written verbatim.
func TestRun_LogPatchKeepsFormFeed(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 1 // \f\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): form feed")

	stdout, stderr, code := runApp(t, "-C", dir, "log", "-p", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, "\f"))
}

// TestRun_LogResolvesAgainstHEADNotWorktree is the regression test for the
// design decision itself: the anchor is resolved against HEAD's own blob,
// never the worktree copy. An uncommitted edit that shifts A's line numbers
// in the worktree (without touching HEAD at all) must not change what `git
// log -L` is asked to bound -- git log -L walks HEAD's own history and has
// no notion of the worktree, so a line range derived from the shifted
// worktree copy would silently point at the wrong lines of every historical
// blob. Resolving against HEAD, as this command does, is immune to that by
// construction.
func TestRun_LogResolvesAgainstHEADNotWorktree(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	t.Run("an unresolved anchor says where it was looked for", func(t *testing.T) {
		t.Parallel()
		dir := tempRepo(t)
		writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n\nfunc W() {}\n")
		_, stderr, code := runApp(t, "-C", dir, "log", "a.go:W")
		qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
		qt.Assert(t, qt.StringContains(stderr, "unresolved"))
		qt.Assert(t, qt.StringContains(stderr, "(in the worktree only; log reads committed history)\n"))

		_, stderr, code = runApp(t, "-C", dir, "log", "a.go:Gone")
		qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
		qt.Assert(t, qt.StringContains(stderr, "(not in HEAD; try --source REV)\n"))
		qt.Assert(t, qt.Equals(strings.Count(stderr, "\n"), 1))
	}) // "chore: initial" touches A

	writeAppFile(t, dir, "a.go", "package a\n\n// leading comment shifting everything below\n\n"+
		"// A returns one.\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	stdout, stderr, code := runApp(t, "-C", dir, "log", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
}

// TestRun_LogSourceRevisionListsThatExtent pins --source to the revision's
// own line range. HEAD moved A onto lines that, at HEAD~1, belong to B, and
// a commit in between touched only B. History of HEAD~1's extent names the
// commit that introduced A and neither of those later edits.
func TestRun_LogSourceRevisionListsThatExtent(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 222\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(b): bump B")
	writeAppFile(t, dir, "a.go", "package a\n\nfunc B() int {\n\treturn 222\n}\n\n// A returns two.\nfunc A() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "refactor: move A")

	for _, args := range [][]string{
		{"log", "--source", "HEAD~1", "a.go:A"},
		{"log", "--source=HEAD~1", "a.go:A"},
		{"log", "a.go:A", "--source", "HEAD~1"},
	} {
		stdout, stderr, code := runApp(t, append([]string{"-C", dir}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "fix(b): bump B")))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "refactor: move A")))
	}

	stdout, stderr, code := runApp(t, "-C", dir, "log", "--source", "HEAD~1", "--follow-rename", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "fix(b): bump B")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "refactor: move A")))
}

// TestRun_LogPathScopedSinceAndUntil pins the date-bounded second shape
// against real commit timestamps -- --since alone, --until alone, and both
// together -- so the filtering is proven to be git's own, not a string
// match this command invents.
func TestRun_LogPathScopedSinceAndUntil(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t) // "chore: initial", undated (today)

	writeAppFile(t, dir, "old.txt", "old\n")
	gittest.CommitAt(t.Context(), t, dir, "chore: old commit", "2020-01-01T00:00:00")

	writeAppFile(t, dir, "new.txt", "new\n")
	gittest.CommitAt(t.Context(), t, dir, "chore: new commit", "2030-01-01T00:00:00")

	t.Run("--since alone excludes the earlier commit", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--since=2025-01-01")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "new commit"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "old commit")))
	})

	t.Run("--until alone excludes the later commit", func(t *testing.T) {
		t.Parallel()
		stdout, _, code := runApp(t, "-C", dir, "log", "--until=2025-01-01")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "old commit"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "new commit")))
	})

	t.Run("--since and --until together bound both ends", func(t *testing.T) {
		t.Parallel()
		stdout, _, code := runApp(t, "-C", dir, "log", "--since=2019-01-01", "--until=2021-01-01")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "old commit"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "new commit")))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "chore: initial")))
	})
}

func TestRun_LogAnchorSince(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 10\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.CommitAt(t.Context(), t, dir, "fix(a): old anchor change", "2020-01-01T00:00:00")

	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 20\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.CommitAt(t.Context(), t, dir, "fix(a): new anchor change", "2030-01-01T00:00:00")

	stdout, stderr, code := runApp(t, "-C", dir, "log", "a.go:A", "--since=2029-01-01")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "fix(a): new anchor change"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "fix(a): old anchor change")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "chore: initial")))

	stdout, stderr, code = runApp(t, "-C", dir, "log", "a.go:A", "--until=2025-01-01")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "fix(a): old anchor change"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "fix(a): new anchor change")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "chore: initial")))

	for _, args := range [][]string{{"-n", "1"}, {"--max-count=1"}} {
		t.Run("anchor max-count "+strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runApp(t, append([]string{"-C", dir, "log", "a.go:A"}, args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			qt.Assert(t, qt.Equals(stderr, ""))
			qt.Assert(t, qt.StringContains(stdout, "fix(a): new anchor change"))
			qt.Assert(t, qt.Equals(len(strings.Split(strings.TrimRight(stdout, "\n"), "\n")), 1))
		})
	}
}

func TestRun_LogAnchorBeforeSeparatorKeepsAnchorShape(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	_, stderr, code := runApp(t, "-C", cwd, "log", "a.go:A", "--since=2000-01-01", "--")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, `unrecognized argument "--"`))
}

func TestRun_LogRejectsLoneSeparatorAnchor(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	_, stderr, code := runApp(t, "-C", cwd, "log", "a.go:A", "--")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, `unrecognized argument "--"`))
}

// TestRun_LogPathScopedPaths pins the other half of the second shape: zero
// or more trailing positionals are pathspecs, not an anchor, narrowing
// history the same way plain `git log -- path` does.
func TestRun_LogPathScopedPaths(t *testing.T) {
	t.Parallel()
	setupHistory := func(t *testing.T) string {
		t.Helper()
		dir := tempRepo(t)
		writeAppFile(t, dir, "x.txt", "x\n")
		writeAppFile(t, dir, "y.txt", "y\n")
		gittest.Commit(t.Context(), t, dir, "chore: add x and y")
		writeAppFile(t, dir, "x.txt", "x2\n")
		gittest.Commit(t.Context(), t, dir, "fix(x): bump x")
		writeAppFile(t, dir, "y.txt", "y2\n")
		gittest.Commit(t.Context(), t, dir, "fix(y): bump y")
		return dir
	}

	t.Run("one path narrows to only its own touching commits", func(t *testing.T) {
		t.Parallel()
		dir := setupHistory(t)
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "x.txt")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "bump x"))
		qt.Assert(t, qt.StringContains(stdout, "add x and y"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "bump y")))
	})

	t.Run("multiple paths union their own touching commits", func(t *testing.T) {
		t.Parallel()
		dir := setupHistory(t)
		stdout, _, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "x.txt", "y.txt")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "bump x"))
		qt.Assert(t, qt.StringContains(stdout, "bump y"))
	})

	t.Run("an existing path that contains a colon is still a pathspec", func(t *testing.T) {
		t.Parallel()
		dir := setupHistory(t)
		writeAppFile(t, dir, "src/notes:draft.md", "draft\n")
		gittest.Commit(t.Context(), t, dir, "docs: colon-named draft")

		stdout, stderr, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "src/notes:draft.md")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "colon-named draft"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "bump x")))
		qt.Assert(t, qt.Not(qt.StringContains(stderr, "FILE:SYMBOL")))
	})

	t.Run("zero paths with --since is the whole repository's history", func(t *testing.T) {
		t.Parallel()
		dir := setupHistory(t)
		stdout, _, code := runApp(t, "-C", dir, "log", "--since=2000-01-01")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "bump x"))
		qt.Assert(t, qt.StringContains(stdout, "bump y"))
		qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
	})

	t.Run("--since narrows the anchorless form the same as any other filter", func(t *testing.T) {
		t.Parallel()
		dir := setupHistory(t)
		stdout, _, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "--until=2000-01-02")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stdout, ""))
	})
}

// TestRun_LogPathWithoutDate pins that a path positional selects the same
// patch-free path history without --since/--until. A colon in the path is
// still a pathspec. Flags alone, with neither a path nor a date, stay exit 129.
func TestRun_LogPathWithoutDate(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "bun.lock", "lock\n")
	writeAppFile(t, dir, "other.txt", "other\n")
	gittest.Commit(t.Context(), t, dir, "chore: add lock and other")
	writeAppFile(t, dir, "bun.lock", "lock2\n")
	gittest.Commit(t.Context(), t, dir, "chore: bump lock")
	writeAppFile(t, dir, "src/notes:draft.md", "draft\n")
	gittest.Commit(t.Context(), t, dir, "docs: colon-named draft")
	qt.Assert(t, qt.IsNil(os.Remove(filepath.Join(dir, "other.txt"))))
	gittest.Commit(t.Context(), t, dir, "chore: drop other")

	t.Run("a revision or range is not a path, and a typo is refused", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "HEAD~2..HEAD")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "colon-named draft"))
		qt.Assert(t, qt.StringContains(stdout, "drop other"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "bump lock")))

		stdout, _, code = runApp(t, "-C", dir, "log", "HEAD~2..HEAD", "--", "bun.lock")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stdout, ""))

		// A deleted file exists nowhere and still has history.
		stdout, stderr, code = runApp(t, "-C", dir, "log", "other.txt")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "drop other"))
		qt.Assert(t, qt.StringContains(stdout, "add lock and other"))

		stdout, stderr, code = runApp(t, "-C", dir, "log", "--json", "nonexist.go")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.Equals(stdout, ""))
		qt.Assert(t, qt.StringContains(stderr, `cannot classify "nonexist.go"`))
	})

	t.Run("bun.lock matches the dated path form and stays patch-free", func(t *testing.T) {
		t.Parallel()
		dated, datedErr, datedCode := runApp(t, "-C", dir, "log", "--since=1970-01-01", "--", "bun.lock")
		plain, plainErr, plainCode := runApp(t, "-C", dir, "log", "bun.lock")
		qt.Assert(t, qt.Equals(datedCode, exitcode.Success))
		qt.Assert(t, qt.Equals(plainCode, exitcode.Success))
		qt.Assert(t, qt.Equals(datedErr, ""))
		qt.Assert(t, qt.Equals(plainErr, ""))
		qt.Assert(t, qt.Equals(plain, dated))
		qt.Assert(t, qt.StringContains(plain, "bump lock"))
		qt.Assert(t, qt.StringContains(plain, "add lock and other"))
		qt.Assert(t, qt.Not(qt.StringContains(plain, "colon-named draft")))
		qt.Assert(t, qt.Not(qt.StringContains(plain, "diff --git")))
	})

	t.Run("a path that contains a colon is still a pathspec", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "src/notes:draft.md")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "colon-named draft"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "bump lock")))
		qt.Assert(t, qt.Not(qt.StringContains(stderr, "FILE:SYMBOL")))
	})

	t.Run("-n and --porcelain keep their meaning", func(t *testing.T) {
		t.Parallel()
		dated, _, datedCode := runApp(t, "-C", dir, "log", "--since=1970-01-01", "-n", "1", "--", "bun.lock")
		plain, stderr, code := runApp(t, "-C", dir, "log", "-n", "1", "bun.lock")
		qt.Assert(t, qt.Equals(datedCode, exitcode.Success))
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Equals(plain, dated))
		qt.Assert(t, qt.Equals(len(strings.Split(strings.TrimRight(plain, "\n"), "\n")), 1))

		dated, _, datedCode = runApp(t, "-C", dir, "log", "--since=1970-01-01", "--porcelain", "--", "bun.lock")
		plain, stderr, code = runApp(t, "-C", dir, "log", "--porcelain", "bun.lock")
		qt.Assert(t, qt.Equals(datedCode, exitcode.Success))
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Equals(plain, dated))
		fields := strings.Split(strings.Split(strings.TrimRight(plain, "\n"), "\n")[0], "\t")
		qt.Assert(t, qt.Equals(len(fields), 2))
	})

	t.Run("no path or date is plain repository history", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{{}, {"--porcelain"}} {
			stdout, stderr, code := runApp(t, append([]string{"-C", dir, "log"}, args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
			qt.Assert(t, qt.Equals(stdout, gitOut(t, dir, "log", "--no-patch", "--format="+map[bool]string{true: "%H%x09%s", false: "%h %s"}[len(args) > 0])))
		}
	})
}

// TestRun_LogPathFollow pins git's own --follow on exactly one path: rename
// history that plain path log stops at, and exit 129 for any other count.
// A FILE:SYMBOL positional stays the anchor form, which does not accept the flag.
func TestRun_LogPathFollow(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "old.txt", "one\n")
	gittest.Commit(t.Context(), t, dir, "feat: add old")
	writeAppFile(t, dir, "old.txt", "two\n")
	gittest.Commit(t.Context(), t, dir, "fix: edit old")
	gitOut(t, dir, "mv", "old.txt", "new.txt")
	gittest.Commit(t.Context(), t, dir, "refactor: rename old to new")
	writeAppFile(t, dir, "new.txt", "three\n")
	gittest.Commit(t.Context(), t, dir, "fix: edit new")
	writeAppFile(t, dir, "other.txt", "z\n")
	gittest.Commit(t.Context(), t, dir, "chore: unrelated")

	t.Run("one path includes the pre-rename history git log --follow reports", func(t *testing.T) {
		t.Parallel()
		plain, stderr, code := runApp(t, "-C", dir, "log", "new.txt")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(plain, "fix: edit new"))
		qt.Assert(t, qt.StringContains(plain, "refactor: rename old to new"))
		qt.Assert(t, qt.Not(qt.StringContains(plain, "fix: edit old")))
		qt.Assert(t, qt.Not(qt.StringContains(plain, "feat: add old")))

		stdout, stderr, code := runApp(t, "-C", dir, "log", "--follow", "new.txt")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		want := gitOut(t, dir, "log", "--follow", "--no-patch", "--format=%h %s", "--", "new.txt")
		qt.Assert(t, qt.Equals(stdout, want))
		qt.Assert(t, qt.StringContains(stdout, "fix: edit old"))
		qt.Assert(t, qt.StringContains(stdout, "feat: add old"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "chore: unrelated")))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "diff --git")))
	})

	t.Run("two paths are exit 129", func(t *testing.T) {
		t.Parallel()
		_, stderr, code := runApp(t, "-C", dir, "log", "--follow", "new.txt", "other.txt")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "--follow requires exactly one path"))
	})

	t.Run("zero paths are exit 129", func(t *testing.T) {
		t.Parallel()
		_, stderr, code := runApp(t, "-C", dir, "log", "--follow")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "--follow requires exactly one path"))
	})

	t.Run("a FILE:SYMBOL anchor does not accept --follow", func(t *testing.T) {
		t.Parallel()
		_, stderr, code := runApp(t, "-C", dir, "log", "a.go:A", "--follow")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "use --follow-rename"))
	})
}

// TestRun_LogPathScopedMaxCount pins git's own count limit on the
// path-scoped form, including both spellings and the unbounded default.
func TestRun_LogPathScopedMaxCount(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	for i, subject := range []string{"fix: second", "fix: third", "fix: fourth"} {
		writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn "+string(rune('2'+i))+"\n}\n")
		gitOut(t, dir, "add", "a.go")
		gitOut(t, dir, "commit", "-m", subject)
	}

	t.Run("-n limits output", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "-n", "2", "a.go")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "fix: fourth"))
		qt.Assert(t, qt.StringContains(stdout, "fix: third"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "fix: second")))
		qt.Assert(t, qt.Equals(len(strings.Split(strings.TrimRight(stdout, "\n"), "\n")), 2))
	})

	t.Run("--max-count limits output", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "--max-count=1", "a.go")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "fix: fourth"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "fix: third")))
		qt.Assert(t, qt.Equals(len(strings.Split(strings.TrimRight(stdout, "\n"), "\n")), 1))
	})

	t.Run("without max-count output remains unbounded", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "a.go")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "fix: fourth"))
		qt.Assert(t, qt.StringContains(stdout, "fix: third"))
		qt.Assert(t, qt.StringContains(stdout, "fix: second"))
		qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
		qt.Assert(t, qt.Equals(len(strings.Split(strings.TrimRight(stdout, "\n"), "\n")), 4))
	})
}

// TestRun_LogPathScopedOutputModes covers --porcelain and -p/--patch on the
// path-scoped shape, and that the two remain mutually exclusive there the
// same as on the anchor shape (TestRun_LogHelpAndUsage covers that one).
func TestRun_LogPathScopedOutputModes(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump A")

	t.Run("--porcelain emits tab-separated records", func(t *testing.T) {
		t.Parallel()
		stdout, _, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "--porcelain")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		for line := range strings.SplitSeq(strings.TrimRight(stdout, "\n"), "\n") {
			fields := strings.Split(line, "\t")
			qt.Assert(t, qt.Equals(len(fields), 2))
			qt.Assert(t, qt.IsTrue(len(fields[0]) >= 7))
		}
	})

	t.Run("-p/--patch includes the real patch body", func(t *testing.T) {
		t.Parallel()
		stdout, _, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "-p", "a.go")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.StringContains(stdout, "diff --git"))
		qt.Assert(t, qt.StringContains(stdout, "return 111"))
	})

	t.Run("--porcelain and --patch are mutually exclusive", func(t *testing.T) {
		t.Parallel()
		_, stderr, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "--porcelain", "--patch")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "mutually exclusive"))
	})

	t.Run("--json agrees with --porcelain", func(t *testing.T) {
		t.Parallel()
		porcelain, _, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "--porcelain")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "--json")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		var top struct {
			Schema  int                 `json:"schema"`
			Commits []map[string]string `json:"commits"`
		}
		qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
		qt.Assert(t, qt.Equals(top.Schema, 1))
		qt.Assert(t, qt.StringContains(stdout, "{\n  \"schema\": 1"))
		lines := strings.Split(strings.TrimRight(porcelain, "\n"), "\n")
		qt.Assert(t, qt.Equals(len(top.Commits), len(lines)))
		for i, line := range lines {
			hash, subject, ok := strings.Cut(line, "\t")
			qt.Assert(t, qt.IsTrue(ok))
			qt.Assert(t, qt.Equals(top.Commits[i]["hash"], hash))
			qt.Assert(t, qt.Equals(top.Commits[i]["subject"], subject))
		}
	})
}

// TestRun_LogJSONDoesNotBufferFullHistory pins that --json encodes one
// commit at a time onto stdout: a history whose subjects alone exceed a
// small pipe buffer must not appear as one Write of the whole payload.
func TestRun_LogJSONDoesNotBufferFullHistory(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	const commits = 40
	const pad = 2048
	for i := range commits {
		writeAppFile(t, dir, "a.go", fmt.Sprintf("package a\n\nfunc A() int { return %d }\nfunc B() int { return 2 }\n", i))
		gittest.Commit(t.Context(), t, dir, "fix(a): "+strings.Repeat("x", pad)+fmt.Sprintf("%d", i))
	}

	peak := &peakWriter{}
	code := Run(t.Context(), "v0.0.0-test", []string{"-C", dir, "log", "--json", "a.go"}, peak, io.Discard)
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.IsTrue(peak.n > pad*commits), qt.Commentf("wrote %d bytes", peak.n))
	qt.Assert(t, qt.IsTrue(peak.max < peak.n/2), qt.Commentf("largest Write %d of %d bytes; want per-commit streaming", peak.max, peak.n))

	var top struct {
		Schema  int        `json:"schema"`
		Commits []struct{} `json:"commits"`
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal(peak.buf.Bytes(), &top)))
	qt.Assert(t, qt.Equals(len(top.Commits), commits+1)) // tempRepo's initial commit
}

type peakWriter struct {
	max int
	n   int
	buf bytes.Buffer
}

func (w *peakWriter) Write(p []byte) (int, error) {
	if len(p) > w.max {
		w.max = len(p)
	}
	w.n += len(p)
	return w.buf.Write(p)
}

// TestRun_LogPathScopedPathEscapeIsRefused pins that the path-scoped shape
// goes through the same repoPath safety check as every other pathspec-
// accepting command, rather than forwarding a caller-supplied path to git
// unchecked because this shape parses with pflag instead of
// parseAnchorCommandArgs.
func TestRun_LogPathScopedPathEscapeIsRefused(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	outside := filepath.Join(filepath.Dir(dir), "outside.go")
	if err := os.WriteFile(outside, []byte("package outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, stderr, code := runApp(t, "-C", dir, "log", "--since=2000-01-01", "../outside.go")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, "escapes the repository root"))
}

// TestRun_LogSurvivesWorktreeDeletion is the same design decision from the
// other side: a symbol's history is reachable even with nothing left on
// disk to open, because HEAD's blob is read directly (gitx.CatFile) rather
// than a worktree file (blame.go's os.ReadFile, which this command does not
// share). cli.GitPathChecker's own existence rule already allows a
// HEAD-only path through classification.
func TestRun_LogSurvivesWorktreeDeletion(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	if err := os.Remove(filepath.Join(dir, "a.go")); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runApp(t, "-C", dir, "log", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
}

// TestRun_LogFollowRenameCrossesARenameThatReordersTheSymbol pins
// --follow-rename's whole reason to exist: a rename landing in the same
// commit as a reorder of the symbol within the file breaks git log -L's own
// line-range tracking (it follows text, not the decl), so the unflagged
// form stops at the rename commit while --follow-rename, re-resolving with
// tree-sitter at the boundary, reaches the pre-rename commit under the old
// name.
func TestRun_LogFollowRenameCrossesARenameThatReordersTheSymbol(t *testing.T) {
	t.Parallel()
	dir := renameReorderFixture(t)

	t.Run("without the flag, history stops at the rename", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "fix: bump Foo"))
		qt.Assert(t, qt.StringContains(stdout, "refactor: rename and reorder"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "feat: add old.go")))
	})

	t.Run("--follow-rename reaches the pre-rename commit", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "new.go:Foo", "--follow-rename")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "fix: bump Foo"))
		qt.Assert(t, qt.StringContains(stdout, "refactor: rename and reorder"))
		qt.Assert(t, qt.StringContains(stdout, "feat: add old.go"))

		lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
		qt.Assert(t, qt.Equals(len(lines), 3))
	})

	t.Run("--follow-rename --porcelain keeps the two-field record shape across segments", func(t *testing.T) {
		t.Parallel()
		stdout, _, code := runApp(t, "-C", dir, "log", "new.go:Foo", "--follow-rename", "--porcelain")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
		qt.Assert(t, qt.Equals(len(lines), 3))
		for _, line := range lines {
			qt.Assert(t, qt.Equals(len(strings.Split(line, "\t")), 2))
		}
	})

	t.Run("--follow-rename --json is one document holding commits from both sides of the rename", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "new.go:Foo", "--follow-rename", "--json")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		var top struct {
			Commits []map[string]string `json:"commits"`
		}
		qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
		var subjects []string
		for _, c := range top.Commits {
			subjects = append(subjects, c["subject"])
		}
		qt.Assert(t, qt.DeepEquals(subjects, []string{"fix: bump Foo", "refactor: rename and reorder", "feat: add old.go"}))
	})

	t.Run("--follow-rename forwards date bounds across segments", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "new.go:Foo", "--follow-rename", "--since=2021-01-01")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "fix: bump Foo"))
		qt.Assert(t, qt.StringContains(stdout, "refactor: rename and reorder"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "feat: add old.go")))
	})

	t.Run("--source at HEAD with --follow-rename reaches the pre-rename commit", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--source", "HEAD", "--follow-rename", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "fix: bump Foo"))
		qt.Assert(t, qt.StringContains(stdout, "refactor: rename and reorder"))
		qt.Assert(t, qt.StringContains(stdout, "feat: add old.go"))
	})

	t.Run("--source at the rename with --follow-rename still crosses it", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--source", "HEAD~1", "--follow-rename", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "fix: bump Foo")))
		qt.Assert(t, qt.StringContains(stdout, "refactor: rename and reorder"))
		qt.Assert(t, qt.StringContains(stdout, "feat: add old.go"))
	})

	t.Run("--source without --follow-rename stays on the current name", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "log", "--source", "HEAD", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.StringContains(stdout, "fix: bump Foo"))
		qt.Assert(t, qt.StringContains(stdout, "refactor: rename and reorder"))
		qt.Assert(t, qt.Not(qt.StringContains(stdout, "feat: add old.go")))
	})
}

// TestRun_LogFollowRenameNoRenameMatchesDefault pins that --follow-rename
// changes nothing for a symbol whose file was never renamed -- the loop
// runs exactly once, gitx.FindRename reports found=false, and output is
// byte-identical to the unflagged form.
func TestRun_LogFollowRenameNoRenameMatchesDefault(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump A")

	withoutFlag, _, code := runApp(t, "-C", dir, "log", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	withFlag, _, code := runApp(t, "-C", dir, "log", "a.go:A", "--follow-rename")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	qt.Assert(t, qt.Equals(withFlag, withoutFlag))
}

// TestRun_LogFollowRenameMaxCountAppliesPerSegment pins that -n is forwarded
// to each rename segment: one global remaining budget must not hide history
// under an earlier path.
func TestRun_LogFollowRenameMaxCountAppliesPerSegment(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	writeAppFile(t, dir, "old.go", "package p\n\nfunc Foo() int {\n\treturn 1\n}\n\nfunc Bar() int {\n\treturn 100\n}\n")
	gitOut(t, dir, "add", "old.go")
	gitOut(t, dir, "commit", "-m", "feat: add old.go")

	gitOut(t, dir, "mv", "old.go", "middle.go")
	writeAppFile(t, dir, "middle.go", "package p\n\nfunc Bar() int {\n\treturn 100\n}\n\nfunc Foo() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "refactor: rename old to middle")

	writeAppFile(t, dir, "middle.go", "package p\n\nfunc Bar() int {\n\treturn 100\n}\n\nfunc Foo() int {\n\treturn 3\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix: bump middle Foo")

	gitOut(t, dir, "mv", "middle.go", "new.go")
	writeAppFile(t, dir, "new.go", "package p\n\nfunc Foo() int {\n\treturn 4\n}\n\nfunc Bar() int {\n\treturn 100\n}\n")
	gittest.Commit(t.Context(), t, dir, "refactor: rename middle to new")

	writeAppFile(t, dir, "new.go", "package p\n\nfunc Foo() int {\n\treturn 5\n}\n\nfunc Bar() int {\n\treturn 100\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix: bump new Foo")

	stdout, stderr, code := runApp(t, "-C", dir, "log", "new.go:Foo", "--follow-rename", "-n", "1")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "fix: bump new Foo"))
	qt.Assert(t, qt.StringContains(stdout, "fix: bump middle Foo"))
	qt.Assert(t, qt.StringContains(stdout, "feat: add old.go"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "refactor: rename old to middle")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "refactor: rename middle to new")))
	qt.Assert(t, qt.Equals(len(strings.Split(strings.TrimRight(stdout, "\n"), "\n")), 3))
}

func TestRun_LogHonorsCoreIgnoreCaseForExtensions(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	gitOut(t, dir, "config", "core.ignorecase", "true")
	writeAppFile(t, dir, "Foo.GO", "package demo\n\nfunc First() {}\n")
	gitOut(t, dir, "add", "Foo.GO")
	gitOut(t, dir, "commit", "-m", "feat(demo): add First")

	stdout, _, code := runApp(t, "-C", dir, "log", "Foo.GO:First")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "feat(demo): add First"))

	gitOut(t, dir, "config", "core.ignorecase", "false")
	_, _, code = runApp(t, "-C", dir, "log", "Foo.GO:First")
	qt.Assert(t, qt.Equals(code, exitcode.UnsupportedLanguage))
}

// TestRunLogAnchorOpensRepoOnce pins that log's anchor form resolves the
// repository and probes the token as a path once, not once for choosing the
// form and again for resolving the anchor.
func TestRunLogAnchorOpensRepoOnce(t *testing.T) {
	for _, call := range []string{"--show-toplevel", "--with-tree=HEAD"} {
		t.Run(call, func(t *testing.T) {
			dir := tempRepo(t)
			bin, countFile := gittest.CountingGit(t, call)
			t.Setenv("PATH", bin)

			_, stderr, code := runApp(t, "-C", dir, "log", "a.go:A")
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr = %q", stderr))
			info, err := os.Stat(countFile)
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(info.Size(), int64(1)))
		})
	}
}

// TestRun_LogForwardsFiltersAndAliases pins the flags log hands on unchanged
// in both forms: pickaxe, merge and order filters, the date synonyms, and
// --oneline as a no-op.
func TestRun_LogForwardsFiltersAndAliases(t *testing.T) {
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump A")

	for _, args := range [][]string{
		{"-S", "111"},
		{"-S111"},
		{"-G", "111"},
		{"--no-merges"},
		{"--reverse"},
		{"--skip=1"},
		{"--skip", "1"},
		{"-i", "--grep=BUMP"},
		{"--all"},
		{"--committer=Test"},
		{"--oneline"},
		{"--after=2000-01-01"},
		{"--before=2999-01-01"},
	} {
		for _, target := range [][]string{{}, {"a.go"}} {
			_, stderr, code := runApp(t, append(append([]string{"-C", dir, "log"}, args...), target...)...)
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%v %v: %s", args, target, stderr))
		}
	}
	stdout, _, _ := runApp(t, "-C", dir, "log", "-S", "111", "a.go:A")
	qt.Assert(t, qt.Equals(strings.Count(stdout, "\n"), 1))
	stdout, _, _ = runApp(t, "-C", dir, "log", "--reverse", "--porcelain", "a.go:A")
	qt.Assert(t, qt.StringContains(strings.SplitN(stdout, "\n", 2)[0], "chore: initial"))
}

// TestRun_LogSeveralAnchors pins one run per anchor: a header line, an
// anchor on porcelain and JSON records, and an indented JSON record.
func TestRun_LogSeveralAnchors(t *testing.T) {
	dir := tempRepo(t)

	stdout, stderr, code := runApp(t, "-C", dir, "log", "a.go:A", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, "a.go:A\n"))
	qt.Assert(t, qt.StringContains(stdout, "a.go:B\n"))

	stdout, _, code = runApp(t, "-C", dir, "log", "--porcelain", "a.go:A", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	qt.Assert(t, qt.Equals(len(lines), 2))
	qt.Assert(t, qt.IsTrue(strings.HasPrefix(lines[0], "a.go:A\t")))
	qt.Assert(t, qt.IsTrue(strings.HasPrefix(lines[1], "a.go:B\t")))

	stdout, _, code = runApp(t, "-C", dir, "log", "--json", "a.go:A", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	var top struct {
		Commits []struct {
			Anchor string `json:"anchor"`
		} `json:"commits"`
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
	qt.Assert(t, qt.Equals(len(top.Commits), 2))
	qt.Assert(t, qt.Equals(top.Commits[1].Anchor, "a.go:B"))
	qt.Assert(t, qt.StringContains(stdout, "\n    {\n"))
}

// TestRun_LogRefusalsNameTheCounterpart pins the targeted messages for a
// flag that belongs to the other log form, and a revision beside an anchor.
func TestRun_LogRefusalsNameTheCounterpart(t *testing.T) {
	dir := tempRepo(t)

	for _, args := range [][]string{{"--follow-rename", "a.go"}, {"--source", "HEAD", "a.go"}} {
		_, stderr, code := runApp(t, append([]string{"-C", dir, "log"}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "needs FILE:SYMBOL; for a path use --follow"))
	}

	_, stderr, code := runApp(t, "-C", dir, "log", "HEAD", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, `"HEAD"`))
	qt.Assert(t, qt.StringContains(stderr, "--source REV FILE:SYMBOL"))
}
