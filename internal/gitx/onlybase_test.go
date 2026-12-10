package gitx_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

func TestCheckOnlyBaseAcceptsHEADBuiltOnTheSeededCommit(t *testing.T) {
	t.Parallel()
	dir, repo := commitRepo(t)
	writeCommit(t, dir, "one\n", "chore: one")
	base := headSHA(t, dir)
	writeCommit(t, dir, "two\n", "chore: two")

	err := repo.CheckOnlyBase(t.Context(), gitx.CommitOptions{
		Only: &gitx.OnlyIndex{BaseCommit: base},
	})
	if err != nil {
		t.Fatalf("checkOnlyBase(parent is base) = %v; want nil", err)
	}
}

func TestCheckOnlyBaseRefusesWhenHEADParentIsNotTheSeededCommit(t *testing.T) {
	t.Parallel()
	dir, repo := commitRepo(t)
	writeCommit(t, dir, "one\n", "chore: one")
	writeCommit(t, dir, "two\n", "chore: two")
	head := headSHA(t, dir)

	err := repo.CheckOnlyBase(t.Context(), gitx.CommitOptions{
		Only: &gitx.OnlyIndex{BaseCommit: head},
	})
	if err == nil {
		t.Fatal("checkOnlyBase(base is HEAD) = nil; want HEAD-moved error")
	}
	if !strings.Contains(err.Error(), "HEAD moved from") {
		t.Errorf("checkOnlyBase error = %q; want it to name the moved HEAD", err)
	}
}

func TestCheckOnlyBaseAmendAcceptsWhenParentsStillMatch(t *testing.T) {
	t.Parallel()
	dir, repo := commitRepo(t)
	writeCommit(t, dir, "one\n", "chore: one")
	writeCommit(t, dir, "two\n", "chore: two")
	base := headSHA(t, dir)

	err := repo.CheckOnlyBase(t.Context(), gitx.CommitOptions{
		Amend: true,
		Only:  &gitx.OnlyIndex{BaseCommit: base},
	})
	if err != nil {
		t.Fatalf("checkOnlyBase(amend, same parent) = %v; want nil", err)
	}
}

func TestCheckOnlyBaseAmendRefusesWhenAForeignCommitWasReplaced(t *testing.T) {
	t.Parallel()
	dir, repo := commitRepo(t)
	writeCommit(t, dir, "one\n", "chore: one")
	base := headSHA(t, dir)
	writeCommit(t, dir, "two\n", "chore: two")

	err := repo.CheckOnlyBase(t.Context(), gitx.CommitOptions{
		Amend: true,
		Only:  &gitx.OnlyIndex{BaseCommit: base},
	})
	if err == nil {
		t.Fatal("checkOnlyBase(amend after a later commit) = nil; want parent mismatch")
	}
	if !strings.Contains(err.Error(), "HEAD moved while amending") {
		t.Errorf("checkOnlyBase error = %q; want it to name the amend mismatch", err)
	}
}

func TestCheckOnlyBaseAmendOfARootCommitAcceptsARootHEAD(t *testing.T) {
	t.Parallel()
	dir, repo := commitRepo(t)
	writeCommit(t, dir, "one\n", "chore: one")
	base := headSHA(t, dir)

	err := repo.CheckOnlyBase(t.Context(), gitx.CommitOptions{
		Amend: true,
		Only:  &gitx.OnlyIndex{BaseCommit: base},
	})
	if err != nil {
		t.Fatalf("checkOnlyBase(amend root) = %v; want nil -- neither side has a parent", err)
	}
}

func commitRepo(t *testing.T) (dir string, repo *gitx.Repo) {
	t.Helper()
	return gittest.New(t.Context(), t)
}

func writeCommit(t *testing.T, dir, content, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t.Context(), t, dir, "add", "a.txt")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", msg)
}

func headSHA(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(gittest.Git(t.Context(), t, dir, "rev-parse", "--verify", "HEAD"))
}
