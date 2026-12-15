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

func TestReleaseResumesSquashedRelease(t *testing.T) {
	t.Parallel()
	dir, bare := releaseRepo(t)
	gittest.Write(t, dir, "CHANGELOG.md", "## [Unreleased]\n\n## [0.2.0] - 2026-12-14\n\n- Changes\n")
	gittest.Write(t, dir, "package.json", "{\n  \"version\": \"0.2.0\"\n}\n")
	gittest.Commit(t.Context(), t, dir, "land/20261214 (#83)")
	gitOut(t, dir, "push", "origin", "HEAD")
	head := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))

	d, stdout, stderr := releaseDeps(t)
	gh := &fakeGH{}
	d.gh = gh
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD")); got != head {
		t.Errorf("HEAD = %s; want %s", got, head)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.2.0^{commit}")); got != head {
		t.Errorf("tag = %s; want %s", got, head)
	}
	if len(gh.prSlugs) != 0 {
		t.Errorf("opened PR: %v", gh.prSlugs)
	}
}

func TestReleasePRTitleWithEarlierCommits(t *testing.T) {
	t.Parallel()
	var got []string
	g := &ghCLI{runFn: func(_ string, args ...string) (string, error) {
		got = args
		return "https://github.com/acme/demo/pull/83\n", nil
	}}
	_, err := g.createPR("/src/r", "o/r", "land/x", "- chore(release): v0.2.0\n- chore(deps): update")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(got, "\x00"), "--title\x00chore(release): v0.2.0") {
		t.Errorf("argv = %#v; missing release title", got)
	}
}

func TestReleaseMovedTagAfterDependencyBumps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, msg string
		tagAtRelease    bool
		wantOK          bool
	}{
		{"deps subject", "x.txt", "chore(deps): bump x", false, true},
		{"manifest only", "go.sum", "update sums", false, true},
		{"other commit", "fix.txt", "fix: something", false, false},
		{"tag before release", "go.sum", "update sums", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, bare := releaseRepo(t)
			base := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
			d, _, _ := releaseDeps(t)
			d.gate = func(string, bool) (string, error) { return "red", errors.New("exit 1") }
			if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.LandRed {
				t.Fatalf("first code = %v", code)
			}
			gittest.Write(t, dir, tc.file, "1\n")
			gittest.Commit(t.Context(), t, dir, tc.msg)
			at := "HEAD"
			if tc.tagAtRelease {
				at = base
			}
			gitOut(t, dir, "tag", "v0.2.0", at)
			head := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))

			d2, stdout, stderr := releaseDeps(t)
			code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2)
			if !tc.wantOK {
				if code != exitcode.LandSkipped || !strings.Contains(stderr.String(), "exists locally") {
					t.Fatalf("code = %v stdout=%q stderr=%q; want refusal", code, stdout, stderr)
				}
				return
			}
			if code != exitcode.Success {
				t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
			}
			if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.2.0^{commit}")); got != head {
				t.Errorf("remote tag at %s; want %s", got, head)
			}
			if n := strings.Count(gitOut(t, dir, "log", "--grep=^chore(release): v0.2.0$", "--format=%H"), "\n"); n != 1 {
				t.Errorf("release commits = %d; want 1", n)
			}
		})
	}
}

func TestReleaseNoPushThenMovedTagThenPlainRelease(t *testing.T) {
	t.Parallel()
	dir, bare := releaseRepo(t)
	d, _, _ := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0", "--no-push"}, d); code != exitcode.Success {
		t.Fatalf("--no-push code = %v", code)
	}
	gittest.Write(t, dir, "go.sum", "1\n")
	gittest.Commit(t.Context(), t, dir, "chore(deps): bump x")
	head := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	gitOut(t, dir, "tag", "-f", "v0.2.0", head)
	tagObj := strings.TrimSpace(gitOut(t, dir, "rev-parse", "refs/tags/v0.2.0"))

	d2, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2); code != exitcode.Success {
		t.Fatalf("plain code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "refs/tags/v0.2.0")); got != tagObj {
		t.Errorf("local tag object %s; want %s", got, tagObj)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "refs/tags/v0.2.0")); got != tagObj {
		t.Errorf("remote tag object %s; want %s", got, tagObj)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "HEAD")); got != head {
		t.Errorf("remote HEAD %s; want %s", got, head)
	}
	if n := strings.Count(gitOut(t, dir, "log", "--grep=^chore(release): v0.2.0$", "--format=%H"), "\n"); n != 1 {
		t.Errorf("release commits = %d; want 1", n)
	}
}
