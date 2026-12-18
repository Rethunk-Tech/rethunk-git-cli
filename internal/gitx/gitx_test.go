// Package gitx_test is an external test package (rather than the whitebox
// "package gitx" the rest of this package's tests could use) so it can
// build its fixtures through internal/gittest: gittest itself imports gitx,
// and a whitebox test file importing gittest back would be a cycle.
package gitx_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

func TestLsFilesStageAndMergeBase(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "file.txt", "content")

	// LsFilesStage for untracked file
	_, found, err := repo.LsFilesStage(ctx, "file.txt")
	if err != nil {
		t.Fatalf("LsFilesStage error: %v", err)
	}
	if found {
		t.Errorf("expected untracked file not to be found in stage")
	}

	// Add file and check LsFilesStage
	gittest.Git(t.Context(), t, dir, "add", "file.txt")
	mode, found, err := repo.LsFilesStage(ctx, "file.txt")
	if err != nil {
		t.Fatalf("LsFilesStage error: %v", err)
	}
	if !found || mode == "" {
		t.Errorf("expected tracked file to be found in stage, got mode=%q found=%v", mode, found)
	}

	gittest.Write(t, dir, "conflict.txt", "conflict\n")
	blob := hashObject(t, dir, "conflict\n")
	gittest.Unmerged(t.Context(), t, dir, blob, "conflict.txt")

	if unmerged, err := repo.IsUnmerged(ctx, "conflict.txt"); err != nil {
		t.Fatalf("IsUnmerged error: %v", err)
	} else if !unmerged {
		t.Error("IsUnmerged = false; want true")
	}
	if mode, found, err := repo.LsFilesStage(ctx, "conflict.txt"); err != nil {
		t.Fatalf("LsFilesStage(unmerged) error: %v", err)
	} else if found || mode != "" {
		t.Errorf("LsFilesStage(unmerged) = (%q, %v); want (empty, false)", mode, found)
	}

	// Commit initial commit for MergeBase testing
	gittest.Commit(t.Context(), t, dir, "initial")
	branch1SHA, _, err := repo.RevParseVerify(ctx, "HEAD")
	if err != nil {
		t.Fatalf("RevParseVerify error: %v", err)
	}

	// Create branch feature
	gittest.Git(t.Context(), t, dir, "checkout", "-b", "feature")
	gittest.Write(t, dir, "file.txt", "feature content")
	gittest.Git(t.Context(), t, dir, "commit", "-am", "feature commit")

	mbSHA, ok, err := repo.MergeBase(ctx, "main", "feature")
	if err != nil || !ok {
		t.Fatalf("MergeBase error: %v ok=%v", err, ok)
	}
	if mbSHA != branch1SHA {
		t.Errorf("MergeBase SHA = %q; want %q", mbSHA, branch1SHA)
	}
}

func TestSequencerOpAndIgnoreCase(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "file.txt", "content\n")
	gittest.Commit(t.Context(), t, dir, "initial")
	sha, ok, err := repo.RevParseVerify(ctx, "HEAD")
	if err != nil || !ok {
		t.Fatalf("RevParseVerify(HEAD) = (%q, %v, %v)", sha, ok, err)
	}

	if op, found, err := repo.SequencerOp(ctx); err != nil || found || op != "" {
		t.Fatalf("SequencerOp(clean) = (%q, %v, %v); want empty", op, found, err)
	}
	if err := os.WriteFile(dir+"/.git/MERGE_HEAD", []byte(sha+"\n"), 0o600); err != nil {
		t.Fatalf("write MERGE_HEAD: %v", err)
	}
	if op, found, err := repo.SequencerOp(ctx); err != nil || !found || op != "merge" {
		t.Fatalf("SequencerOp(merge) = (%q, %v, %v); want merge", op, found, err)
	}
	if err := os.Remove(dir + "/.git/MERGE_HEAD"); err != nil {
		t.Fatalf("remove MERGE_HEAD: %v", err)
	}

	gittest.Git(t.Context(), t, dir, "config", "core.ignorecase", "true")
	if ignoreCase, err := repo.IgnoreCase(ctx); err != nil || !ignoreCase {
		t.Fatalf("IgnoreCase() = (%v, %v); want true", ignoreCase, err)
	}
	gittest.Git(t.Context(), t, dir, "config", "core.ignorecase", "false")
	if ignoreCase, err := repo.IgnoreCase(ctx); err != nil || !ignoreCase {
		t.Fatalf("IgnoreCase() after config change = (%v, %v); want cached true", ignoreCase, err)
	}
}

func hashObject(t *testing.T, dir, content string) string {
	t.Helper()
	return strings.TrimSpace(gittest.GitInput(t.Context(), t, dir, content, "hash-object", "-w", "--stdin"))
}

// TestAdd_AlreadyStagedDeletionSucceeds pins Add's own fallback (the unit
// lane's only path to hasStagedChange -- the e2e lane's
// TestCommit_PathAlreadyStagedAsDeleted is the only other case that reaches
// it, driving the whole binary to prove the same thing): after `git rm`, a
// path matches nothing in either the worktree or the index, so plain
// `git add` calls it a bad pathspec. Naming something already staged
// exactly as asked must not fail -- the commit includes it either way.
func TestAdd_AlreadyStagedDeletionSucceeds(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "gone.md", "bye\n")
	gittest.Commit(t.Context(), t, dir, "chore: add gone.md")
	gittest.Git(t.Context(), t, dir, "rm", "-q", "gone.md")

	if err := repo.Add(ctx, "gone.md"); err != nil {
		t.Errorf("Add(already-staged deletion) = %v; want nil", err)
	}
}

// TestAdd_MixedAlreadyStagedDeletionStagesTheRest pins Add's per-pathspec
// tolerance: `git add` fails its whole invocation on the one pathspec that
// matches nothing, so tolerating it must not cost every other named path
// its staging. Naming a bogus path alongside real ones must still fail
// (and leave the index exactly as found), or a typo would silently drop
// every path beside it.
func TestAdd_MixedAlreadyStagedDeletionStagesTheRest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	dir, repo := gittest.New(ctx, t)

	gittest.Write(t, dir, "gone.md", "bye\n")
	gittest.Write(t, dir, "keep.txt", "a\n")
	gittest.Commit(ctx, t, dir, "chore: fixtures")
	gittest.Git(ctx, t, dir, "rm", "-q", "gone.md")
	gittest.Write(t, dir, "keep.txt", "a-modified\n")

	if err := repo.Add(ctx, "gone.md", "keep.txt"); err != nil {
		t.Fatalf("Add(already-staged deletion, modified file) = %v; want nil", err)
	}
	staged := gittest.Git(ctx, t, dir, "diff", "--cached", "--name-only")
	if !strings.Contains(staged, "keep.txt") {
		t.Errorf("git diff --cached --name-only = %q; want keep.txt staged alongside the tolerated deletion", staged)
	}

	t.Run("genuine bad pathspec still errors and stages nothing", func(t *testing.T) {
		t.Parallel()
		dir, repo := gittest.New(ctx, t)
		gittest.Write(t, dir, "other.txt", "c\n")
		gittest.Commit(ctx, t, dir, "chore: other.txt")
		gittest.Write(t, dir, "other.txt", "c-modified\n")

		before := gittest.Git(ctx, t, dir, "diff", "--cached", "--name-only")
		err := repo.Add(ctx, "other.txt", "does-not-exist.txt")
		if err == nil {
			t.Fatalf("Add(real path, bogus path) = nil; want error")
		}
		after := gittest.Git(ctx, t, dir, "diff", "--cached", "--name-only")
		if after != before {
			t.Errorf("index changed on a genuine bad-pathspec error: before %q, after %q", before, after)
		}
	})
}

// TestCatFileSample pins the bounded-read contract classifyPath relies on:
// a sample no larger than the caller's own limit, the same exists=false
// folding CatFile itself does for a missing path or revision, and -- the
// point of the whole method -- a blob larger than limit still returns
// only limit bytes rather than the full content.
func TestCatFileSample(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "small.txt", "hi\n")
	gittest.Write(t, dir, "large.txt", strings.Repeat("a", 100))
	gittest.Commit(t.Context(), t, dir, "chore: fixtures")

	t.Run("blob smaller than limit returns its full content", func(t *testing.T) {
		t.Parallel()
		sample, exists, err := repo.CatFileSample(ctx, "HEAD", "small.txt", 16)
		if err != nil {
			t.Fatalf("CatFileSample: %v", err)
		}
		if !exists {
			t.Fatal("exists = false; want true")
		}
		if string(sample) != "hi\n" {
			t.Errorf("sample = %q; want %q", sample, "hi\n")
		}
	})

	t.Run("blob larger than limit is truncated to it", func(t *testing.T) {
		t.Parallel()
		sample, exists, err := repo.CatFileSample(ctx, "HEAD", "large.txt", 10)
		if err != nil {
			t.Fatalf("CatFileSample: %v", err)
		}
		if !exists {
			t.Fatal("exists = false; want true")
		}
		if len(sample) != 10 {
			t.Errorf("len(sample) = %d; want 10", len(sample))
		}
		if string(sample) != strings.Repeat("a", 10) {
			t.Errorf("sample = %q; want 10 'a's", sample)
		}
	})

	t.Run("path absent from rev reports exists=false, err=nil", func(t *testing.T) {
		t.Parallel()
		sample, exists, err := repo.CatFileSample(ctx, "HEAD", "nosuch.txt", 16)
		if err != nil {
			t.Fatalf("CatFileSample: %v", err)
		}
		if exists {
			t.Error("exists = true; want false")
		}
		if sample != nil {
			t.Errorf("sample = %q; want nil", sample)
		}
	})

	t.Run("revision that does not resolve reports exists=false, err=nil", func(t *testing.T) {
		t.Parallel()
		_, exists, err := repo.CatFileSample(ctx, "nosuchrev", "small.txt", 16)
		if err != nil {
			t.Fatalf("CatFileSample: %v", err)
		}
		if exists {
			t.Error("exists = true; want false")
		}
	})
}

func TestCatFilePromisorMissingIsAnError(t *testing.T) {
	t.Parallel()
	_, repo := gittest.BloblessClone(t.Context(), t)
	ctx := t.Context()

	if _, exists, err := repo.CatFile(ctx, "HEAD", "absent.go"); err != nil || exists {
		t.Fatalf("CatFile(absent.go) = (_, %v, %v); want (nil, false)", exists, err)
	}
	_, exists, err := repo.CatFile(ctx, "HEAD", "tracked.go")
	assertPromisorMissing(t, "CatFile", exists, err)

	if _, exists, err := repo.CatFileSample(ctx, "HEAD", "absent.go", 16); err != nil || exists {
		t.Fatalf("CatFileSample(absent.go) = (_, %v, %v); want (nil, false)", exists, err)
	}
	_, exists, err = repo.CatFileSample(ctx, "HEAD", "tracked.go", 16)
	assertPromisorMissing(t, "CatFileSample", exists, err)

	results, err := repo.BatchCatFile(ctx, []gitx.BatchCatFileRequest{
		{Rev: "HEAD", Path: "absent.go"},
	})
	if err != nil || len(results) != 1 || results[0].Exists {
		t.Fatalf("BatchCatFile(absent.go) = (%v, %v); want one absent result", results, err)
	}
	_, err = repo.BatchCatFile(ctx, []gitx.BatchCatFileRequest{
		{Rev: "HEAD", Path: "tracked.go"},
	})
	assertPromisorMissing(t, "BatchCatFile", false, err)
}

func TestBatchCatFile_PromisorRetryKeepsTooLarge(t *testing.T) {
	t.Parallel()
	origin, _ := gittest.New(t.Context(), t)
	gittest.Write(t, origin, "big.bin", strings.Repeat("x", gitx.BatchCatFileMaxBlob+1))
	gittest.Commit(t.Context(), t, origin, "chore: oversize blob")
	clone := t.TempDir()
	gittest.Git(t.Context(), t, origin, "clone", "--filter=blob:none", "--no-local", origin, clone)
	repo := gitx.New(clone)
	results, err := repo.BatchCatFile(t.Context(), []gitx.BatchCatFileRequest{
		{Rev: "HEAD", Path: "big.bin"},
	})
	if err != nil {
		t.Fatalf("BatchCatFile: %v", err)
	}
	if len(results) != 1 || !results[0].Exists || !results[0].TooLarge {
		t.Fatalf("result = %+v; want Exists TooLarge", results)
	}
	if len(results[0].Content) != 0 {
		t.Errorf("Content len = %d; want discarded", len(results[0].Content))
	}
}

func assertPromisorMissing(t *testing.T, name string, exists bool, err error) {
	t.Helper()
	if exists {
		t.Errorf("%s exists = true; want false", name)
	}
	var gerr *gitx.GitError
	if !errors.As(err, &gerr) {
		t.Fatalf("%s error = %v (%T); want *gitx.GitError", name, err, err)
	}
	if gerr.ExitCode != 128 {
		t.Errorf("%s exit code = %d; want 128", name, gerr.ExitCode)
	}
	if len(gerr.Stderr) == 0 {
		t.Errorf("%s stderr is empty; want git's failure message", name)
	}
	if strings.Contains(string(gerr.Stderr), "promisor object is unavailable") {
		t.Errorf("%s stderr contains synthetic promisor message: %q", name, gerr.Stderr)
	}
}

// TestBlame pins the -L bounding itself: blaming lines 2,2 of a three-line
// file must name only that line's own commit, never the ones before or
// after it -- the guardrail rgit blame exists to hold (docs/USAGE.md §
// Blame: no whole-file fallback).
func TestBlame(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "f.txt", "one\ntwo\nthree\n")
	gittest.Commit(t.Context(), t, dir, "chore: three lines")

	out, err := repo.Blame(ctx, "f.txt", 2, 2)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	got := string(out)
	if !strings.Contains(got, "two") {
		t.Errorf("Blame(2,2) output = %q; want it to name line 2's content (\"two\")", got)
	}
	if strings.Contains(got, "one") || strings.Contains(got, "three") {
		t.Errorf("Blame(2,2) output = %q; want it bounded to line 2 only, not the whole file", got)
	}
}

// TestBlame_Porcelain pins that extra args (here --porcelain) actually
// reach git: porcelain blame output names the author on its own line,
// which the default human-readable format does not.
func TestBlame_Porcelain(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "f.txt", "one\n")
	gittest.Commit(t.Context(), t, dir, "chore: one line")

	out, err := repo.Blame(ctx, "f.txt", 1, 1, "--porcelain")
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	if !strings.Contains(string(out), "\nauthor ") {
		t.Errorf("Blame(--porcelain) output = %q; want an \"author \" line", out)
	}
}

// TestLogLineRange_RejectsColonInPath pins LogLineRange's own refusal
// (LogLineRange's doc comment): git log's "-L<range>:<path>" argument joins
// the range and the path with ':' and has no escape for one inside path, and
// -- measured directly against this repo's own git -- log flatly refuses
// the one alternative shape that would sidestep it ("-L<range>:<path> --
// <pathspec>" is "fatal: -L<range>:<file> cannot be used with pathspec"), so
// there is no safe way to run the command at all for such a path. A colon
// must be refused before the argument is ever built, not discovered from
// git's own exit status.
func TestLogLineRange_RejectsColonInPath(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "weird:file.txt", "one\ntwo\n")
	gittest.Commit(t.Context(), t, dir, "chore: add weird:file.txt")

	_, err := repo.LogLineRange(ctx, "weird:file.txt", 1, 1)

	var perr *gitx.LineRangePathError
	if !errors.As(err, &perr) {
		t.Fatalf("LogLineRange error = %v (%T); want *gitx.LineRangePathError", err, err)
	}
	if perr.Path != "weird:file.txt" {
		t.Errorf("LineRangePathError.Path = %q; want %q", perr.Path, "weird:file.txt")
	}

	for _, path := range []string{"file\nname.txt", "file\x00name.txt"} {
		_, err := repo.LogLineRange(ctx, path, 1, 1)
		if !errors.As(err, &perr) {
			t.Errorf("LogLineRange(%q) error = %v (%T); want *gitx.LineRangePathError", path, err, err)
		}
	}
}

// TestDiffNumstat_KeepsNonASCIIPathUnquoted pins the quoting rule: with
// git's default core.quotePath=true every non-ASCII byte in a path is
// C-quoted, so `rgit diff` reported "caf\303\251.go" -- a name no anchor or
// filesystem lookup can use, and one that no longer matched the same file's
// unquoted name from ChangedPaths' own -z output. Both readers now set
// core.quotePath=false.
func TestDiffNumstat_KeepsNonASCIIPathUnquoted(t *testing.T) {
	// Not parallel: t.Setenv, and the ambient GIT_CONFIG_* pair cleared below
	// is exactly what hides git's default quoting.
	const name = "caf\u00e9.go"
	// git's default core.quotePath=true, with any command-line override the
	// surrounding environment may carry cleared out of the way.
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_KEY_0", "")
	t.Setenv("GIT_CONFIG_VALUE_0", "")
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, name, "package p\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	gittest.Write(t, dir, name, "package p\n\nfunc A() int { return 1 }\n")
	gittest.Git(t.Context(), t, dir, "add", "-A")

	entries, err := repo.DiffNumstat(t.Context(), "--staged")
	if err != nil {
		t.Fatalf("DiffNumstat: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != name {
		t.Errorf("DiffNumstat paths = %+v; want exactly %q, unquoted", entries, name)
	}

	patch, err := repo.DiffPatch(t.Context(), "--staged")
	if err != nil {
		t.Fatalf("DiffPatch: %v", err)
	}
	if !strings.Contains(string(patch), "b/"+name) {
		t.Errorf("DiffPatch header = %q; want the unquoted path %q", patch, "b/"+name)
	}
}

// TestDiffNumstat_KeepsTabQuoteAndBackslashNamesLiteral is the regression
// for the second half of the quoting rule: core.quotePath=false turns off
// C-quoting for non-ASCII bytes only, so a name holding a tab, a quote or a
// backslash is still quoted ("we\tird.go", "q\"uote.go") and came back as
// text no pathspec, anchor or index lookup can use -- and unequal to the
// same file's literal name from DirtyPaths/ChangedPaths, which made
// `rgit context` call a modified tracked file untracked. numstat -z emits
// each name as its own bytes, so nothing needs un-escaping.
func TestDiffNumstat_KeepsTabQuoteAndBackslashNamesLiteral(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"we\tird.go", "q\"uote.go", "back\\slash.go", "new\nline.go", "caf\u00e9.go"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, repo := gittest.New(t.Context(), t)
			gittest.Write(t, dir, name, "package p\n")
			gittest.Commit(t.Context(), t, dir, "chore: initial")
			gittest.Write(t, dir, name, "package p\n\nfunc A() int { return 1 }\n")
			gittest.Git(t.Context(), t, dir, "add", "-A")

			entries, err := repo.DiffNumstat(t.Context(), "--staged")
			if err != nil {
				t.Fatalf("DiffNumstat: %v", err)
			}
			if len(entries) != 1 || entries[0].Path != name {
				t.Fatalf("DiffNumstat paths = %+v; want exactly %q, unquoted", entries, name)
			}

			// DirtyPaths reads its own -z listing; the two must agree about
			// the name or context's F rows and T records describe different
			// files.
			dirty, err := repo.DirtyPaths(t.Context())
			if err != nil {
				t.Fatalf("DirtyPaths: %v", err)
			}
			if len(dirty) != 1 || dirty[0] != entries[0].Path {
				t.Errorf("DirtyPaths = %q; want the same literal name as DiffNumstat's %q", dirty, entries[0].Path)
			}
		})
	}
}

// TestDiffPatch pins that DiffPatch returns git's own real patch body
// unmodified, and that it respects the same extra args (--staged, a
// pathspec after --) DiffNumstat already does -- the two are supposed to
// describe the identical scope, just in raw vs. parsed form.
func TestDiffPatch(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "a.txt", "one\n")
	gittest.Write(t, dir, "b.txt", "one\n")
	gittest.Commit(t.Context(), t, dir, "chore: add a and b")

	gittest.Write(t, dir, "a.txt", "two\n")
	gittest.Write(t, dir, "b.txt", "two\n")
	gittest.Git(t.Context(), t, dir, "add", "-A")

	out, err := repo.DiffPatch(ctx, "--staged", "--", "a.txt")
	if err != nil {
		t.Fatalf("DiffPatch: %v", err)
	}
	got := string(out)
	if !strings.Contains(got, "diff --git a/a.txt b/a.txt") {
		t.Errorf("DiffPatch(--staged, a.txt) = %q; want a real patch header for a.txt", got)
	}
	if !strings.Contains(got, "@@") {
		t.Errorf("DiffPatch(--staged, a.txt) = %q; want a hunk marker", got)
	}
	if strings.Contains(got, "b.txt") {
		t.Errorf("DiffPatch(--staged, a.txt) = %q; want b.txt excluded by the pathspec", got)
	}
}

// TestLog_FiltersByPath pins rgit log's own path-scoped shape (docs/USAGE.md
// § Log): a path filter narrows to only the commits that actually touched
// it, the same way plain `git log -- path` does, and every other commit is
// excluded even though it happened in between.
func TestLog_FiltersByPath(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "a.txt", "a\n")
	gittest.Write(t, dir, "b.txt", "b\n")
	gittest.Commit(t.Context(), t, dir, "chore: add a and b")

	gittest.Write(t, dir, "a.txt", "a2\n")
	gittest.Commit(t.Context(), t, dir, "fix(a): bump a")

	gittest.Write(t, dir, "b.txt", "b2\n")
	gittest.Commit(t.Context(), t, dir, "fix(b): bump b")

	out, err := repo.Log(ctx, "", "", []string{"a.txt"}, "--no-patch", "--format=%s")
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	got := string(out)
	if !strings.Contains(got, "bump a") {
		t.Errorf("Log(paths=[a.txt]) = %q; want it to include the commit that touched a.txt", got)
	}
	if strings.Contains(got, "bump b") {
		t.Errorf("Log(paths=[a.txt]) = %q; want it to exclude the commit that never touched a.txt", got)
	}
}

// TestLogTo_MatchesLog pins that the streamed form writes exactly what the
// buffered one returns.
func TestLogTo_MatchesLog(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()
	gittest.Write(t, dir, "a.txt", "a\n")
	gittest.Commit(ctx, t, dir, "chore: add a")
	gittest.Write(t, dir, "a.txt", "a2\n")
	gittest.Commit(ctx, t, dir, "fix: bump a")

	want, err := repo.Log(ctx, "", "", []string{"a.txt"}, "-p")
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	var got bytes.Buffer
	if err := repo.LogTo(ctx, &got, "", "", []string{"a.txt"}, "-p"); err != nil {
		t.Fatalf("LogTo: %v", err)
	}
	if got.String() != string(want) {
		t.Errorf("LogTo = %q; want %q", got.String(), want)
	}
	if err := repo.LogTo(ctx, &got, "not a date", "", nil, "--bogus"); err == nil {
		t.Error("LogTo with a bad flag: want a *GitError")
	}
}

func TestLogLineRangeTo_MatchesLogLineRange(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()
	gittest.Write(t, dir, "a.txt", "one\ntwo\n")
	gittest.Commit(ctx, t, dir, "chore: add a")

	want, err := repo.LogLineRange(ctx, "a.txt", 1, 1, "--no-patch")
	if err != nil {
		t.Fatalf("LogLineRange: %v", err)
	}
	var got bytes.Buffer
	if err := repo.LogLineRangeTo(ctx, &got, "a.txt", 1, 1, "--no-patch"); err != nil {
		t.Fatalf("LogLineRangeTo: %v", err)
	}
	if got.String() != string(want) {
		t.Errorf("LogLineRangeTo = %q; want %q", got.String(), want)
	}
}

// TestLog_SinceExcludesEarlierCommits pins that --since is forwarded to
// git rather than reimplemented: an old commit dated well before the bound
// is excluded, and a commit dated after it is not -- the actual date
// comparison is entirely git's own.
//
// No t.Parallel: t.Setenv forbids it (CONTRIBUTING.md § Tests).
func TestLog_SinceExcludesEarlierCommits(t *testing.T) {
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	t.Setenv("GIT_AUTHOR_DATE", "2020-01-01T00:00:00")
	t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00")
	gittest.Write(t, dir, "f.txt", "one\n")
	gittest.Commit(t.Context(), t, dir, "chore: old commit")

	t.Setenv("GIT_AUTHOR_DATE", "2030-01-01T00:00:00")
	t.Setenv("GIT_COMMITTER_DATE", "2030-01-01T00:00:00")
	gittest.Write(t, dir, "f.txt", "two\n")
	gittest.Commit(t.Context(), t, dir, "chore: new commit")

	out, err := repo.Log(ctx, "2025-01-01", "", nil, "--no-patch", "--format=%s")
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	got := string(out)
	if !strings.Contains(got, "new commit") {
		t.Errorf("Log(since=2025-01-01) = %q; want the 2030 commit included", got)
	}
	if strings.Contains(got, "old commit") {
		t.Errorf("Log(since=2025-01-01) = %q; want the 2020 commit excluded", got)
	}
}

// TestLog_MaxCount pins that Log forwards git's own count limit through its
// existing extra-argument path rather than truncating output in Go.
func TestLog_MaxCount(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	gittest.Write(t, dir, "f.txt", "one\n")
	gittest.Commit(t.Context(), t, dir, "chore: first commit")
	gittest.Write(t, dir, "f.txt", "two\n")
	gittest.Commit(t.Context(), t, dir, "chore: second commit")
	gittest.Write(t, dir, "f.txt", "three\n")
	gittest.Commit(t.Context(), t, dir, "chore: third commit")

	out, err := repo.Log(ctx, "", "", []string{"f.txt"}, "-n", "1", "--no-patch", "--format=%s")
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	got := string(out)
	if got != "chore: third commit\n" {
		t.Errorf("Log(max-count=1) = %q; want only the newest commit", got)
	}
}

// TestUpstreamAndAheadBehind pins the rgit-context B record's own two
// primitives: no upstream configured is a normal negative answer, not a
// failure or a *GitError -- and once one is configured, AheadBehind counts
// diverge correctly in both directions after a local-only commit.
func TestUpstreamAndAheadBehind(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", "package a\n", "chore: initial")

	if _, ok, err := repo.Upstream(t.Context()); err != nil || ok {
		t.Fatalf("Upstream() = (_, %v, %v); want ok=false with no upstream configured", ok, err)
	}
	if _, _, err := repo.AheadBehind(t.Context()); err == nil {
		t.Error("AheadBehind() with no upstream configured; want an error, not a silent 0/0")
	}

	remote := t.TempDir()
	gittest.Git(t.Context(), t, remote, "init", "-q", "--bare")
	gittest.Git(t.Context(), t, dir, "remote", "add", "origin", remote)
	gittest.Git(t.Context(), t, dir, "push", "-q", "-u", "origin", "main")

	name, ok, err := repo.Upstream(t.Context())
	if err != nil || !ok || name != "origin/main" {
		t.Fatalf("Upstream() = (%q, %v, %v); want (\"origin/main\", true, nil)", name, ok, err)
	}
	if ahead, behind, err := repo.AheadBehind(t.Context()); err != nil || ahead != 0 || behind != 0 {
		t.Fatalf("AheadBehind() = (%d, %d, %v); want (0, 0, nil) right after push", ahead, behind, err)
	}

	gittest.Write(t, dir, "b.go", "package a\n")
	gittest.Commit(t.Context(), t, dir, "chore: local-only commit")

	if ahead, behind, err := repo.AheadBehind(t.Context()); err != nil || ahead != 1 || behind != 0 {
		t.Fatalf("AheadBehind() = (%d, %d, %v); want (1, 0, nil) one commit ahead", ahead, behind, err)
	}
}

// TestBatchCatFile pins the batch reader's own two response shapes and
// ordering guarantee against a real `git cat-file --batch` process: found
// blobs come back with their content, missing ones with Exists=false, in
// request order regardless of which rev each one names -- the whole point
// of batching many files' reads into one process (internal/diff's own
// per-file scope.read loop).
func TestBatchCatFile(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "a.go", "package a\n")
	gittest.Write(t, dir, "path with spaces.go", "package a\n")
	gittest.Commit(t.Context(), t, dir, "chore: first")
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() {}\n")
	gittest.Commit(t.Context(), t, dir, "chore: second")

	results, err := repo.BatchCatFile(t.Context(), []gitx.BatchCatFileRequest{
		{Rev: "HEAD", Path: "a.go"},
		{Rev: "HEAD~1", Path: "a.go"},
		{Rev: "HEAD", Path: "path with spaces.go"},
		{Rev: "HEAD", Path: "does-not-exist.go"},
	})
	if err != nil {
		t.Fatalf("BatchCatFile: %v", err)
	}
	if len(results) != 4 {
		t.Fatalf("len(results) = %d; want 4", len(results))
	}

	want := []struct {
		exists  bool
		content string
	}{
		{true, "package a\n\nfunc A() {}\n"},
		{true, "package a\n"},
		{true, "package a\n"},
		{false, ""},
	}
	for i, w := range want {
		if results[i].Exists != w.exists {
			t.Errorf("results[%d].Exists = %v; want %v", i, results[i].Exists, w.exists)
		}
		if w.exists && string(results[i].Content) != w.content {
			t.Errorf("results[%d].Content = %q; want %q", i, results[i].Content, w.content)
		}
	}
}

// TestBatchCatFile_SubmodulePathIsExistsFalse pins the third response shape
// `git cat-file --batch` writes for a gitlink entry: "<sha> submodule\n",
// no size field and no content bytes -- unlike the "<sha> <type> <size>"
// shape TestBatchCatFile above already covers. CatFile (singular, "-p")
// already reports a submodule path as Exists=false, because `cat-file -p
// rev:path` on a gitlink exits non-zero ("Not a valid object name") and
// that non-zero exit hits CatFile's own exists=false convention. BatchCatFile
// has to agree: prefetchBlobs' blobCache doc comment requires a cache hit
// and contentSide.read's live CatFile fallback to answer identically for the
// same (rev, path), and a submodule path reached this exact request shape
// unhandled in production -- rgit diff/commit on any repo with a submodule
// whose pointer changed (docs/USAGE.md's own numstat scope includes gitlink
// entries) errored "malformed response header" instead of treating the
// pointer bump like any other whole-file change.
func TestBatchCatFile_SubmodulePathIsExistsFalse(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", "package a\n", "chore: first")
	gittest.Git(t.Context(), t, dir, "update-index", "--add", "--cacheinfo",
		"160000,0123456789abcdef0123456789abcdef01234567,mysub")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "chore: add gitlink")

	results, err := repo.BatchCatFile(t.Context(), []gitx.BatchCatFileRequest{
		{Rev: "HEAD", Path: "mysub"},
		{Rev: "HEAD", Path: "a.go"},
	})
	if err != nil {
		t.Fatalf("BatchCatFile: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("len(results) = %d; want 2", len(results))
	}
	if results[0].Exists {
		t.Errorf("results[0] (submodule path) Exists = true; want false, matching CatFile's own convention")
	}
	if len(results[0].Content) != 0 {
		t.Errorf("results[0] (submodule path) Content = %q; want empty", results[0].Content)
	}
	if !results[1].Exists || string(results[1].Content) != "package a\n" {
		t.Errorf("results[1] (a.go) = (%v, %q); want (true, %q)", results[1].Exists, results[1].Content, "package a\n")
	}
}

// TestBatchCatFile_EmptyRequestIsANoop pins that zero requests never spawns
// a process at all -- there is nothing for one to answer.
func TestBatchCatFile_EmptyRequestIsANoop(t *testing.T) {
	t.Parallel()
	_, repo := gittest.New(t.Context(), t)

	results, err := repo.BatchCatFile(t.Context(), nil)
	if err != nil || results != nil {
		t.Errorf("BatchCatFile(nil) = (%v, %v); want (nil, nil)", results, err)
	}
}

func TestBatchCatFile_RejectsNewlineOrNULSelector(t *testing.T) {
	t.Parallel()
	_, repo := gittest.New(t.Context(), t)
	for _, req := range []gitx.BatchCatFileRequest{
		{Rev: "HEAD", Path: "a.go\nHEAD:secret.go"},
		{Rev: "HEAD\nHEAD", Path: "a.go"},
		{Rev: "HEAD", Path: "a.go\x00b.go"},
	} {
		_, err := repo.BatchCatFile(t.Context(), []gitx.BatchCatFileRequest{req})
		if err == nil {
			t.Errorf("BatchCatFile(%q:%q) error = nil; want newline/NUL refusal", req.Rev, req.Path)
		}
	}
}

// TestErrorMessagesNameTheCommand pins what a caller actually reads when
// something goes wrong. Both types are surfaced verbatim by internal/app's
// error mapping, so their text is the whole failure report -- and an
// unasserted message is how it can quietly lose the one detail that makes
// it actionable.
func TestErrorMessagesNameTheCommand(t *testing.T) {
	t.Parallel()

	// GitError: git ran and chose a status. The command, the status, and
	// git's own stderr all have to survive, with the stderr trimmed so the
	// message stays one line.
	gerr := &gitx.GitError{
		Args:     []string{"commit", "-m", "x"},
		ExitCode: 128,
		Stderr:   []byte("fatal: nothing to commit\n\n"),
	}
	if got, want := gerr.Error(), "git commit -m x: exit 128: fatal: nothing to commit"; got != want {
		t.Errorf("GitError.Error() = %q; want %q", got, want)
	}
	quiet := &gitx.GitError{
		Args:     []string{"commit", "-m", "x"},
		ExitCode: 1,
		Stdout:   []byte("On branch main\nnothing to commit, working tree clean\n"),
	}
	if got, want := quiet.Error(), "git commit -m x: exit 1: On branch main\nnothing to commit, working tree clean"; got != want {
		t.Errorf("GitError.Error() with empty stderr = %q; want %q", got, want)
	}

	// ExecError: git never ran. It wraps the cause, so errors.Is/As still
	// reach it -- callers distinguish "git failed" from "git is missing".
	cause := os.ErrNotExist
	eerr := &gitx.ExecError{Args: []string{"rev-parse", "HEAD"}, Err: cause}
	if got, want := eerr.Error(), "git rev-parse HEAD: "+cause.Error(); got != want {
		t.Errorf("ExecError.Error() = %q; want %q", got, want)
	}
	if !errors.Is(eerr, cause) {
		t.Error("ExecError does not unwrap to its cause")
	}
}

func TestCommit_ReuseMessageForwarded(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "content\n", "feat: original")
	gittest.Write(t, dir, "a.txt", "staged content\n")
	gittest.Git(t.Context(), t, dir, "add", "a.txt")

	if _, err := repo.Commit(t.Context(), gitx.CommitOptions{
		ReuseMessage: "HEAD",
	}); err != nil {
		t.Fatalf("Commit(--reuse-message=HEAD): %v", err)
	}
	if got := gittest.Git(t.Context(), t, dir, "log", "-1", "--format=%s"); got != "feat: original\n" {
		t.Errorf("reused commit subject = %q; want %q", got, "feat: original\n")
	}
	if got := gittest.Git(t.Context(), t, dir, "show", "HEAD:a.txt"); got != "staged content\n" {
		t.Errorf("HEAD:a.txt = %q; want staged content", got)
	}
}

func stagedA(t *testing.T) (dir string, repo *gitx.Repo) {
	t.Helper()
	dir, repo = gittest.RepoWithFile(t.Context(), t, "a.txt", "content\n", "chore: initial")
	gittest.Write(t, dir, "a.txt", "updated content\n")
	gittest.Git(t.Context(), t, dir, "add", "a.txt")
	return dir, repo
}

func TestCommit_SignoffAppendsSignedOffBy(t *testing.T) {
	t.Parallel()
	dir, repo := stagedA(t)

	if _, err := repo.Commit(t.Context(), gitx.CommitOptions{
		Messages: []string{"feat: signoff"},
		Signoff:  true,
	}); err != nil {
		t.Fatalf("Commit(--signoff): %v", err)
	}
	if got := gittest.Git(t.Context(), t, dir, "log", "-1", "--format=%b"); !strings.Contains(got, "Signed-off-by: rgit Test <rgit-test@example.com>") {
		t.Errorf("commit body = %q; want signoff trailer", got)
	}
}

func TestCommit_TrailerForwarded(t *testing.T) {
	t.Parallel()
	dir, repo := stagedA(t)

	if _, err := repo.Commit(t.Context(), gitx.CommitOptions{
		Messages: []string{"feat: trailer"},
		Trailers: []string{"Refs: #1"},
	}); err != nil {
		t.Fatalf("Commit(--trailer): %v", err)
	}
	if got := gittest.Git(t.Context(), t, dir, "log", "-1", "--format=%b"); !strings.Contains(got, "Refs: #1") {
		t.Errorf("commit body = %q; want trailer", got)
	}
}

func TestCommitOnlyUsesTemporaryIndex(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "a.txt", "a before\n")
	gittest.Write(t, dir, "b.txt", "b before\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	gittest.Write(t, dir, "a.txt", "a after\n")
	gittest.Write(t, dir, "b.txt", "b after\n")
	gittest.Git(t.Context(), t, dir, "add", "a.txt", "b.txt")

	if err := commitOnly(t, repo, []string{"a.txt"}, gitx.CommitOptions{
		Messages: []string{"feat: update a"},
	}); err != nil {
		t.Fatalf("Commit(Only): %v", err)
	}

	if got := gittest.Git(t.Context(), t, dir, "show", "HEAD:a.txt"); got != "a after\n" {
		t.Errorf("HEAD:a.txt = %q; want updated content", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "show", "HEAD:b.txt"); got != "b before\n" {
		t.Errorf("HEAD:b.txt = %q; want prior content", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "diff", "--cached", "--name-only"); got != "b.txt\n" {
		t.Errorf("cached paths after --only commit = %q; want b.txt only", got)
	}
}

// A pre-commit hook that bumps and stages a file runs against --only's
// temporary index; its bump must land in HEAD and in the real index, while
// work staged before the commit stays staged.
func TestCommitOnlySyncsHookStagedPathsToIndex(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "a.txt", "a before\n")
	gittest.Write(t, dir, "version.txt", "1\n")
	gittest.Write(t, dir, "staged.txt", "staged before\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	gittest.InstallHook(t, dir, "pre-commit", "#!/bin/sh\necho 2 > version.txt\ngit add version.txt\n")
	gittest.Write(t, dir, "a.txt", "a after\n")
	gittest.Write(t, dir, "staged.txt", "staged after\n")
	gittest.Git(t.Context(), t, dir, "add", "a.txt", "staged.txt")

	if err := commitOnly(t, repo, []string{"a.txt"}, gitx.CommitOptions{
		Messages: []string{"feat: update a"},
	}); err != nil {
		t.Fatalf("Commit(Only): %v", err)
	}

	if got := gittest.Git(t.Context(), t, dir, "show", "HEAD:version.txt"); got != "2\n" {
		t.Errorf("HEAD:version.txt = %q; want the hook's bump", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "status", "--porcelain"); got != "M  staged.txt\n" {
		t.Errorf("status after --only commit = %q; want only staged.txt staged, index in sync with HEAD", got)
	}
}

// A hook that locates its siblings relative to $0 (husky) must run from its real path under --only.
func TestCommitOnlyHookSeesItsOwnPath(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a before\n", "chore: initial")
	gittest.InstallHook(t, dir, "pre-commit", "#!/bin/sh\ncase \"$0\" in */.git/hooks/pre-commit) ;; *) exit 1 ;; esac\n")
	gittest.Write(t, dir, "a.txt", "a after\n")
	if err := commitOnly(t, repo, []string{"a.txt"}, gitx.CommitOptions{Messages: []string{"feat: a"}}); err != nil {
		t.Fatalf("Commit(Only): %v", err)
	}
}

// A sibling git process (a `git status` refresh) holding index.lock as the
// --only commit lands must be waited out: failing the sync instead leaves the
// real index staging the reversal of the commit that just landed.
func TestCommitOnlyWaitsOutABusyIndexLock(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a before\n", "chore: initial")
	gittest.InstallHook(t, dir, "post-commit", "#!/bin/sh\ntouch .git/index.lock\n(sleep 0.3; rm -f .git/index.lock) >/dev/null 2>&1 &\n")
	gittest.Write(t, dir, "a.txt", "a after\n")

	if err := commitOnly(t, repo, []string{"a.txt"}, gitx.CommitOptions{
		Messages: []string{"feat: update a"},
	}); err != nil {
		t.Fatalf("Commit(Only) with index.lock briefly held: %v", err)
	}
	if got := gittest.Git(t.Context(), t, dir, "diff", "--cached", "--name-only"); got != "" {
		t.Errorf("cached paths after --only commit = %q; want the index in sync with HEAD", got)
	}
}

// The private index must carry the real index's stat data for paths that
// match HEAD: without it git commit's refresh rehashes every tracked file, so
// a --only commit costs a read of the whole worktree.
func TestNewOnlyIndexKeepsStatData(t *testing.T) {
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: initial")
	only, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	defer only.Close()

	t.Setenv("GIT_INDEX_FILE", only.Path)
	out := gittest.Git(t.Context(), t, dir, "ls-files", "--debug", "--", "a.txt")
	if strings.Contains(out, "mtime: 0:0") {
		t.Errorf("private index entry has no stat data:\n%s", out)
	}
}

// A commit killed before Close leaves its private index behind; the next
// NewOnlyIndex clears directories older than an hour and keeps fresh ones.
func TestNewOnlyIndexSweepsStaleDirs(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	stale, fresh := filepath.Join(tmp, "rgit-only-stale"), filepath.Join(tmp, "rgit-only-fresh")
	mergeStale := filepath.Join(tmp, "rgit-merge-stale")
	for _, d := range []string{stale, fresh, mergeStale} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	for _, d := range []string{stale, mergeStale} {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
	_, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: initial")
	only, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	defer only.Close()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale dir survived: %v", err)
	}
	if _, err := os.Stat(mergeStale); !os.IsNotExist(err) {
		t.Errorf("stale rgit-merge-* dir survived: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh dir removed: %v", err)
	}
}

func TestMergeStagedBlobSkipsOversizeBlob(t *testing.T) {
	dir, _ := gittest.RepoWithFile(t.Context(), t, "a.go", "package a\n", "chore: initial")
	log := filepath.Join(t.TempDir(), "catblob")
	t.Setenv("PATH", gittest.GitShim(t, `case " $* " in *" cat-file blob "*) printf x >> `+gitx.ShellQuote(log)+` ;; esac`))
	repo := gitx.New(dir)
	ctx := t.Context()
	baseTree := strings.TrimSpace(gittest.Git(ctx, t, dir, "rev-parse", "HEAD^{tree}"))
	huge := bytes.Repeat([]byte("x"), gitx.BatchCatFileMaxBlob+1)
	stagedSHA, err := repo.HashObject(ctx, "a.go", huge)
	if err != nil {
		t.Fatalf("HashObject(staged): %v", err)
	}
	committedSHA, err := repo.HashObject(ctx, "a.go", []byte("package a\nfunc A() {}\n"))
	if err != nil {
		t.Fatalf("HashObject(committed): %v", err)
	}
	if repo.MergeStagedBlob(ctx, baseTree, "a.go", "100644", stagedSHA, "100644", committedSHA) {
		t.Fatal("MergeStagedBlob ok = true; want the overlap-fail skip")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("cat-file blob ran; oversize blob was materialized: %v", err)
	}
}

// Replaying a commit onto staged work in the same file reads its three blobs
// in one cat-file --batch: three git calls a path, with merge-file and hash-object.
func TestMergeStagedBlobReadsBlobsInOneBatch(t *testing.T) {
	const base = "package a\n\nfunc A() {}\n\nfunc B() {}\n"
	dir, _ := gittest.RepoWithFile(t.Context(), t, "a.go", base, "chore: initial")
	repo := gitx.New(dir)
	ctx := t.Context()
	baseTree := strings.TrimSpace(gittest.Git(ctx, t, dir, "rev-parse", "HEAD^{tree}"))
	stagedSHA, err := repo.HashObject(ctx, "a.go", []byte(strings.Replace(base, "func B() {}", "func B() { _ = 1 }", 1)))
	if err != nil {
		t.Fatalf("HashObject(staged): %v", err)
	}
	committedSHA, err := repo.HashObject(ctx, "a.go", []byte(strings.Replace(base, "func A() {}", "func A() { _ = 2 }", 1)))
	if err != nil {
		t.Fatalf("HashObject(committed): %v", err)
	}
	bin, countFile := gittest.CountingGit(t, "")
	t.Setenv("PATH", bin)

	if !repo.MergeStagedBlob(ctx, baseTree, "a.go", "100644", stagedSHA, "100644", committedSHA) {
		t.Fatal("MergeStagedBlob ok = false; want the two edits merged")
	}
	info, err := os.Stat(countFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 3 {
		t.Errorf("MergeStagedBlob ran %d git calls; want 3", info.Size())
	}
	// A tree where a blob belongs is no merge input.
	if repo.MergeStagedBlob(ctx, baseTree, "a.go", "100644", stagedSHA, "100644", baseTree) {
		t.Error("MergeStagedBlob merged a tree object; want it refused")
	}
}

// An old directory whose commit still holds its lock survives the sweep; once
// the lock is gone the same directory is removed.
func TestNewOnlyIndexSweepSkipsLockedDirs(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	_, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: initial")
	live, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	liveDir := filepath.Dir(live.Path)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(liveDir, old, old); err != nil {
		t.Fatal(err)
	}
	other, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	defer other.Close()
	if _, err := os.Stat(live.Path); err != nil {
		t.Fatalf("locked dir swept: %v", err)
	}
	// Simulate a killed run: lock released, dir left behind.
	live.Close()
	if err := os.Mkdir(liveDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(liveDir, old, old); err != nil {
		t.Fatal(err)
	}
	third, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	defer third.Close()
	if _, err := os.Stat(liveDir); !os.IsNotExist(err) {
		t.Errorf("unlocked old dir survived: %v", err)
	}
}

func TestCommitOnlyCommitsADeletedPath(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "gone.txt", "gone\n")
	gittest.Write(t, dir, "kept.txt", "kept\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	gittest.Git(t.Context(), t, dir, "rm", "--quiet", "gone.txt")

	if err := commitOnly(t, repo, []string{"gone.txt"}, gitx.CommitOptions{
		Messages: []string{"chore: drop gone.txt"},
	}); err != nil {
		t.Fatalf("Commit(Only, deleted path): %v", err)
	}

	if got := gittest.Git(t.Context(), t, dir, "ls-tree", "HEAD", "--", "gone.txt"); got != "" {
		t.Errorf("HEAD gone.txt = %q; want absent from tree", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "show", "HEAD:kept.txt"); got != "kept\n" {
		t.Errorf("HEAD:kept.txt = %q; want untouched", got)
	}
}

func TestCommitOnlyWithNoPathsLeavesOtherStagedWork(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "chore: initial")
	gittest.Write(t, dir, "extra.txt", "staged only\n")
	gittest.Git(t.Context(), t, dir, "add", "extra.txt")

	if err := commitOnly(t, repo, nil, gitx.CommitOptions{
		Amend:  true,
		NoEdit: true,
	}); err != nil {
		t.Fatalf("Commit(Only, no paths): %v", err)
	}

	if got := gittest.Git(t.Context(), t, dir, "ls-tree", "HEAD", "--", "extra.txt"); got != "" {
		t.Errorf("HEAD extra.txt = %q; want absent from amended tree", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "diff", "--cached", "--name-only"); got != "extra.txt\n" {
		t.Errorf("cached paths after --only amend = %q; want extra.txt only", got)
	}
}

// TestCommitOnlyAmendDetectsAForeignCommit pins the check that keeps
// `rgit commit --only --amend` from silently discarding a commit another tool
// landed in between. The private index is seeded from HEAD, so the amend's
// tree is that tree plus the staged targets; git picks the commit to replace
// from HEAD when it starts, so the foreign commit is the one replaced -- its
// content reverts and its commit becomes unreachable. The base's own parent is
// the only thing that distinguishes the two cases, since the replacement's
// parent is the base itself exactly when HEAD had already moved.
func TestCommitOnlyAmendDetectsAForeignCommit(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: initial")
	gittest.Write(t, dir, "b.txt", "b\n")
	gittest.Commit(t.Context(), t, dir, "chore: add b")

	only, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	defer only.Close()
	gittest.Write(t, dir, "a.txt", "a amended\n")
	if err := only.Repo.Add(t.Context(), "a.txt"); err != nil {
		t.Fatalf("Add(a.txt): %v", err)
	}

	// Another writer lands a commit on the base after the private index was
	// seeded -- the window LockCommits cannot close for a non-rgit writer.
	gittest.Write(t, dir, "foreign.txt", "foreign\n")
	gittest.Commit(t.Context(), t, dir, "chore: foreign")

	_, err = repo.Commit(t.Context(), gitx.CommitOptions{
		Amend:  true,
		NoEdit: true,
		Only:   only,
	})
	if err == nil {
		t.Fatal("Commit(--only --amend) = nil; want the moved HEAD reported")
	}
	if !strings.Contains(err.Error(), "HEAD moved while amending") {
		t.Errorf("Commit(--only --amend) error = %q; want it to name the moved HEAD", err)
	}
	if got := gittest.Git(t.Context(), t, dir, "ls-tree", "HEAD", "--", "foreign.txt"); !strings.Contains(got, "foreign.txt") {
		t.Errorf("HEAD foreign.txt = %q; want the foreign commit left in place", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "log", "-1", "--format=%s"); got != "chore: foreign\n" {
		t.Errorf("HEAD subject = %q; want chore: foreign", got)
	}
}

// A writer outside rgit's commit lock can land between Commit's HEAD check
// and git commit reading HEAD. git would then build on that writer's commit
// with a tree seeded before it, reverting its work, so the branch update must
// be refused and nothing else touched. The git wrapper drops hook.* config
// keys so this asserts the file-hook guard git 2.32 can run, not the
// config-defined hook that needs 2.54.
func TestCommitOnlyRefusesAWriterThatLandsBeforeGitStarts(t *testing.T) {
	ignoreConfigDefinedHooks(t)
	for _, amend := range []bool{false, true} {
		t.Run(fmt.Sprintf("amend=%v", amend), func(t *testing.T) {
			dir, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: initial")
			only, err := repo.NewOnlyIndex(t.Context())
			if err != nil {
				t.Fatalf("NewOnlyIndex: %v", err)
			}
			defer only.Close()
			gittest.Write(t, dir, "a.txt", "a changed\n")
			if err := only.Repo.Add(t.Context(), "a.txt"); err != nil {
				t.Fatalf("Add(a.txt): %v", err)
			}
			defer gitx.SetBeforeOnlyCommit(func() {
				gittest.Write(t, dir, "foreign.txt", "foreign\n")
				gittest.Git(t.Context(), t, dir, "add", "foreign.txt")
				gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "chore: foreign")
			})()

			_, err = repo.Commit(t.Context(), gitx.CommitOptions{
				Messages: []string{"chore: change a"},
				Amend:    amend,
				Only:     only,
			})
			if err == nil || !strings.Contains(err.Error(), "HEAD moved") || !strings.Contains(err.Error(), "retry") {
				t.Fatalf("Commit(--only) error = %v; want HEAD moved, retry", err)
			}
			if got := gittest.Git(t.Context(), t, dir, "log", "-1", "--format=%s"); got != "chore: foreign\n" {
				t.Errorf("HEAD subject = %q; want the foreign commit left at the tip", got)
			}
			if got := gittest.Git(t.Context(), t, dir, "diff", "--cached", "--name-only"); got != "" {
				t.Errorf("real index staged %q; want it untouched", got)
			}
			if got := gittest.Git(t.Context(), t, dir, "diff", "--name-only"); got != "a.txt\n" {
				t.Errorf("unstaged paths = %q; want the working-tree edit kept", got)
			}
		})
	}
}

// ignoreConfigDefinedHooks puts a git wrapper first on PATH that drops
// hook.rgit-only-guard.* -c keys, matching git before 2.54 which ignores
// config-defined hooks.
func ignoreConfigDefinedHooks(t *testing.T) {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// Rotate each argument through "$@", skipping a -c hook.rgit-only-guard.* pair.
	script := fmt.Sprintf(`#!/bin/sh
n=$#
while [ "$n" -gt 0 ]; do
	case "$1" in
	-c)
		case "$2" in
		hook.rgit-only-guard.*) shift 2; n=$((n - 2)); continue ;;
		esac
		;;
	esac
	set -- "$@" "$1"
	shift
	n=$((n - 1))
done
exec %q "$@"
`, gitBin)
	shim := filepath.Join(dir, "git")
	if err := os.WriteFile(shim, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(shim)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shim, info.Mode()|0o100); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestWithIndexFileDoesNotMutateProcessEnv(t *testing.T) {
	t.Parallel()
	before, had := os.LookupEnv("GIT_INDEX_FILE")
	_ = gitx.New(t.TempDir()).WithIndexFile(filepath.Join(t.TempDir(), "index"))
	got, still := os.LookupEnv("GIT_INDEX_FILE")
	if had != still || got != before {
		t.Fatalf("GIT_INDEX_FILE process env changed: before had=%v val=%q, after had=%v val=%q", had, before, still, got)
	}
}

// commitOnly commits paths the way rgit commit --only does: staged into a
// private index seeded from HEAD, never into the real one.
func commitOnly(t *testing.T, repo *gitx.Repo, paths []string, opts gitx.CommitOptions) error {
	t.Helper()
	only, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	defer only.Close()
	if len(paths) > 0 {
		if err := only.Repo.Add(t.Context(), paths...); err != nil {
			t.Fatalf("Add(%v): %v", paths, err)
		}
	}
	opts.Only = only
	_, err = repo.Commit(t.Context(), opts)
	return err
}

func TestRepoRunsNoRepoConfiguredPrograms(t *testing.T) {
	ctx := t.Context()
	dir, repo := gittest.New(ctx, t)
	gittest.Write(t, dir, "a.txt", "one\n")
	gittest.Write(t, dir, ".gitattributes", "*.txt diff=evil\n")
	gittest.Commit(ctx, t, dir, "init")

	marker := filepath.Join(t.TempDir(), "ran")
	hook := "touch " + marker
	gittest.Git(ctx, t, dir, "config", "core.fsmonitor", hook)
	gittest.Git(ctx, t, dir, "config", "diff.evil.command", hook)
	gittest.Git(ctx, t, dir, "config", "diff.evil.textconv", hook)
	gittest.Write(t, dir, "a.txt", "two\n")

	if _, err := repo.DiffPatch(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DiffNumstat(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a repo-configured program ran during a read diff")
	}
}

func TestHistoryReadsRunNoRepoConfiguredTextconv(t *testing.T) {
	ctx := t.Context()
	dir, repo := gittest.New(ctx, t)
	write := func(name, body string) {
		t.Helper()
		gittest.Write(t, dir, name, body)
	}
	write(".gitattributes", "*.txt diff=evil\n")
	write("a.txt", "one\ntwo\n")
	gittest.Commit(ctx, t, dir, "init")
	write("a.txt", "one\nthree\n")
	gittest.Commit(ctx, t, dir, "edit")

	marker := filepath.Join(t.TempDir(), "ran")
	gittest.Git(ctx, t, dir, "config", "diff.evil.textconv", "touch "+marker+"; cat")

	if _, err := repo.Blame(ctx, "a.txt", 1, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.LogLineRange(ctx, "a.txt", 1, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Log(ctx, "", "", []string{"a.txt"}, "-p"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a repo-configured textconv program ran during a history read")
	}
}

// A closed private index leaves nothing behind in the temp directory.
func TestOnlyIndexCloseLeavesNoTempEntries(t *testing.T) {
	_, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: initial")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	only, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	only.Close()
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("TMPDIR holds %d entries after Close; want 0", len(entries))
	}
}

// A foreign commit landing between the private index's seed and the commit
// leaves HEAD^1 != the base: finishOnlyCommit must report it rather than
// sync the index to a tree that undoes the foreign work.
func TestFinishOnlyCommitRefusesAMovedBase(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: initial")
	only, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	defer only.Close()
	for _, n := range []string{"b.txt", "c.txt"} {
		gittest.Write(t, dir, n, n+"\n")
		gittest.Git(t.Context(), t, dir, "add", n)
		gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "foreign "+n)
	}
	err = repo.FinishOnlyCommit(t.Context(), gitx.CommitOptions{Only: only})
	if err == nil || !strings.Contains(err.Error(), "HEAD moved") {
		t.Errorf("FinishOnlyCommit = %v; want a HEAD moved error", err)
	}
}

// A signal that kills git while a slow post-commit hook runs lands after the commit:
// the real index must still be synced, or it stages the commit's reversal.
func TestCommitOnlyInterruptedAfterLandingSyncsIndex(t *testing.T) {
	ignoreConfigDefinedHooks(t)
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.txt", "a before\n", "chore: initial")
	marker := filepath.Join(t.TempDir(), "landed")
	gittest.InstallHook(t, dir, "post-commit", "#!/bin/sh\nexec >/dev/null 2>&1\ntouch "+gitx.ShellQuote(marker)+"\nsleep 5\n")
	gittest.Write(t, dir, "a.txt", "a after\n")
	only, err := repo.NewOnlyIndex(t.Context())
	if err != nil {
		t.Fatalf("NewOnlyIndex: %v", err)
	}
	defer only.Close()
	if err := only.Repo.Add(t.Context(), "a.txt"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for {
			if _, err := os.Stat(marker); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if _, err := repo.Commit(ctx, gitx.CommitOptions{Messages: []string{"feat: a"}, Only: only}); err == nil {
		t.Fatal("Commit returned nil after git was killed; want the interruption reported")
	}
	if got := gittest.Git(t.Context(), t, dir, "log", "-1", "--format=%s"); got != "feat: a\n" {
		t.Fatalf("HEAD subject = %q; the commit did not land", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "status", "--porcelain"); got != "" {
		t.Errorf("status after interrupted --only commit = %q; want the index in sync with HEAD", got)
	}
}

func TestResetCommand(t *testing.T) {
	t.Parallel()
	if got := gitx.ResetCommand(nil); got != "git reset" {
		t.Errorf("empty output: got %q, want plain git reset", got)
	}
	if got, want := gitx.ResetCommand([]byte("a b\x00it's\x00")), `git reset -- 'a b' 'it'\''s'`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestNew_DisablesCredentialPromptWithoutTerminal pins the USAGE.md promise:
// with stdin not a terminal, git runs with GIT_TERMINAL_PROMPT=0 unless the
// caller set the variable.
func TestNew_DisablesCredentialPromptWithoutTerminal(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  *string
		want string
	}{
		{name: "unset", want: "0"},
		{name: "caller value kept", set: new("1"), want: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GIT_TERMINAL_PROMPT", "")
			if tc.set != nil {
				t.Setenv("GIT_TERMINAL_PROMPT", *tc.set)
			} else if err := os.Unsetenv("GIT_TERMINAL_PROMPT"); err != nil {
				t.Fatal(err)
			}
			log, bin := gittest.TerminalPromptLog(t)
			t.Setenv("PATH", bin)
			dir, repo := gittest.New(t.Context(), t)
			_ = dir
			if _, err := repo.IgnoreCase(t.Context()); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(log) //nolint:gosec // log is under the test's temp dir
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Fields(string(raw))
			if len(lines) == 0 || lines[len(lines)-1] != tc.want {
				t.Errorf("git saw GIT_TERMINAL_PROMPT=%v; want last %q", lines, tc.want)
			}
		})
	}
}

// TestHookRunnable pins the per-platform rule behind --only's hook wrapping:
// Windows has no exec bit, so every regular hook file counts there.
func TestHookRunnable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	plain := filepath.Join(dir, "pre-commit")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "commit-msg")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // executable hook is the behavior under test
		t.Fatal(err)
	}
	stat := func(p string) os.FileInfo {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	for _, tc := range []struct {
		goos string
		path string
		want bool
	}{
		{"linux", plain, false},
		{"linux", exe, true},
		{"windows", plain, true},
		{"windows", exe, true},
		{"windows", dir, false},
	} {
		if got := gitx.HookRunnable(stat(tc.path), tc.goos); got != tc.want {
			t.Errorf("HookRunnable(%s, %s) = %v; want %v", filepath.Base(tc.path), tc.goos, got, tc.want)
		}
	}
}

func TestFindRename_TakesBracketPathLiterally(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "r/old.py", "def A():\n    return 1\n", "chore: add")
	gittest.Write(t, dir, "r/i.py", "totally\ndifferent\ncontent\nhere\n")
	gittest.Git(t.Context(), t, dir, "add", "r/i.py")
	gittest.Git(t.Context(), t, dir, "mv", "r/old.py", "r/[id].py")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "chore: rename")
	if _, _, found, err := repo.FindRename(t.Context(), "HEAD", "r/i.py"); err != nil || found {
		t.Errorf("FindRename(r/i.py) found=%t err=%v; want not found", found, err)
	}
	if _, old, found, err := repo.FindRename(t.Context(), "HEAD", "r/[id].py"); err != nil || !found || old != "r/old.py" {
		t.Errorf("FindRename(r/[id].py) = %q %t %v", old, found, err)
	}
}

func TestLockCommitsNamesTheHolderWhileWaiting(t *testing.T) {
	t.Parallel()
	_, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	unlock, err := repo.LockCommits(ctx)
	if err != nil {
		t.Fatalf("first LockCommits: %v", err)
	}
	notice := &noticeWriter{seen: make(chan struct{})}
	released := make(chan struct{})
	go func() {
		<-notice.seen
		unlock()
		close(released)
	}()
	second, err := repo.LockCommitsWithNotice(ctx, notice, time.Millisecond)
	if err != nil {
		t.Fatalf("second lockCommits: %v", err)
	}
	second()
	<-released
	if want := "pid " + strconv.Itoa(os.Getpid()); !strings.Contains(notice.String(), want) {
		t.Errorf("notice = %q; want it to name %q", notice.String(), want)
	}
}

func TestSweepTempIndex(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	indexDir := filepath.Join(dir, ".git")
	stale := filepath.Join(indexDir, "rgit-index-123456")
	live := filepath.Join(indexDir, "rgit-index-p"+strconv.Itoa(os.Getpid())+"-123456")
	for _, path := range []string{stale, live} {
		if err := os.WriteFile(path, []byte("index"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	indexLock := filepath.Join(indexDir, "index.lock")
	if err := os.WriteFile(indexLock, []byte("other writer"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, err := repo.LockCommits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if data, err := os.ReadFile(indexLock); err != nil || string(data) != "other writer" { //nolint:gosec // lock under the test repo
		t.Fatalf("index lock changed: %q, %v", data, err)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("legacy temp removed while index lock exists: %v", err)
	}
	if err := os.Remove(indexLock); err != nil {
		t.Fatal(err)
	}
	unlock, err = repo.LockCommits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale temp remains: %v", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("live temp removed: %v", err)
	}
	if _, err := repo.Commit(t.Context(), gitx.CommitOptions{Messages: []string{"test: commit"}, AllowEmpty: true}); err != nil {
		t.Fatal(err)
	}
}

// noticeWriter closes seen on its first Write, so a test can key on the waiting notice.
type noticeWriter struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	once sync.Once
	seen chan struct{}
}

func (w *noticeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	w.mu.Unlock()
	w.once.Do(func() { close(w.seen) })
	return n, err
}

func (w *noticeWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestLockCommitsReturnsOnCancel(t *testing.T) {
	t.Parallel()
	_, repo := gittest.New(t.Context(), t)
	unlock, err := repo.LockCommits(t.Context())
	if err != nil {
		t.Fatalf("first LockCommits: %v", err)
	}
	defer unlock()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	notice := &noticeWriter{seen: make(chan struct{})}
	go func() {
		<-notice.seen
		cancel()
	}()
	_, err = repo.LockCommitsWithNotice(ctx, notice, time.Millisecond)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lockCommits after cancel = %v; want context.Canceled", err)
	}
}
