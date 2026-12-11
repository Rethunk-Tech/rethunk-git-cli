package gitx_test

import (
	"os"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

func TestOpAndStashPseudoRefs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir, repo := gittest.New(ctx, t)
	gittest.Write(t, dir, "file.txt", "content\n")
	gittest.Commit(ctx, t, dir, "initial")
	sha, _, err := repo.RevParseVerify(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	wtDir := t.TempDir() + "/wt"
	gittest.Git(ctx, t, dir, "worktree", "add", "-q", "--detach", wtDir)
	wt := gitx.New(wtDir)

	check := func(r *gitx.Repo, want string) {
		t.Helper()
		op, ok, err := r.SequencerOp(ctx)
		if err != nil || op != want || ok != (want != "") {
			t.Fatalf("SequencerOp = (%q, %v, %v); want %q", op, ok, err, want)
		}
	}
	put := func(gitDir, name string) {
		t.Helper()
		if err := os.WriteFile(gitDir+"/"+name, []byte(sha+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ file, op string }{
		{"MERGE_HEAD", "merge"},
		{"CHERRY_PICK_HEAD", "cherry-pick"},
		{"REVERT_HEAD", "revert"},
		{"REBASE_HEAD", "rebase"},
		{"BISECT_HEAD", "bisect"},
	} {
		put(dir+"/.git", c.file)
		check(repo, c.op)
		check(wt, "") // pseudo-refs belong to one worktree's git dir
		if err := os.Remove(dir + "/.git/" + c.file); err != nil {
			t.Fatal(err)
		}
	}

	put(dir+"/.git", "REBASE_HEAD")
	put(dir+"/.git", "MERGE_HEAD")
	check(repo, "merge") // precedence
	_ = os.Remove(dir + "/.git/MERGE_HEAD")
	_ = os.Remove(dir + "/.git/REBASE_HEAD")
	check(repo, "")

	put(strings.TrimSpace(gittest.Git(ctx, t, wtDir, "rev-parse", "--absolute-git-dir")), "REVERT_HEAD")
	check(wt, "revert")
	check(repo, "")

	gittest.Write(t, dir, "file.txt", "changed\n")
	gittest.Git(ctx, t, dir, "stash", "push")
	if op, stash, err := repo.OpAndStash(ctx); err != nil || op != "" || !stash {
		t.Fatalf("OpAndStash = (%q, %v, %v); want no op, stash", op, stash, err)
	}
}
