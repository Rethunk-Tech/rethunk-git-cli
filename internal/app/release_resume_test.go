package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func releaseRepo(t *testing.T) (dir, bare string) {
	t.Helper()
	dir, bare = repoWithOrigin(t)
	gittest.Write(t, dir, "package.json", "{\n  \"version\": \"0.1.0\"\n}\n")
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo rel-bin\n")
	gittest.Commit(t.Context(), t, dir, "manifest")
	gitOut(t, dir, "push", "origin", "HEAD")
	return dir, bare
}

func TestReleaseRetryAfterFixCommitMakesNoSecondReleaseCommit(t *testing.T) {
	t.Parallel()
	dir, bare := releaseRepo(t)
	d, _, _ := releaseDeps(t)
	d.gate = func(string, bool) (string, error) { return "red", errors.New("exit 1") }
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.LandRed {
		t.Fatalf("first code = %v", code)
	}
	release := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	gittest.Write(t, dir, "fix.txt", "fix\n")
	gittest.Commit(t.Context(), t, dir, "fix the gate")

	d2, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2); code != exitcode.Success {
		t.Fatalf("retry code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "log", "--grep=^chore(release): v0.2.0$", "--format=%H")); got != release {
		t.Errorf("release commits = %q; want only %s", got, release)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.2.0^{commit}")); got != strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD")) {
		t.Errorf("tag not at landed HEAD: %s", got)
	}
}

func TestReleaseRerunPushesTagWhosePushFailed(t *testing.T) {
	t.Parallel()
	dir, bare := releaseRepo(t)
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("release code = %v stderr=%q", code, stderr)
	}
	head := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	gitOut(t, bare, "tag", "-d", "v0.2.0")

	d2, stdout, stderr2 := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2); code != exitcode.Success {
		t.Fatalf("rerun code = %v stdout=%q stderr=%q", code, stdout, stderr2)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD")); got != head {
		t.Errorf("rerun moved HEAD to %s", got)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.2.0^{commit}")); got != head {
		t.Errorf("remote tag at %s; want %s", got, head)
	}
}
