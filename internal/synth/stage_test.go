package synth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

func TestFinishFilesCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p := &Plan{}
	if err := p.finishFiles(ctx, nil, nil, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("finishFiles error = %v; want context.Canceled", err)
	}
}

// TestOpenFilePlan_UnsupportedLanguageReason pins the exit-9 message
// openFilePlan builds when no grammar matches. The old message was always
// "no grammar registered for " + ext, which for an extensionless path
// rendered as a dangling "... for " with no sign that shebang sniffing was
// even attempted -- these cases pin the replacement across an unmapped
// extension, an unmapped shebang, and no worktree copy to sniff at all.
func TestOpenFilePlan_UnsupportedLanguageReason(t *testing.T) {
	t.Parallel()

	t.Run("unmapped extension with no shebang names both", func(t *testing.T) {
		t.Parallel()
		dir, repo := gittest.New(t.Context(), t)
		gittest.Write(t, dir, "main.rb", "def main; end\n")

		_, err := openFilePlan(t.Context(), repo, dir, "main.rb")

		var perr *PathError
		if !errors.As(err, &perr) {
			t.Fatalf("openFilePlan error = %v; want *PathError", err)
		}
		want := `no grammar registered for main.rb (extension ".rb", shebang unmapped)`
		if perr.Reason != want {
			t.Errorf("Reason = %q; want %q", perr.Reason, want)
		}
	})

	t.Run("extensionless path with an unmapped shebang", func(t *testing.T) {
		t.Parallel()
		dir, repo := gittest.New(t.Context(), t)
		gittest.Write(t, dir, "bin/hook", "echo hi\n")

		_, err := openFilePlan(t.Context(), repo, dir, "bin/hook")

		var perr *PathError
		if !errors.As(err, &perr) {
			t.Fatalf("openFilePlan error = %v; want *PathError", err)
		}
		want := `no grammar registered for bin/hook (extension "", shebang unmapped)`
		if perr.Reason != want {
			t.Errorf("Reason = %q; want %q", perr.Reason, want)
		}
	})

	t.Run("extensionless path deleted from the worktree samples HEAD", func(t *testing.T) {
		t.Parallel()
		dir, repo := gittest.RepoWithFile(t.Context(), t, "bin/hook", "echo hi\n", "chore: add hook")
		if err := os.Remove(filepath.Join(dir, "bin", "hook")); err != nil {
			t.Fatal(err)
		}

		_, err := openFilePlan(t.Context(), repo, dir, "bin/hook")

		var perr *PathError
		if !errors.As(err, &perr) {
			t.Fatalf("openFilePlan error = %v; want *PathError", err)
		}
		want := `no grammar registered for bin/hook (extension "", shebang unmapped)`
		if perr.Reason != want {
			t.Errorf("Reason = %q; want %q", perr.Reason, want)
		}
	})
}

func TestOpenFilePlan_UsesNonEmptyIndexBlobWhenWorktreeGone(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	want := "package sample\n\nfunc New() {}\n"
	gittest.Write(t, dir, "new.go", want)
	gittest.Git(t.Context(), t, dir, "add", "new.go")
	if err := os.Remove(filepath.Join(dir, "new.go")); err != nil {
		t.Fatal(err)
	}

	fp, err := openFilePlan(t.Context(), repo, dir, "new.go")
	if err != nil {
		t.Fatalf("openFilePlan: %v", err)
	}
	defer fp.close()
	if !fp.workExists {
		t.Fatal("workExists = false; want index-backed source")
	}
	if string(fp.workSrc) != want {
		t.Errorf("workSrc = %q; want %q", fp.workSrc, want)
	}
	if fp.headExists {
		t.Error("headExists = true; want false for an uncommitted new file")
	}
}

func TestOpenFilePlan_RefusesEmptyIntentToAddWithoutWorktree(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "new.go", "package sample\n\nfunc New() {}\n")
	gittest.Git(t.Context(), t, dir, "add", "-N", "new.go")
	if err := os.Remove(filepath.Join(dir, "new.go")); err != nil {
		t.Fatal(err)
	}

	_, err := openFilePlan(t.Context(), repo, dir, "new.go")
	var perr *PathError
	if !errors.As(err, &perr) {
		t.Fatalf("openFilePlan error = %v; want *PathError", err)
	}
	if !strings.Contains(perr.Reason, "empty intent-to-add blob") {
		t.Errorf("PathError.Reason = %q; want empty intent-to-add explanation", perr.Reason)
	}
}

// TestPathspecFileCounts_UnreadableUntrackedFileWarns pins the --dry-run
// counting path: an untracked file whose content cannot be read must not
// just vanish from the preview -- the numstat and ls-files failures right
// above it in pathspecFileCounts both warn instead of silently shrinking
// the total, and an unreadable untracked file is the same kind of gap.
func TestPathspecFileCounts_UnreadableUntrackedFileWarns(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	full := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(full, []byte("shh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(full, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(full, 0o644); err != nil { //nolint:gosec // restore the test fixture mode
			t.Errorf("restore test fixture mode: %v", err)
		}
	})

	files, warnings := pathspecFileCounts(ctx, repo, dir, "secret.txt", true, nil)

	for _, f := range files {
		if f.path == "secret.txt" {
			t.Errorf("unreadable file %q was still counted: %+v", f.path, f)
		}
	}
	found := false
	for _, w := range warnings {
		if strings.Contains(w, "secret.txt") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v; want one naming secret.txt", warnings)
	}
}

func TestStage_PromisorMissingBlobIsAnError(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.BloblessClone(t.Context(), t)

	// CatFile fails before symbol classification can inspect the missing blob.
	err := stageTargets(t.Context(), repo, dir, []Target{AnchorTarget("tracked.go", "@header")})

	var gerr *gitx.GitError
	if !errors.As(err, &gerr) {
		t.Fatalf("Stage error = %v (%T); want *gitx.GitError", err, err)
	}
	if gerr.ExitCode != 128 {
		t.Errorf("Stage exit code = %d; want 128", gerr.ExitCode)
	}
	if len(gerr.Stderr) == 0 {
		t.Error("Stage GitError.Stderr is empty; want git's diagnostic")
	}
}

// TestStage_MidLoopFailureLeavesIndexUntouched pins Apply's atomicity: when
// the second file's staging fails after the first already staged, the
// caller's index must read exactly as before Apply ran -- the earlier blob
// went to a temp index that is discarded, and unrelated pre-staged work
// survives. Deleting b.go after resolution forces the failure inside Apply
// itself (resolveMode stats a worktree file the plan recorded as present),
// past the point a files-one-at-a-time staging would already have dirtied
// the index.
//
// The temp index lives on the Repo, so this is safe to run beside other
// tests that also talk to git.
func TestStage_MidLoopFailureLeavesIndexUntouched(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 1\n}\n")
	gittest.Write(t, dir, "b.go", "package b\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Write(t, dir, "other.txt", "staged\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")

	// Unrelated pre-staged work the failure must preserve.
	gittest.Write(t, dir, "other.txt", "staged change\n")
	gittest.Git(t.Context(), t, dir, "add", "--", "other.txt")

	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 111\n}\n")
	gittest.Write(t, dir, "b.go", "package b\n\nfunc B() int {\n\treturn 222\n}\n")
	plan, err := PlanStage(ctx, repo, dir, []Target{AnchorTarget("a.go", "A"), AnchorTarget("b.go", "B")})
	if err != nil {
		t.Fatalf("PlanStage: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "b.go")); err != nil {
		t.Fatal(err)
	}

	if err := plan.Apply(ctx, repo, dir); err == nil {
		t.Fatal("Apply = nil; want the deleted file's mode lookup to fail")
	}

	if got := strings.TrimSpace(gittest.Git(t.Context(), t, dir, "diff", "--cached", "--name-only")); got != "other.txt" {
		t.Errorf("staged after failed Apply = %q; want only pre-staged other.txt", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "show", ":other.txt"); !strings.Contains(got, "staged change") {
		t.Errorf(":other.txt = %q; want pre-staged change preserved", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "show", ":a.go"); strings.Contains(got, "return 111") {
		t.Errorf(":a.go = %q; want HEAD content, nothing of the failed stage", got)
	}
	if got, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "a.go"))); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(got), "return 111") {
		t.Errorf("worktree a.go = %q; want the edit still there, untouched", got)
	}
}

// TestStage_SuccessStagesExactlyPlannedBlobs pins the success path of the
// same machinery: the planned anchor's blob lands in the index, nothing
// else moves, and the worktree is byte-identical before and after.
func TestStage_SuccessStagesExactlyPlannedBlobs(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	before, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "a.go")))
	if err != nil {
		t.Fatal(err)
	}

	if err := stageTargets(ctx, repo, dir, []Target{AnchorTarget("a.go", "A")}); err != nil {
		t.Fatalf("stageTargets: %v", err)
	}

	indexed := gittest.Git(t.Context(), t, dir, "show", ":a.go")
	if !strings.Contains(indexed, "return 111") {
		t.Errorf(":a.go = %q; want the synthesized A edit staged", indexed)
	}
	if !strings.Contains(indexed, "return 2") {
		t.Errorf(":a.go = %q; want B's HEAD body carried through", indexed)
	}
	if got := strings.TrimSpace(gittest.Git(t.Context(), t, dir, "status", "--porcelain")); got != "M  a.go" {
		t.Errorf("status = %q; want exactly the staged a.go edit", got)
	}
	if after, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "a.go"))); err != nil {
		t.Fatal(err)
	} else if string(after) != string(before) {
		t.Errorf("worktree a.go changed by staging: before %q, after %q", before, after)
	}
}

// stageTargets runs synth's two steps back to back. Production always keeps
// them apart -- rgit commit resolves first so --dry-run and the exit-11
// "nothing to commit" check can decide before anything is written.
func stageTargets(ctx context.Context, repo *gitx.Repo, root string, targets []Target) error {
	plan, err := PlanStage(ctx, repo, root, targets)
	if err != nil {
		return err
	}
	return plan.Apply(ctx, repo, root)
}

// TestIndexLockAndSeedFailures drives the error paths around git's index
// lock and the temp-index seed: a held lock under a cancelled context, an
// uncreatable lock, an unreadable index, and Restore against a held lock.
func TestIndexLockAndSeedFailures(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name string
		run  func(ctx context.Context, t *testing.T, dir string) error
		want string
	}{
		{"held lock, cancelled context", func(_ context.Context, t *testing.T, dir string) error {
			index := filepath.Join(dir, ".git", "index")
			if err := os.WriteFile(index+".lock", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := lockIndex(canceled, index)
			return err
		}, "context canceled"},
		{"lock directory missing", func(ctx context.Context, t *testing.T, dir string) error {
			_, err := lockIndex(ctx, filepath.Join(dir, "nope", "index"))
			return err
		}, "unable to create"},
		{"index is not a file", func(_ context.Context, t *testing.T, dir string) error {
			final := filepath.Join(dir, "idx")
			if err := os.Mkdir(final, 0o750); err != nil {
				t.Fatal(err)
			}
			_, err := seedTempIndex(final)
			return err
		}, "is a directory"},
		{"restore against a held lock", func(ctx context.Context, t *testing.T, dir string) error {
			snap, err := SnapshotIndex(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			snap.applied = []byte("x")
			if err := os.WriteFile(snap.path+".lock", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return snap.Restore(canceled)
		}, "context canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: initial")
			err := tt.run(t.Context(), t, dir)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v; want it to contain %q", err, tt.want)
			}
		})
	}
}

// With eol=crlf the committed blob is LF while the worktree is CRLF; counts must follow the blob.
func TestPlanStageCountsEolCRLFAgainstFilteredBlob(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, ".gitattributes", "*.go text eol=crlf\n")
	gittest.Write(t, dir, "a.go", "package a\r\n\r\nfunc A() int {\r\n\treturn 1\r\n}\r\n\r\nfunc B() int {\r\n\treturn 2\r\n}\r\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	gittest.Write(t, dir, "a.go", "package a\r\n\r\nfunc A() int {\r\n\treturn 10\r\n}\r\n\r\nfunc B() int {\r\n\treturn 2\r\n}\r\n")
	plan, err := PlanStage(t.Context(), repo, dir, []Target{AnchorTarget("a.go", "A")})
	if err != nil {
		t.Fatalf("PlanStage: %v", err)
	}
	if r := plan.Results[0]; r.Added != 1 || r.Deleted != 1 {
		t.Errorf("counts = +%d/-%d; want +1/-1", r.Added, r.Deleted)
	}
}

// The count includes every blank line the splice writes or drops, so it matches git's own summary
// where PEP 8 puts two between top-level definitions.
func TestPlanStageCountsPythonSeparatorLines(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "s.py",
		"import os\n\n\ndef one():\n    return 1\n\n\ndef two():\n    return 2\n\n\ndef three():\n    return 3\n", "chore: initial")
	gittest.Write(t, dir, "s.py", "import os\n\n\ndef one():\n    return 1\n\n\ndef zero():\n    return 0\n\n\ndef two():\n    return 2\n")
	plan, err := PlanStage(t.Context(), repo, dir, []Target{AnchorTarget("s.py", "zero"), AnchorTarget("s.py", "three")})
	if err != nil {
		t.Fatalf("PlanStage: %v", err)
	}
	if r := plan.Results[0]; r.Added != 4 || r.Deleted != 0 {
		t.Errorf("zero = +%d/-%d; want +4/-0", r.Added, r.Deleted)
	}
	if r := plan.Results[1]; r.Added != 0 || r.Deleted != 4 {
		t.Errorf("three = +%d/-%d; want +0/-4", r.Added, r.Deleted)
	}
}

// A sibling `git add` between SnapshotIndex and ApplyWithSnapshot's index lock
// is part of the before-state, so a hook rejection's Restore keeps it staged.
func TestRestoreKeepsSiblingStagedBeforeIndexLock(t *testing.T) {
	ctx := t.Context()
	dir, repo := gittest.RepoWithFile(ctx, t, "a.txt", "a\n", "chore: initial")
	gittest.Write(t, dir, "a.txt", "a changed\n")
	gittest.Write(t, dir, "c.txt", "sibling\n")

	plan, err := PlanStage(ctx, repo, dir, []Target{PathTarget("a.txt")})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := SnapshotIndex(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(ctx, t, dir, "add", "c.txt")
	if err := plan.ApplyWithSnapshot(ctx, repo, dir, snap); err != nil {
		t.Fatal(err)
	}
	if err := snap.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if got := gittest.Git(ctx, t, dir, "diff", "--cached", "--name-only"); got != "c.txt\n" {
		t.Errorf("staged after rollback = %q; want the sibling's c.txt kept staged", got)
	}
}

// openFilePlan plans a file against HEAD.
func openFilePlan(ctx context.Context, repo *gitx.Repo, root, path string) (*filePlan, error) {
	return openFilePlanFrom(ctx, repo, root, path, "HEAD", nil)
}

// A plan over many symbol files reads git once for all of them, and stages
// them with one update-index: only hash-object still runs per file.
func TestPlanAndStageSpawnsDoNotGrowWithFiles(t *testing.T) {
	ctx := t.Context()
	dir, repo := gittest.New(ctx, t)
	const files = 6
	var targets, pathTargets []Target
	for i := range files {
		name := fmt.Sprintf("f%d.go", i)
		gittest.Write(t, dir, name, "package p\n\nfunc F() int { return 0 }\n")
		targets = append(targets, AnchorTarget(name, "F"))
		pathTargets = append(pathTargets, PathTarget(name))
	}
	gittest.Git(ctx, t, dir, "add", ".")
	gittest.Git(ctx, t, dir, "commit", "-q", "-m", "chore: initial")
	for i := range files {
		gittest.Write(t, dir, fmt.Sprintf("f%d.go", i), "package p\n\nfunc F() int { return 1 }\n")
	}
	// Answered once per Repo; read here so it is not counted below.
	if _, err := repo.IgnoreCase(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TrustExecBit(ctx); err != nil {
		t.Fatal(err)
	}
	bin, countFile := gittest.CountingGit(t, "")
	t.Setenv("PATH", bin)
	spawns := func() int64 {
		info, err := os.Stat(countFile)
		if err != nil {
			return 0
		}
		return info.Size()
	}

	if _, err := PlanStage(ctx, repo, dir, pathTargets); err != nil {
		t.Fatal(err)
	}
	pathPlanned := spawns()
	if want := int64(2*files + 2); pathPlanned != want {
		t.Errorf("PlanStage ran %d git calls for %d path targets; want %d (one check-ignore, one rev-parse, numstat and ls-files --others each)", pathPlanned, files, want)
	}

	plan, err := PlanStage(ctx, repo, dir, targets)
	if err != nil {
		t.Fatal(err)
	}
	planned := spawns() - pathPlanned
	if planned != 4 {
		t.Errorf("PlanStage ran %d git calls for %d files; want 4 (check-ignore, ls-files -u, ls-files -v, cat-file --batch)", planned, files)
	}
	if err := plan.StageInto(ctx, repo, dir, repo); err != nil {
		t.Fatal(err)
	}
	if staged := spawns() - planned - pathPlanned; staged != files+1 {
		t.Errorf("StageInto ran %d git calls for %d files; want %d (one hash-object each, one update-index)", staged, files, files+1)
	}
	if got := gittest.Git(ctx, t, dir, "diff", "--cached", "--name-only"); strings.Count(got, "\n") != files {
		t.Errorf("staged = %q; want all %d files", got, files)
	}
}
