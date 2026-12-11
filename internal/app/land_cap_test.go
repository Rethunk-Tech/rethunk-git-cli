package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// A branch policy on a host land cannot open PRs on is named, not relayed as a raw push failure.
func TestLandNamesPullRequestPolicyOnOtherHost(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	hook := "#!/bin/sh\necho 'TF402455: Pushes to this branch are not permitted; you must use a pull request to update this branch.' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte(hook), 0o700); err != nil { //nolint:gosec // a hook must be executable
		t.Fatal(err)
	}
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, stdout, _ := landDepsOut(t)
	code := landRepos(t.Context(), []string{dir}, false, false, d)
	want := dir + ": red (the remote requires a pull request; land opens PRs on github.com only)\n"
	if code != exitcode.Code(1) || stdout.String() != want {
		t.Errorf("code = %v stdout = %q; want 1 and %q", code, stdout.String(), want)
	}
	if got := remoteHost("https://org@dev.azure.com/org/proj/_git/repo"); got != "dev.azure.com" {
		t.Errorf("remoteHost = %q", got)
	}
}

// The default branch is found without origin/HEAD and under any name: from the remote's own HEAD
// (then stored), from a remote not called origin, and from the main checkout when there is no remote.
func TestLandDefaultBranchDiscovery(t *testing.T) {
	t.Parallel()
	d := testLandDeps(t)

	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "base")
	gitOut(t, dir, "branch", "-m", "trunk")
	wt, _ := featWorktree(t, dir)
	for _, from := range []string{dir, wt} {
		if def, ok := defaultBranchChecked(from, d); !ok || def != "trunk" {
			t.Errorf("no remote, from %s: default = %q, %v; want trunk", from, def, ok)
		}
	}

	bare := t.TempDir()
	gitOut(t, bare, "init", "--bare", "-b", "trunk")
	gitOut(t, dir, "remote", "add", "up", bare)
	if def, ok := defaultBranchChecked(wt, d); !ok || def != "trunk" {
		t.Errorf("empty remote: default = %q, %v; want trunk", def, ok)
	}
	gitOut(t, dir, "push", "up", "trunk", "feat")
	gitOut(t, dir, "checkout", "-q", "-b", "side")
	if def, ok := defaultBranchChecked(dir, d); !ok || def != "trunk" {
		t.Errorf("remote HEAD: default = %q, %v; want trunk", def, ok)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "symbolic-ref", "refs/remotes/up/HEAD")); got != "refs/remotes/up/trunk" {
		t.Errorf("up/HEAD = %q; want it stored", got)
	}

	// An unreachable remote must not make the checked-out branch the default.
	gitOut(t, dir, "symbolic-ref", "-d", "refs/remotes/up/HEAD")
	gitOut(t, dir, "remote", "set-url", "up", filepath.Join(bare, "gone"))
	if def, ok := defaultBranchChecked(dir, d); ok {
		t.Errorf("unreachable remote: default = %q; want none", def)
	}
}
