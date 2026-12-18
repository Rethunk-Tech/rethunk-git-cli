// No t.Parallel here: every case changes directory (app_test.go's own
// package comment explains why), which t.Chdir forbids combining with it.
package app

import (
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsptest"
)

func TestRun_ContextHelpAndUsage(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, arg := range []string{"--help", "-h"} {
		t.Run(arg, func(t *testing.T) {
			stdout, stderr, code := runApp(t, "context", arg)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			qt.Assert(t, qt.Equals(stdout, contextHelp))
			qt.Assert(t, qt.Equals(stderr, ""))
		})
	}

	// --json encodes the same stream; --brief narrows it to B plus
	// dirty/untracked counts. Anything else, including a second output
	// mode, is refused.
	t.Run("any other argument is refused", func(t *testing.T) {
		chdirTempRepo(t)
		for _, args := range [][]string{
			{"context", "extra"},
			{"context", "--porcelain"},
			{"context", "--json", "--porcelain"},
			{"context", "--porcelain", "--json"},
			{"context", "a.go"},
		} {
			_, stderr, code := runApp(t, args...)
			qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
			qt.Assert(t, qt.StringContains(stderr, "unrecognized argument"))
		}
	})
}

// TestRun_ContextJSONMatchesTextStream pins that --json is the text stream's
// records as one object, including the same F-row count, and that a second
// output mode is still exit 129.
func TestRun_ContextBriefPrintsBranchAndCounts(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	writeAppFile(t, dir, "new.txt", "untracked content\n")

	full, _, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(full, "F\t"))
	qt.Assert(t, qt.StringContains(full, "C\t"))

	stdout, stderr, code := runApp(t, "-C", dir, "context", "--brief")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	qt.Assert(t, qt.Equals(len(lines), 1))
	fields := strings.Split(lines[0], "\t")
	qt.Assert(t, qt.Equals(len(fields), 7))
	qt.Assert(t, qt.Equals(fields[0], "B"))
	qt.Assert(t, qt.Equals(fields[5], "1"))
	qt.Assert(t, qt.Equals(fields[6], "1"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "F\t")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "C\t")))

	jsonOut, _, code := runApp(t, "-C", dir, "context", "--brief", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(jsonOut, `"dirty": "1"`))
	qt.Assert(t, qt.StringContains(jsonOut, `"untracked": "1"`))
	qt.Assert(t, qt.Not(qt.StringContains(jsonOut, `"type": "F"`)))
	qt.Assert(t, qt.Not(qt.StringContains(jsonOut, `"type": "C"`)))
}

func TestRun_ContextBriefUsesStatusOnly(t *testing.T) {
	dir := tempRepo(t)
	trace := filepath.Join(t.TempDir(), "git-trace")
	t.Setenv("GIT_TRACE", trace)
	writeAppFile(t, dir, "a.go", "package changed\n")
	gitOut(t, dir, "add", "a.go")
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	writeAppFile(t, dir, "new/one.txt", "one\n")
	writeAppFile(t, dir, "new/two.txt", "two\n")

	out, stderr, code := runApp(t, "-C", dir, "context", "--brief")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	qt.Assert(t, qt.StringContains(out, "\t1\t2\n"))
	data, err := os.ReadFile(trace) // #nosec G304 -- trace is inside t.TempDir.
	qt.Assert(t, qt.IsNil(err))
	for _, command := range []string{" diff ", " cat-file ", " ls-files ", " log "} {
		qt.Assert(t, qt.Not(qt.StringContains(string(data), command)), qt.Commentf("trace: %s", data))
	}
}

// TestRun_ContextBornRepoSkipsDuplicateProbes pins that a born repo's
// context command does not rev-parse HEAD again after Status, and reads
// core.ignorecase/filemode/sparseCheckout in one config --get-regexp.
func TestRun_ContextBornRepoSkipsDuplicateProbes(t *testing.T) {
	dir := tempRepo(t)
	trace := filepath.Join(t.TempDir(), "git-trace")
	t.Setenv("GIT_TRACE", trace)
	_, stderr, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	data, err := os.ReadFile(trace) // #nosec G304 -- trace is inside t.TempDir.
	qt.Assert(t, qt.IsNil(err))
	got := string(data)
	for _, command := range []string{
		"rev-parse --verify --quiet HEAD",
		"config --bool --get core.sparseCheckout",
		"config --bool --get core.ignorecase",
		"config --bool --get core.filemode",
	} {
		if n := strings.Count(got, command); n != 0 {
			t.Errorf("%q ran %d times; want 0\ntrace: %s", command, n, data)
		}
	}
	if n := strings.Count(got, "--get-regexp"); n != 1 {
		t.Errorf("config --get-regexp ran %d times; want 1\ntrace: %s", n, data)
	}
}

// TestRun_ContextLabelsQuotedNameFileAsDirty is the regression for git's
// C-quoting of a name holding a quote: numstat's newline form quotes it even
// with core.quotePath=false, so the F row named a file ChangedPaths never
// named, and a modified tracked file was reported as `untracked` -- with
// --brief counting it among the untracked.
func TestRun_ContextLabelsQuotedNameFileAsDirty(t *testing.T) {
	t.Parallel()
	const name = "q\"uote.txt"
	dir := tempRepo(t)
	writeAppFile(t, dir, name, "one\n")
	gittest.Commit(t.Context(), t, dir, "feat: add oddly named file")
	writeAppFile(t, dir, name, "two\n")

	full, stderr, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	qt.Assert(t, qt.StringContains(full, "F\t"+name+"\t\tMOD\t1\t1\n"))
	qt.Assert(t, qt.StringContains(full, "T\t"+name+"\tunstaged\n"))
	qt.Assert(t, qt.Not(qt.StringContains(full, "untracked\n")))

	brief, _, code := runApp(t, "-C", dir, "context", "--brief")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	fields := strings.Split(strings.TrimRight(brief, "\n"), "\t")
	qt.Assert(t, qt.Equals(len(fields), 7))
	qt.Assert(t, qt.Equals(fields[5], "1"), qt.Commentf("brief = %q", brief))
	qt.Assert(t, qt.Equals(fields[6], "0"), qt.Commentf("brief = %q", brief))
}

func TestRun_ContextJSONMatchesTextStream(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	text, _, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	textLines := strings.Split(strings.TrimRight(text, "\n"), "\n")

	stdout, _, code := runApp(t, "-C", dir, "context", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	var top map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
	qt.Assert(t, qt.DeepEquals(mapKeys(top), []string{"records", "schema"}))
	qt.Assert(t, qt.Equals(strings.TrimSpace(string(top["schema"])), "1"))
	qt.Assert(t, qt.StringContains(stdout, "{\n  \"schema\": 1"))

	var records []map[string]string
	qt.Assert(t, qt.IsNil(json.Unmarshal(top["records"], &records)))
	qt.Assert(t, qt.Equals(len(records), len(textLines)))

	textF, jsonF := 0, 0
	for i, line := range textLines {
		fields := strings.Split(line, "\t")
		qt.Assert(t, qt.Equals(records[i]["type"], fields[0]))
		if fields[0] != "F" {
			continue
		}
		textF++
		jsonF++
		qt.Assert(t, qt.Equals(records[i]["file"], fields[1]))
		qt.Assert(t, qt.Equals(records[i]["symbol"], fields[2]))
		qt.Assert(t, qt.Equals(records[i]["status"], fields[3]))
		qt.Assert(t, qt.Equals(records[i]["added"], fields[4]))
		qt.Assert(t, qt.Equals(records[i]["deleted"], fields[5]))
	}
	qt.Assert(t, qt.IsTrue(textF > 0))
	qt.Assert(t, qt.Equals(jsonF, textF))
}

// TestRun_ContextReadsBranchAndPathsFromOneStatus pins that branch, upstream
// and the staged/unstaged split come from one git status, with no name-only
// diff pair. Before: 2 name-only diffs, 1 rev-list, 2 abbrev-ref rev-parses.
func TestRun_ContextReadsBranchAndPathsFromOneStatus(t *testing.T) {
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int { return 9 }\n")
	bin, statusCount := gittest.CountingGit(t, "status")
	t.Setenv("PATH", bin)

	stdout, stderr, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr = %q", stderr))
	qt.Assert(t, qt.StringContains(stdout, "B\tmain\t\t0\t0\n"))
	info, err := os.Stat(statusCount)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(info.Size(), int64(1)))

	bin, nameOnly := gittest.CountingGit(t, "--name-only")
	t.Setenv("PATH", bin)
	_, _, code = runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	_, err = os.Stat(nameOnly)
	qt.Assert(t, qt.IsTrue(os.IsNotExist(err)))
}

// TestRun_ContextTextCommitHashIs12Chars pins that text C rows carry the
// 12-character abbreviation while --json still names the full object id.
func TestRun_ContextTextCommitHashIs12Chars(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)

	text, _, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	jsonOut, _, code := runApp(t, "-C", dir, "context", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	var top map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(jsonOut), &top)))
	var records []map[string]string
	qt.Assert(t, qt.IsNil(json.Unmarshal(top["records"], &records)))

	textC, jsonC := 0, 0
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if fields[0] != "C" {
			continue
		}
		textC++
		qt.Assert(t, qt.Equals(len(fields[1]), 12), qt.Commentf("text C hash %q", fields[1]))
		_, err := hex.DecodeString(fields[1])
		qt.Assert(t, qt.IsNil(err))
	}
	for _, rec := range records {
		if rec["type"] != "C" {
			continue
		}
		jsonC++
		qt.Assert(t, qt.Equals(len(rec["hash"]), 40), qt.Commentf("json C hash %q", rec["hash"]))
		_, err := hex.DecodeString(rec["hash"])
		qt.Assert(t, qt.IsNil(err))
	}
	qt.Assert(t, qt.IsTrue(textC > 0))
	qt.Assert(t, qt.Equals(jsonC, textC))
}

// TestRun_ContextEmptyRepoEmitsNothing pins the empty case: a fresh
// repository with no commits and nothing to report emits no records at
// all and nothing on stderr -- no live language server is ever consulted
// when there is nothing to cross-check.
func TestRun_ContextEmptyRepoEmitsNothing(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)

	stdout, stderr, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, ""))
	qt.Assert(t, qt.Equals(stderr, ""))
}

// TestRun_ContextEmitsDiffRowsBeforeCommits is the token case that earns
// this command its place: one invocation reports recent commit subjects
// AND the same per-symbol diffstat `rgit diff` itself reports, as one
// stream, diff rows first -- on a busy branch the unbounded, actionable
// F rows must survive budget truncation before the cheap, bounded C rows
// do (docs/CODES.md#output-records).
func TestRun_ContextEmitsDiffRowsBeforeCommits(t *testing.T) {
	dir := chdirTempRepo(t) // "chore: initial" commits a.go with A and B
	t.Setenv("PATH", gittest.PathWithGitOnly(t, "gopls"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(t.TempDir(), "missing-runtime"))

	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	writeAppFile(t, dir, "new.txt", "untracked content\n")

	stdout, stderr, code := runApp(t, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	qt.Assert(t, qt.Not(qt.StringContains(stdout, "ts-only")))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, tsOnlyNotice)))
	qt.Assert(t, qt.StringContains(stdout, "chore: initial"))
	qt.Assert(t, qt.StringContains(stdout, "F\ta.go\tA\tMOD\t"))
	qt.Assert(t, qt.StringContains(stdout, "new.txt"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "X\tTRUNCATED")))

	commitIdx := strings.Index(stdout, "C\t")
	diffIdx := strings.Index(stdout, "F\t")
	qt.Assert(t, qt.IsTrue(commitIdx >= 0))
	qt.Assert(t, qt.IsTrue(diffIdx >= 0))
	qt.Assert(t, qt.IsTrue(diffIdx < commitIdx))
}

// TestRun_ContextNeverDialsALanguageServer pins that context skips the
// cross-check: a live server that would report an extent disagreement for
// this edit is never connected to, so no ts-only or warning record appears.
// diff skips it too; the same edit through rgit commit --dry-run does reach it.
func TestRun_ContextNeverDialsALanguageServer(t *testing.T) {
	dir := chdirTempRepo(t)
	t.Setenv("PATH", gittest.PathWithGitOnly(t, "gopls"))
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	sockPath := filepath.Join(t.TempDir(), "gopls.sock")
	const resultJSON = `[
		{"name":"A","kind":12,"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}},"selectionRange":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}}},
		{"name":"B","kind":12,"range":{"start":{"line":7,"character":0},"end":{"line":9,"character":1}},"selectionRange":{"start":{"line":7,"character":0},"end":{"line":7,"character":5}}}
	]`
	var dials atomic.Int32
	lsptest.Listen(t, sockPath, func(conn net.Conn) {
		dials.Add(1)
		_ = lsptest.ServeMockLSP(conn, resultJSON, lsptest.MockServerHooks{})
	})
	t.Setenv("RGIT_LSP_SOCKET", sockPath)

	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	stdout, stderr, code := runApp(t, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Check(t, qt.Equals(dials.Load(), int32(0)))
	qt.Check(t, qt.Not(qt.StringContains(stdout, "W\t")))
	qt.Check(t, qt.Not(qt.StringContains(stderr, "[warning]")))
	qt.Check(t, qt.StringContains(stdout, "F\ta.go\tA\tMOD\t"))

	_, _, code = runApp(t, "diff")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Check(t, qt.Equals(dials.Load(), int32(0)))

	_, commitErr, _ := runApp(t, "commit", "--dry-run", "-m", "fix(a): x", "a.go:A")
	qt.Check(t, qt.StringContains(commitErr, `"A"`))
	qt.Check(t, qt.IsTrue(dials.Load() > 0))
}

// TestRun_ContextRecordsAreTabSeparatedWithExpectedFieldCounts pins the
// record shapes docs/CODES.md commits to: B has 5 fields, C has 3, F has 6
// (the same 5 rgit diff --porcelain emits, plus the leading type tag), W has
// either 2 or 3, and none of them ever carries a header.
func TestRun_ContextRecordsAreTabSeparatedWithExpectedFieldCounts(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	stdout, _, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	sawBranch := false
	for line := range strings.SplitSeq(strings.TrimRight(stdout, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		switch fields[0] {
		case "B":
			sawBranch = true
			qt.Assert(t, qt.Equals(len(fields), 5))
		case "H", "S":
			qt.Assert(t, qt.Equals(len(fields), 2))
		case "C", "T":
			qt.Assert(t, qt.Equals(len(fields), 3))
		case "F":
			qt.Assert(t, qt.Equals(len(fields), 6))
		case "W":
			qt.Assert(t, qt.IsTrue(len(fields) == 2 || len(fields) == 3))
		case "X":
			qt.Assert(t, qt.Equals(len(fields), 3))
		default:
			t.Fatalf("unrecognized record type %q in line %q", fields[0], line)
		}
	}
	qt.Assert(t, qt.IsTrue(sawBranch))
}

// TestRun_ContextBranchRecordSortsFirstAndReportsNoUpstream pins the B
// record's own content and position: it names the current branch, carries
// an empty UPSTREAM and 0/0 AHEAD/BEHIND when none is configured
// (chdirTempRepo never pushes anywhere), and sorts before every F and C
// record -- a single, cheap record ahead of the two budget-competing halves.
func TestRun_ContextBranchRecordSortsFirstAndReportsNoUpstream(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "new.txt", "untracked content\n")

	stdout, _, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))

	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	qt.Assert(t, qt.IsTrue(len(lines) > 0))
	qt.Assert(t, qt.StringContains(lines[0], "B\t"))
	qt.Assert(t, qt.StringContains(lines[0], "\t\t0\t0"))

	branch := strings.TrimSpace(gitOut(t, dir, "rev-parse", "--abbrev-ref", "HEAD"))
	qt.Assert(t, qt.StringContains(lines[0], "B\t"+branch+"\t"))
}

// TestRun_ContextFailsWhenStatusFails pins that a failing git status is exit
// 128, not a silent B record of 0/0.
func TestRun_ContextFailsWhenStatusFails(t *testing.T) {
	dir := tempRepo(t)
	remote := t.TempDir()
	gitOut(t, remote, "init", "-q", "--bare")
	gitOut(t, dir, "remote", "add", "origin", remote)
	gitOut(t, dir, "push", "-q", "-u", "origin", "main")

	shimDir := gittest.GitShim(t, "case \" $* \" in *\" status \"*) echo 'shim: status refused' >&2; exit 128;; esac")
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, stderr, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.GitFailure))
	qt.Assert(t, qt.StringContains(stderr, "rgit: "))
}

func TestRun_ContextDetachedHeadEmitsHashRecord(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	sha := gittest.Head(t.Context(), t, dir)
	gitOut(t, dir, "checkout", "-q", "--detach", "HEAD")

	stdout, _, code := runApp(t, "-C", dir, "context")

	qt.Assert(t, qt.Equals(code, exitcode.Success))
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	qt.Assert(t, qt.IsTrue(len(lines) > 0))
	qt.Assert(t, qt.Equals(lines[0], "H\t"+sha))
	for _, line := range lines {
		if strings.HasPrefix(line, "B\t") {
			t.Errorf("detached context emitted branch record %q", line)
		}
	}
}

func TestRun_ContextSequencerRecordSortsAfterBranch(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	sha := gittest.Head(t.Context(), t, dir)
	if err := os.WriteFile(filepath.Join(dir, ".git", "MERGE_HEAD"), []byte(sha+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Join(dir, ".git", "MERGE_HEAD")) })

	stdout, _, code := runApp(t, "-C", dir, "context")

	qt.Assert(t, qt.Equals(code, exitcode.Success))
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	qt.Assert(t, qt.IsTrue(len(lines) > 1))
	qt.Assert(t, qt.StringContains(lines[0], "B\t"))
	qt.Assert(t, qt.Equals(lines[1], "S\tmerge"))
}

func TestRun_ContextStashAndSparseRecords(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 3\n}\n")
	gitOut(t, dir, "stash", "push", "-m", "context-test")
	gitOut(t, dir, "config", "core.sparseCheckout", "true")

	stdout, _, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	stashIdx := strings.Index(stdout, "W\tstash\n")
	sparseIdx := strings.Index(stdout, "W\tsparse\n")
	qt.Assert(t, qt.IsTrue(stashIdx >= 0))
	qt.Assert(t, qt.IsTrue(sparseIdx > stashIdx))

	gitOut(t, dir, "stash", "drop")
	gitOut(t, dir, "config", "--unset", "core.sparseCheckout")
	stdout, _, code = runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "W\tstash\n")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "W\tsparse\n")))
}

// TestBuildContextStream unit-tests the byte-budget truncation boundary
// directly against a tiny budget, rather than building a repository large
// enough to exceed the real 16 KiB one.
func TestBuildContextStream(t *testing.T) {
	t.Parallel()

	t.Run("everything fits, no marker", func(t *testing.T) {
		t.Parallel()
		records := []string{"C\th1\tsubject one\n", "F\ta.go\tA\tMOD\t1\t0\n"}
		got := buildContextStream(records, 4096)
		qt.Assert(t, qt.Equals(got, records[0]+records[1]))
	})

	t.Run("budget exceeded keeps only what fits and appends one marker", func(t *testing.T) {
		t.Parallel()
		records := []string{"12345\n", "12345\n", "12345\n", "12345\n", "12345\n"} // 6 bytes each, 30 total
		got := buildContextStream(records, 26)                                     // room for two records plus the X line, not three
		qt.Assert(t, qt.Equals(got, "12345\n12345\nX\tTRUNCATED\t3\n"))
	})

	// TestBuildContextStream/"the X record itself never pushes the stream
	// past budget" is the regression pin for the "capped at 16 KiB" contract
	// runContext's own help text states as a hard limit: the trailing X
	// record's own bytes must never push the total past budget, even though
	// it is appended after the budget-bounded loop that shapes everything
	// else. A budget just past what the record content alone needs, but too tight
	// to also fit the marker alongside any of it, must still shed every
	// record rather than let the marker overrun budget.
	t.Run("the X record itself never pushes the stream past budget", func(t *testing.T) {
		t.Parallel()
		records := []string{"12345\n", "12345\n", "12345\n"} // 6 bytes each, 18 total
		const budget = 17                                    // less than the 18-byte total; appending the X line here overran budget
		got := buildContextStream(records, budget)
		qt.Assert(t, qt.IsTrue(len(got) <= budget))
		qt.Assert(t, qt.Equals(got, "X\tTRUNCATED\t3\n"))
	})

	t.Run("no records is the empty string", func(t *testing.T) {
		t.Parallel()
		qt.Assert(t, qt.Equals(buildContextStream(nil, 4096), ""))
	})

	// buildContextStream itself is order-agnostic -- it keeps a prefix and
	// drops a suffix regardless of record type. Priority between F and C
	// rows is runContext's own build order (F rows first), pinned by
	// TestRun_ContextEmitsDiffRowsBeforeCommits; this fixture proves the
	// truncation mechanics honor whatever order it hands in.
	t.Run("truncation drops from the end regardless of record type", func(t *testing.T) {
		t.Parallel()
		records := []string{"F\ta.go\tA\tMOD\t1\t0\n", "C\th1\tsubject one\n", "C\th2\tsubject two\n"}
		got := buildContextStream(records, 40) // room for the F row and the marker, not either C row
		qt.Assert(t, qt.StringContains(got, "F\ta.go\tA\tMOD\t1\t0\n"))
		qt.Assert(t, qt.StringContains(got, "X\tTRUNCATED\t2\n"))
		qt.Assert(t, qt.Not(qt.StringContains(got, "subject one")))
		qt.Assert(t, qt.Not(qt.StringContains(got, "subject two")))
	})

	t.Run("W diagnostics consume budget before F rows", func(t *testing.T) {
		t.Parallel()
		records := []string{
			"B\tmain\t\t0\t0\n",
			"W\tstash\n",
			"F\ta.go\tA\tMOD\t1\t0\n",
			"F\ta.go\tB\tMOD\t1\t0\n",
			"F\ta.go\tC\tMOD\t1\t0\n",
			"F\ta.go\tD\tMOD\t1\t0\n",
			"C\th1\tsubject one\n",
			"C\th2\tsubject two\n",
		}
		markerBytes := len("X\tTRUNCATED\t0\n")
		budget := len(records[0]) + len(records[2]) + len(records[3]) + markerBytes

		got := buildContextStream(records, budget)
		want := records[0] + records[1] + records[2] + "X\tTRUNCATED\t5\n"
		qt.Assert(t, qt.Equals(got, want))

		withoutW := append([]string{records[0]}, records[2:]...)
		withoutWGot := buildContextStream(withoutW, budget)
		qt.Assert(t, qt.StringContains(withoutWGot, records[3]))
	})
}

// TestRun_ContextReportsStagedAndUnstagedSeparately pins the T records: one
// per changed file saying which side its change sits on, while the F rows
// stay the combined diff.
func TestRun_ContextReportsStagedAndUnstagedSeparately(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t) // commits a.go
	writeAppFile(t, dir, "staged.txt", "one\n")
	gitOut(t, dir, "add", "staged.txt")
	writeAppFile(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 9\n}\n")
	writeAppFile(t, dir, "both.txt", "one\n")
	gitOut(t, dir, "add", "both.txt")
	writeAppFile(t, dir, "both.txt", "one\ntwo\n")
	writeAppFile(t, dir, "new.txt", "untracked\n")

	stdout, _, code := runApp(t, "-C", dir, "context")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(stdout, "T\tstaged.txt\tstaged\n"))
	qt.Assert(t, qt.StringContains(stdout, "T\ta.go\tunstaged\n"))
	qt.Assert(t, qt.StringContains(stdout, "T\tboth.txt\tboth\n"))
	qt.Assert(t, qt.StringContains(stdout, "T\tnew.txt\tuntracked\n"))
	qt.Assert(t, qt.IsTrue(strings.LastIndex(stdout, "F\t") < strings.Index(stdout, "T\t")))
	qt.Assert(t, qt.IsTrue(strings.LastIndex(stdout, "T\t") < strings.Index(stdout, "C\t")))
}

func TestRun_ContextBriefDetachedHeadKeepsHash(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	sha := gittest.Head(t.Context(), t, dir)
	gitOut(t, dir, "checkout", "-q", "--detach", "HEAD")
	writeAppFile(t, dir, "new.txt", "untracked content\n")

	stdout, _, code := runApp(t, "-C", dir, "context", "--brief")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, "H\t"+sha+"\t0\t1\n"))

	jsonOut, _, code := runApp(t, "-C", dir, "context", "--brief", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	var got struct {
		Records []map[string]string `json:"records"`
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(jsonOut), &got)))
	qt.Assert(t, qt.DeepEquals(got.Records, []map[string]string{{"type": "H", "sha": sha, "dirty": "0", "untracked": "1"}}))
}

// TestRun_ContextBriefOnUnbornRepoKeepsTheBRecord pins the empty-B fallback: no commit means no B line to read, and
// the brief still prints a typed record carrying the untracked count.
func TestRun_ContextBriefOnUnbornRepoKeepsTheBRecord(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	writeAppFile(t, dir, "a.txt", "x\n")
	stdout, _, code := runApp(t, "-C", dir, "context", "--brief")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stdout, "B\t\t\t0\t0\t0\t1\n"))
	jsonOut, _, code := runApp(t, "-C", dir, "context", "--brief", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.StringContains(jsonOut, `"type": "B"`))
	qt.Assert(t, qt.StringContains(jsonOut, `"untracked": "1"`))
	qt.Assert(t, qt.StringContains(jsonOut, `"dirty": "0"`))
}

// A path holding a tab or newline must not break the record streams, and the
// JSON forms carry the real path.
func TestRun_JSONHandlesTabAndNewlineInPath(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	for _, name := range []string{"a\tb.go", "n\nl.go"} {
		writeAppFile(t, dir, name, "package a\n\nfunc A() {}\n")
		for _, cmd := range []string{"diff", "context"} {
			stdout, stderr, code := runApp(t, "-C", dir, cmd, "--json")
			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s stderr: %s", cmd, stderr))
			var got struct {
				Diffs   []map[string]string `json:"diffs"`
				Records []map[string]string `json:"records"`
			}
			qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &got)))
			found := false
			for _, r := range append(got.Diffs, got.Records...) {
				found = found || r["file"] == name
			}
			qt.Assert(t, qt.IsTrue(found), qt.Commentf("%s: %q not in %s", cmd, name, stdout))
		}
		qt.Assert(t, qt.IsNil(os.Remove(filepath.Join(dir, name))))
	}
}
