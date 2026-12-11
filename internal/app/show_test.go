// No t.Parallel here: every case changes directory (app_test.go's own
// package comment explains why), which t.Chdir forbids combining with it.
package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func TestShow_UsageRefusals(t *testing.T) {
	assertAnchorUsageRefusals(t, "show", false, true)
}

// TestShow_PrintsExtentVerbatim pins the contract the command exists for:
// stdout is the anchor's own bytes and nothing else -- no header, no added
// newline -- and it is the worktree's bytes, not HEAD's, so what show prints
// is what commit would stage.
func TestShow_PrintsExtentVerbatim(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	stdout, stderr, code := runApp(t, "-C", dir, "show", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Equals(stdout, "// A returns one.\nfunc A() int {\n\treturn 1\n}"))

	// Uncommitted worktree edits are what the default source shows.
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns two.\nfunc A() int {\n\treturn 2\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	stdout, _, code = runApp(t, "-C", dir, "show", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, "// A returns two.\nfunc A() int {\n\treturn 2\n}"))
}

// TestShow_SourceRevisionReadsThatBlob covers the capability nothing else in
// rgit offers: the symbol as it stood at a revision, not as it stands now.
// Both git spellings of the flag are pinned -- "--source rev" and
// "--source=rev" -- because the shared arg loop handles them on two separate
// branches.
func TestShow_SourceRevisionReadsThatBlob(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	head := gittest.Head(t.Context(), t, dir)

	writeAppFile(t, dir, "a.go", "package a\n\n// A returns two.\nfunc A() int {\n\treturn 2\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "feat: A returns two")

	const original = "// A returns one.\nfunc A() int {\n\treturn 1\n}"
	for _, args := range [][]string{
		{"show", "--source", "HEAD~1", "a.go:A"},
		{"show", "--source=HEAD~1", "a.go:A"},
		{"show", "--source", head, "a.go:A"},
		// After the positional, not only before it.
		{"show", "a.go:A", "--source", "HEAD~1"},
	} {
		stdout, stderr, code := runApp(t, append([]string{"-C", dir}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Equals(stdout, original))
	}

	// The default still reads the new bytes, so --source is genuinely
	// selecting the blob rather than the test reading a stale worktree.
	stdout, _, code := runApp(t, "-C", dir, "show", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, "// A returns two.\nfunc A() int {\n\treturn 2\n}"))
}

// TestShow_SourceDistinguishesBadRevisionFromAbsentPath is the reason
// --source verifies the revision before reading: git's own cat-file answers
// "no such object" to both, so without the check a typo'd revision would be
// reported as a missing symbol.
func TestShow_SourceDistinguishesBadRevisionFromAbsentPath(t *testing.T) {
	assertSourceRefusals(t, "show")
}

func TestShow_SourceEmptyValueIsRefused(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	for _, args := range [][]string{
		{"show", "--source", "", "a.go:A"},
		{"show", "--source=", "a.go:A"},
		{"log", "--source", "", "--source", "HEAD", "a.go:A"},
	} {
		_, stderr, code := runApp(t, append([]string{"-C", dir}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage), qt.Commentf("%v", args))
		qt.Assert(t, qt.StringContains(stderr, "--source requires a value"), qt.Commentf("%v", args))
	}
}

// TestShow_MissingWorktreeFileFallsBackToHEAD matches blame's own default:
// a deleted worktree copy resolves against the HEAD blob rather than
// refusing, and a path in neither says so.
func TestShow_MissingWorktreeFileFallsBackToHEAD(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	qt.Assert(t, qt.IsNil(os.Remove(filepath.Join(dir, "a.go"))))

	stdout, stderr, code := runApp(t, "-C", dir, "show", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Equals(stdout, "// A returns one.\nfunc A() int {\n\treturn 1\n}"))
}

// TestShow_MultipleAnchorsAreLengthFramed pins the batch contract: one anchor
// stays raw bytes so it still pipes, several are framed by a
// "ANCHOR<TAB>NBYTES" line and exactly that many bytes. The length, not a
// delimiter, is what makes the stream parseable -- a symbol's own text can
// contain a line that looks like a header.
func TestShow_MultipleAnchorsAreLengthFramed(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	const a = "// A returns one.\nfunc A() int {\n\treturn 1\n}"
	const b = "func B() int {\n\treturn 2\n}"

	stdout, stderr, code := runApp(t, "-C", cwd, "show", "a.go:A", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	want := "a.go:A\t" + strconv.Itoa(len(a)) + "\n" + a + "a.go:B\t" + strconv.Itoa(len(b)) + "\n" + b
	qt.Assert(t, qt.Equals(stdout, want))
}

// TestShow_SeveralAnchorsInOneFileShareTheRepoAndTheRead pins that a second
// anchor in the same file neither opens the repository again nor repeats the
// file's special-path check.
func TestShow_SeveralAnchorsInOneFileShareTheRepoAndTheRead(t *testing.T) {
	for _, call := range []string{"--show-toplevel", "ls-files -u"} {
		t.Run(call, func(t *testing.T) {
			dir := tempRepo(t)
			bin, countFile := gittest.CountingGit(t, call)
			t.Setenv("PATH", bin)

			_, stderr, code := runApp(t, "-C", dir, "show", "a.go:A", "a.go:B")
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr = %q", stderr))
			info, err := os.Stat(countFile)
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(info.Size(), int64(1)))
		})
	}
}

// TestShow_ResolvesEveryAnchorBeforeWriting pins the all-or-nothing rule: a
// failure anywhere in the list leaves stdout empty rather than emitting the
// anchors that happened to come first.
func TestShow_ResolvesEveryAnchorBeforeWriting(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	stdout, stderr, code := runApp(t, "-C", cwd, "show", "a.go:A", "a.go:NoSuchSymbol")
	qt.Assert(t, qt.Equals(code, exitcode.AnchorUnresolvable))
	qt.Assert(t, qt.Equals(stdout, ""))
	qt.Assert(t, qt.StringContains(stderr, "NoSuchSymbol"))
}

// TestShow_PorcelainFramesSingleAndMultiAnchors pins the machine-readable
// contract: --porcelain frames unconditionally, using the same
// FILE:TAB:NBYTES length framing multi-anchor output already uses. Without
// the flag, single-anchor output stays raw bytes, byte-identical to before.
func TestShow_PorcelainFramesSingleAndMultiAnchors(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	const a = "// A returns one.\nfunc A() int {\n\treturn 1\n}"
	const b = "func B() int {\n\treturn 2\n}"

	// Single anchor under --porcelain is framed.
	stdout, stderr, code := runApp(t, "-C", cwd, "show", "--porcelain", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Equals(stdout, "a.go:A\t"+strconv.Itoa(len(a))+"\n"+a))

	// Multi-anchor under --porcelain matches the default multi-anchor
	// framing exactly -- the flag changes when framing applies, never the
	// framing itself.
	porcelainMulti, _, code := runApp(t, "-C", cwd, "show", "--porcelain", "a.go:A", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	defaultMulti, _, code := runApp(t, "-C", cwd, "show", "a.go:A", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(porcelainMulti, defaultMulti))
	qt.Assert(t, qt.Equals(porcelainMulti, "a.go:A\t"+strconv.Itoa(len(a))+"\n"+a+"a.go:B\t"+strconv.Itoa(len(b))+"\n"+b))

	// Without the flag, single-anchor output is still raw bytes.
	raw, _, code := runApp(t, "-C", cwd, "show", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(raw, a))
}

// TestShow_WithHeaderIsUnrecognized pins that the old --porcelain alias is
// gone: a leftover script using it is a usage error, not silent framing.
func TestShow_WithHeaderIsUnrecognized(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)
	_, stderr, code := runApp(t, "-C", cwd, "show", "--with-header", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, `unrecognized argument "--with-header"`))
}

// TestShow_FramingCountsBytesEmittedForControlBytes is the regression for
// show's length frame against the control-byte strip every write goes
// through: NBYTES described the raw extent, but a form feed or ESC inside
// it was deleted on the way out, so a reader consuming exactly NBYTES ran
// past the extent's end and consumed the next record's header. The frame
// must count the bytes actually emitted -- which means the extent itself is
// written verbatim.
func TestShow_FramingCountsBytesEmittedForControlBytes(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)
	writeAppFile(t, cwd, "a.go", "package a\n\nfunc A() {\n\tprintln(\"x\f y\")\n}\n\nfunc B() {\n\tprintln(\"z\")\n}\n")

	stdout, stderr, code := runApp(t, "-C", cwd, "show", "--porcelain", "a.go:A", "a.go:B")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))

	const wantA = "func A() {\n\tprintln(\"x\f y\")\n}"
	const wantB = "func B() {\n\tprintln(\"z\")\n}"
	want := "a.go:A\t" + strconv.Itoa(len(wantA)) + "\n" + wantA + "a.go:B\t" + strconv.Itoa(len(wantB)) + "\n" + wantB
	qt.Assert(t, qt.Equals(stdout, want))

	// One anchor prints the extent's own bytes, control bytes included.
	raw, _, code := runApp(t, "-C", cwd, "show", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(raw, wantA))
}

// TestShow_HeaderStillStripsControlBytesInAPath keeps the security half of
// the strip: the frame line itself is text rgit renders from a repository's
// own path names, and a hostile name must not reach the terminal as an
// escape sequence.
func TestShow_HeaderStillStripsControlBytesInAPath(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)
	const hostile = "e\x1b]0;PWNED\x07n.go"
	writeAppFile(t, cwd, hostile, "package a\n\nfunc H() {\n\treturn 1\n}\n")

	stdout, stderr, code := runApp(t, "-C", cwd, "show", "--porcelain", hostile+":H")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	qt.Assert(t, qt.IsFalse(strings.ContainsAny(stdout+stderr, "\x1b\x07")))
	qt.Assert(t, qt.StringContains(stdout, "PWNED"))
}

// TestShow_PorcelainHeaderCQuotesFile pins docs/CODES.md: a FILE with a
// newline or a leading quote is C-quoted in the porcelain frame.
func TestShow_PorcelainHeaderCQuotesFile(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)
	nl := "n\nl.go"
	writeAppFile(t, cwd, nl, "package a\n\nfunc B() int {\n\treturn 1\n}\n")
	quoted := `"q".go`
	writeAppFile(t, cwd, quoted, "package a\n\nfunc Header() {}\n")

	stdout, stderr, code := runApp(t, "-C", cwd, "show", "--porcelain", nl+":B")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, strconv.Quote(nl)+":B\t"))

	stdout, stderr, code = runApp(t, "-C", cwd, "show", "--porcelain", quoted+":Header")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(stdout, strconv.Quote(quoted)+":Header\t"))
}

// TestShow_FollowRenamePrintsPreRenameBytes pins the rename walk: the same
// anchor on the new path prints the pre-rename extent, and without the flag
// show still reads the path as it stands.
func TestShow_FollowRenamePrintsPreRenameBytes(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	const pre = "func Foo() int {\n\treturn 1\n}"
	const post = "func Foo() int {\n\treturn 2\n}"
	const bar = "func Bar() int {\n\treturn 100\n}"
	writeAppFile(t, dir, "old.go", "package p\n\n"+pre+"\n\n"+bar+"\n")
	gittest.Git(t.Context(), t, dir, "add", "old.go")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "feat: add old.go")

	gittest.Git(t.Context(), t, dir, "mv", "old.go", "new.go")
	writeAppFile(t, dir, "new.go", "package p\n\n"+bar+"\n\n"+post+"\n")
	gittest.Commit(t.Context(), t, dir, "refactor: rename and reorder")

	t.Run("without the flag, show stays on the current path", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "show", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Equals(stdout, post))
	})

	t.Run("--follow-rename prints the pre-rename symbol bytes", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "show", "new.go:Foo", "--follow-rename")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Equals(stdout, pre))
	})

	t.Run("--source at the rename with --follow-rename still prints the oldest bytes", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "show", "--source", "HEAD", "--follow-rename", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Equals(stdout, pre))
	})

	t.Run("--source without --follow-rename stays on the current path", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "show", "--source", "HEAD", "new.go:Foo")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Equals(stdout, post))
	})

	t.Run("several anchors stay length-framed", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "show", "--follow-rename", "new.go:Foo", "new.go:Bar")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		want := "new.go:Foo\t" + strconv.Itoa(len(pre)) + "\n" + pre + "new.go:Bar\t" + strconv.Itoa(len(bar)) + "\n" + bar
		qt.Assert(t, qt.Equals(stdout, want))
	})
}

// TestShow_FollowRenameRefusals pins the flag combinations that stay exit 129:
// no anchor, and a plain path.
func TestShow_FollowRenameRefusals(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	_, stderr, code := runApp(t, "-C", dir, "show", "--follow-rename")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, "requires a FILE:SYMBOL anchor"))

	_, stderr, code = runApp(t, "-C", dir, "show", "a.go", "--follow-rename")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, "not a plain path"))
}

// TestShow_FollowRenameNoRenameReadsHEAD pins that a file with no rename
// still resolves, and that the flag ignores a dirty worktree the way the
// other rename walks do. Without the flag the worktree bytes remain.
func TestShow_FollowRenameNoRenameReadsHEAD(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	const head = "// A returns one.\nfunc A() int {\n\treturn 1\n}"
	withFlag, stderr, code := runApp(t, "-C", dir, "show", "a.go:A", "--follow-rename")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Equals(withFlag, head))

	const dirty = "// A returns nine.\nfunc A() int {\n\treturn 9\n}"
	writeAppFile(t, dir, "a.go", "package a\n\n"+dirty+"\n\nfunc B() int {\n\treturn 2\n}\n")

	without, _, code := runApp(t, "-C", dir, "show", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(without, dirty))

	stillHead, stderr, code := runApp(t, "-C", dir, "show", "a.go:A", "--follow-rename")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Equals(stillHead, head))
}

func TestAnchorCommands_RefuseASecondSource(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "a.go", "package a\n\nfunc A() int {\n\treturn 1\n}\n", "init")
	for _, cmd := range []string{"show", "blame", "log"} {
		_, stderr, code := runApp(t, "-C", dir, cmd, "--source", "HEAD", "--source=HEAD", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage), qt.Commentf("%s", cmd))
		qt.Assert(t, qt.StringContains(stderr, "--source given more than once"), qt.Commentf("%s", cmd))
	}
}

// TestShow_AnchorAfterSeparatorNamesTheWayOut pins that "--" is named as the
// reason an anchor-shaped token was taken for a pathspec.
func TestShow_AnchorAfterSeparatorNamesTheWayOut(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)

	_, stderr, code := runApp(t, "-C", cwd, "show", "--", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, "drop the --"))
}

// TestShow_SymForcesAnAnchorOverAColonNamedPath pins --sym on the anchor
// commands: a file literally named a.go:A must not hijack the token.
func TestShow_SymForcesAnAnchorOverAColonNamedPath(t *testing.T) {
	t.Parallel()
	cwd := tempRepo(t)
	writeAppFile(t, cwd, "a.go:A", "x\n")

	_, _, code := runApp(t, "-C", cwd, "show", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))

	for _, cmd := range []string{"show", "blame", "log"} {
		stdout, stderr, code := runApp(t, "-C", cwd, cmd, "--sym", "a.go:A")
		qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s: %s", cmd, stderr))
		qt.Assert(t, qt.Not(qt.Equals(stdout, "")))
	}
}
