package app

import (
	"strings"
	"sync"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// countVerbs counts git spawns by verb and by whole command line.
type countVerbs struct {
	gitRunner
	mu *sync.Mutex
	n  map[string]int
}

func newCountVerbs(inner gitRunner) countVerbs {
	return countVerbs{gitRunner: inner, mu: &sync.Mutex{}, n: map[string]int{}}
}

func (c countVerbs) run(dir string, args ...string) (string, error) {
	c.mu.Lock()
	c.n[strings.Join(args, " ")]++
	c.n[args[0]]++
	c.n[""]++
	c.mu.Unlock()
	return c.gitRunner.run(dir, args...)
}

// A direct land asks git once for each fact that cannot change under it, and snapshots the
// tree once before the gate and once after.
func TestLandAsksGitOncePerRepoFact(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, _, _ := landDepsOut(t)
	git := newCountVerbs(d.git)
	d.git = git
	runLandOK(t, d, dir)
	t.Logf("git spawns = %d", git.n[""])
	for cmd, want := range map[string]int{
		"rev-parse --show-toplevel":                     1,
		"symbolic-ref --quiet refs/remotes/origin/HEAD": 1,
		"config --get branch.main.remote":               1,
		"ls-files":                                      2,
		"rev-parse HEAD":                                2,
	} {
		if git.n[cmd] != want {
			t.Errorf("%q ran %d times; want %d", cmd, git.n[cmd], want)
		}
	}
}

// A dry run reads cached refs without fetching and prints repos in run order.
func TestLandDryRunDoesNotFetch(t *testing.T) {
	t.Parallel()
	app, lib := pinnedPair(t)
	d, stdout, _ := landDepsOut(t)
	d.jobs = 2
	git := newCountVerbs(d.git)
	d.git = git
	runLandOK(t, d, "", "--dry-run", "--repos", app, lib)
	if git.n["fetch"] != 0 {
		t.Errorf("dry run fetched %d times", git.n["fetch"])
	}
	out := stdout.String()
	if li, ai := strings.Index(out, "1. "+lib+": would push"), strings.Index(out, "2. "+app+": would push"); li != 0 || ai < 0 {
		t.Errorf("stdout = %q; want lib first, then app", out)
	}
}

// A dry run answers ahead and behind from one rev-list --left-right --count.
func TestLandDryRunOneRevList(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, _, _ := landDepsOut(t)
	git := newCountVerbs(d.git)
	d.git = git
	runLandOK(t, d, "", "--dry-run", "--repos", dir)
	if git.n["rev-list"] != 1 {
		t.Errorf("rev-list ran %d times; want 1", git.n["rev-list"])
	}
}

// A pin on no remote tag must cost one containment query, however many tags the remote lists.
func TestPinPublishedAsksOnceForAllTags(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	for _, tag := range []string{"v1", "v2", "v3"} {
		gitOut(t, dir, "push", "origin", "HEAD:refs/tags/"+tag)
	}
	gitOut(t, dir, "tag", "-a", "-m", "annotated", "v4")
	gitOut(t, dir, "push", "origin", "v4")
	gittest.Write(t, dir, "pin.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "pin")
	pin := gittest.Head(t.Context(), t, dir)
	d := testLandDeps(t)
	git := newCountVerbs(d.git)
	d.git = git
	if pinPublished(dir, pin, d) {
		t.Fatal("a pin on no remote ref counted as published")
	}
	if spawns := git.n["rev-list"] + git.n["merge-base"]; spawns != 1 {
		t.Errorf("containment spawns = %d; want 1", spawns)
	}
	gitOut(t, dir, "push", "origin", "HEAD:refs/tags/v5")
	if !pinPublished(dir, pin, d) {
		t.Error("a pin on a remote tag counted as unpublished")
	}
}

// A --branch land reads the default branch's remote once, cleanup included.
func TestLandBranchReadsRemoteOnce(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	featWorktree(t, dir)
	gittest.Write(t, dir, "base.txt", "base\ndirty\n")
	d, _, _ := landDepsOut(t)
	git := newCountVerbs(d.git)
	d.git = git
	runLandOK(t, d, dir, "--branch", "feat", "--push")
	for _, key := range []string{"branch.main.remote", "remote.pushDefault"} {
		if n := git.n["config --get "+key]; n != 1 {
			t.Errorf("%s was read %d times; want 1", key, n)
		}
	}
}

// A default branch found by asking the remote is asked for once per land, and so is the push remote.
func TestLandDiscoversDefaultBranchOnce(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "base")
	gitOut(t, dir, "branch", "-m", "trunk")
	bare := t.TempDir()
	gitOut(t, bare, "init", "--bare", "-b", "trunk")
	gitOut(t, dir, "remote", "add", "origin", bare)
	d, _, _ := landDepsOut(t)
	git := newCountVerbs(d.git)
	d.git = git
	runLandOK(t, d, "", "--repos", dir)
	if n := git.n["ls-remote --symref origin HEAD"]; n != 1 {
		t.Errorf("the remote's HEAD was asked for %d times; want 1", n)
	}

	d.known = resolveKnown(dir, d)
	before := git.n["config --get remote.pushDefault"]
	for range 2 {
		if got := pushRemote(dir, "trunk", d); got != "origin" {
			t.Errorf("pushRemote = %q; want origin", got)
		}
	}
	if n := git.n["config --get remote.pushDefault"] - before; n != 1 {
		t.Errorf("remote.pushDefault was read %d times; want 1", n)
	}
}
