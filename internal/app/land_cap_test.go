package app

import (
	"errors"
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

// Land pushes where a bare git push would: remote.pushDefault beats the branch's upstream remote.
// A submodule's pin is looked for on the submodule's own remote, whatever it is called.
func TestLandPushesToPushRemote(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	fork := t.TempDir()
	gitOut(t, fork, "init", "--bare", "-b", "main")
	gitOut(t, dir, "remote", "add", "fork", fork)
	gitOut(t, dir, "push", "-q", "fork", "main")
	gitOut(t, dir, "config", "remote.pushDefault", "fork")
	base := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	tip := gittest.Head(t.Context(), t, dir)

	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, "", "--repos", dir)
	if got := gittest.Head(t.Context(), t, fork); got != tip {
		t.Errorf("fork at %s; want the pushed %s (stdout %q)", got, tip, stdout.String())
	}
	if got := gittest.Head(t.Context(), t, bare); got != base {
		t.Errorf("origin moved to %s; the push belongs to fork", got)
	}

	gitOut(t, dir, "remote", "rename", "fork", "up")
	gitOut(t, dir, "remote", "remove", "origin")
	gitOut(t, dir, "config", "branch.main.remote", "up")
	if !pinPublished(dir, tip, d) {
		t.Error("a pin on the submodule's remote up counted as unpublished")
	}
}

// --branch run from the branch's own worktree lands in the main checkout; only a bare main is refused.
func TestLandBranchFromLinkedWorktree(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt, tip := featWorktree(t, dir)
	d, _, _ := landDepsOut(t)
	out := runLandOK(t, d, wt, "--branch", "feat")
	if got := gittest.Head(t.Context(), t, dir); got != tip {
		t.Errorf("main checkout at %s; want feat's %s", got, tip)
	}
	if f := strings.Fields(lastNonEmptyLine(out)); len(f) != 5 || f[0] != dir || f[4] != "local" {
		t.Errorf("summary = %q; want the main checkout %s, local", lastNonEmptyLine(out), dir)
	}

	bare := t.TempDir()
	gitOut(t, bare, "clone", "-q", "--bare", dir, "b.git")
	bwt := filepath.Join(t.TempDir(), "bwt")
	gitOut(t, filepath.Join(bare, "b.git"), "worktree", "add", "-q", "-b", "feat2", bwt)
	d, _, stderr := landDepsOut(t)
	if code := runLandWith(t.Context(), bwt, []string{"--branch", "feat2"}, d); code != exitcode.InvalidUsage || !strings.Contains(stderr.String(), "is a worktree of a bare repository") {
		t.Errorf("bare main: code = %v stderr = %q; want 129 naming the bare repository", code, stderr.String())
	}
}

// A default branch with no upstream is gated and published when the remote does not have it yet;
// one the remote already has is skipped with the command that links them.
func TestLandFirstPush(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "base")
	gitOut(t, dir, "branch", "-m", "trunk")
	bare := t.TempDir()
	gitOut(t, bare, "init", "--bare", "-b", "trunk")
	gitOut(t, dir, "remote", "add", "origin", bare)
	tip := gittest.Head(t.Context(), t, dir)

	d, stdout, _ := landDepsOut(t)
	gated := 0
	d.gate = func(string, bool) (string, error) {
		gated++
		return "", nil
	}
	if out := runLandOK(t, d, "", "--dry-run", "--repos", dir); !strings.Contains(out, dir+": would push") || gated != 0 {
		t.Errorf("dry run = %q, gate ran %d times; want would push, ungated", out, gated)
	}
	stdout.Reset()
	if out := runLandOK(t, d, "", "--repos", dir); out != dir+": pushed "+tip+" (first push, upstream set)\n" || gated != 1 {
		t.Errorf("stdout = %q, gate ran %d times", out, gated)
	}
	if got := gittest.Head(t.Context(), t, bare); got != tip {
		t.Errorf("remote trunk at %s; want %s", got, tip)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "--abbrev-ref", "trunk@{u}")); got != "origin/trunk" {
		t.Errorf("upstream = %q; want origin/trunk", got)
	}

	gitOut(t, dir, "branch", "--unset-upstream")
	gittest.Write(t, dir, "more.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "more")
	stdout.Reset()
	code := runLandWith(t.Context(), "", []string{"--repos", dir}, d)
	want := dir + ": skipped (no upstream; origin has trunk: run git branch --set-upstream-to=origin/trunk)\n"
	if code != exitcode.Code(14) || stdout.String() != want {
		t.Errorf("existing remote branch: code = %v stdout = %q; want 14 and %q", code, stdout.String(), want)
	}
	if got := gittest.Head(t.Context(), t, bare); got != tip {
		t.Errorf("remote trunk moved to %s", got)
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

// unpublishedTrunk is a repo on trunk with a changelog, whose origin is an empty bare repository.
func unpublishedTrunk(t *testing.T) (dir, bare string) {
	t.Helper()
	dir, _ = gittest.RepoWithFile(t.Context(), t, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- thing\n", "base")
	gitOut(t, dir, "branch", "-m", "trunk")
	bare = t.TempDir()
	gitOut(t, bare, "init", "--bare", "-b", "trunk")
	gitOut(t, dir, "remote", "add", "origin", bare)
	return dir, bare
}

// --sha and release publish a default branch that has no upstream, as a bare land does.
func TestLandShaAndReleaseFirstPush(t *testing.T) {
	t.Parallel()
	dir, bare := unpublishedTrunk(t)
	tip := gittest.Head(t.Context(), t, dir)
	d, _, _ := landDepsOut(t)
	if out := runLandOK(t, d, dir, "--sha", tip); out != dir+": pushed "+tip+" (first push, upstream set)\n" {
		t.Errorf("--sha stdout = %q", out)
	}
	if got := gittest.Head(t.Context(), t, bare); got != tip {
		t.Errorf("remote trunk at %s; want %s", got, tip)
	}

	// A GitHub rule against creating the branch is named before the gate; the push is never tried.
	dir, bare = unpublishedTrunk(t)
	gitOut(t, dir, "remote", "set-url", "origin", "git@github.com:acme/demo.git")
	gitOut(t, dir, "config", "url."+bare+".insteadOf", "git@github.com:acme/demo.git")
	d, stdout, _ := landDepsOut(t)
	d.gh = &fakeGH{rules: []string{"creation"}}
	d.gate = func(string, bool) (string, error) {
		t.Error("the gate ran for a branch that cannot be created")
		return "", nil
	}
	want := dir + ": skipped (no upstream; a ruleset on acme/demo blocks creating trunk)\n"
	if code := runLandWith(t.Context(), "", []string{"--repos", dir}, d); code != exitcode.Code(14) || stdout.String() != want {
		t.Errorf("blocked creation: code = %v stdout = %q; want 14 and %q", code, stdout.String(), want)
	}
	if out, _ := d.git.run(bare, "for-each-ref"); out != "" {
		t.Errorf("remote refs = %q; want none", out)
	}

	dir, bare = unpublishedTrunk(t)
	d, stdout, stderr := landDepsOut(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.1.0"}, d); code != exitcode.Success {
		t.Fatalf("release: code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	tip = gittest.Head(t.Context(), t, dir)
	if got := gittest.Head(t.Context(), t, bare); got != tip {
		t.Errorf("released trunk at %s; want %s", got, tip)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.1.0^{commit}")); got != tip {
		t.Errorf("remote tag v0.1.0 at %s; want %s", got, tip)
	}
}

// A pull_request rule has no PR route for a branch the remote lacks, so it is named before the gate.
func TestLandFirstPushPullRequestRuleSkips(t *testing.T) {
	t.Parallel()
	dir, bare := unpublishedTrunk(t)
	gitOut(t, dir, "remote", "set-url", "origin", "git@github.com:acme/demo.git")
	gitOut(t, dir, "config", "url."+bare+".insteadOf", "git@github.com:acme/demo.git")
	d, stdout, _ := landDepsOut(t)
	d.gh = &fakeGH{rules: []string{"pull_request"}}
	d.gate = func(string, bool) (string, error) {
		t.Error("the gate ran for a branch that cannot be first-pushed")
		return "", nil
	}
	want := dir + ": skipped (no upstream; a ruleset on acme/demo requires a pull request or checks for trunk, which cannot be first-pushed)\n"
	if code := runLandWith(t.Context(), "", []string{"--repos", dir}, d); code != exitcode.Code(14) || stdout.String() != want {
		t.Errorf("code = %v stdout = %q; want 14 and %q", code, stdout.String(), want)
	}
}

// A first-push release whose gate is red leaves its bump commit; the retry lands that commit and tags it.
func TestReleaseFirstPushRetryAfterRedGate(t *testing.T) {
	t.Parallel()
	dir, bare := unpublishedTrunk(t)
	d, _, _ := landDepsOut(t)
	d.gate = func(string, bool) (string, error) { return "red", errors.New("gate failed") }
	if code := runReleaseWith(t.Context(), dir, []string{"v0.1.0"}, d); code == exitcode.Success {
		t.Fatal("release with a red gate succeeded")
	}
	d, stdout, stderr := landDepsOut(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.1.0"}, d); code != exitcode.Success {
		t.Fatalf("retry: code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if n := strings.TrimSpace(gitOut(t, dir, "rev-list", "--count", "--grep=^chore(release): v0.1.0$", "HEAD")); n != "1" {
		t.Errorf("bump commits = %s; want 1", n)
	}
	tip := gittest.Head(t.Context(), t, dir)
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.1.0^{commit}")); got != tip {
		t.Errorf("remote tag at %s; want %s", got, tip)
	}
}
