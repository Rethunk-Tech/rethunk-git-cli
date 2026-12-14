package app

import (
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func TestReleaseDryRunPrintsSitesAndWritesNothing(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "package.json", "{\n  \"version\": \"1.2.3\"\n}\n")
	gittest.Write(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- thing\n")
	gittest.Commit(t.Context(), t, dir, "add manifests")
	gitOut(t, dir, "push", "origin", "HEAD")
	head := gittest.Head(t.Context(), t, dir)

	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0", "--dry-run"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, want := range []string{"would bump package.json version", "-  \"version\": \"1.2.3\"", "+  \"version\": \"1.3.0\"", "would land chore(release): v1.3.0", "would tag v1.3.0"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout missing %q: %q", want, stdout)
		}
	}
	if got := gittest.Head(t.Context(), t, dir); got != head {
		t.Errorf("HEAD moved to %s", got)
	}
	if got := gitOut(t, dir, "status", "--porcelain"); got != "" {
		t.Errorf("worktree dirty: %q", got)
	}
	if got := gitOut(t, bare, "tag", "-l"); strings.TrimSpace(got) != "" {
		t.Errorf("tags on remote: %q", got)
	}
}

func TestReleaseDryRunSkipsGitlinksAndPlaceholderVersion(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "package.json", "{\n  \"version\": \"1.2.3\"\n}\n")
	gittest.Write(t, dir, "cmd/root.go", "package cmd\n\nvar Version = \"dev\"\n")
	gittest.Write(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- thing\n")
	gitOut(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+gittest.Head(t.Context(), t, dir)+",submodules/sub")
	gittest.Commit(t.Context(), t, dir, "add sites and gitlink")
	gitOut(t, dir, "push", "origin", "HEAD")

	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0", "--dry-run"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout.String(), "cmd/root.go") {
		t.Errorf("placeholder var Version reported: %q", stdout)
	}
}
