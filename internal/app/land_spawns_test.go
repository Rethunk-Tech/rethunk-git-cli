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
