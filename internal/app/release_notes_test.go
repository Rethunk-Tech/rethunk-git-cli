package app

import (
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

func TestReleaseTagCarriesChangelogSection(t *testing.T) {
	t.Parallel()
	dir, bare := releaseRepo(t)
	gittest.Write(t, dir, "CHANGELOG.md", "# Changelog\n\n## [unreleased]\n\n### Added\n\n- a thing\n\n## [0.1.0] - 2026-01-01\n\n- old\n")
	gittest.Commit(t.Context(), t, dir, "changelog")
	gitOut(t, dir, "push", "origin", "HEAD")

	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	body := gitOut(t, bare, "tag", "-l", "--format=%(contents:body)", "v0.2.0")
	if !strings.Contains(body, "### Added") || !strings.Contains(body, "- a thing") || strings.Contains(body, "old") {
		t.Errorf("tag body = %q", body)
	}
}

func TestReleaseRefusesEmptyOrMissingUnreleased(t *testing.T) {
	t.Parallel()
	for name, cl := range map[string]string{
		"empty":       "# Changelog\n\n## [Unreleased]\n\n### Added\n\n## [0.1.0] - 2026-01-01\n\n- old\n",
		"no brackets": "# Changelog\n\n## Unreleased\n\n- thing\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, _ := releaseRepo(t)
			gittest.Write(t, dir, "CHANGELOG.md", cl)
			gittest.Commit(t.Context(), t, dir, "changelog")
			gitOut(t, dir, "push", "origin", "HEAD")
			before := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
			for _, args := range [][]string{{"v0.2.0"}, {"v0.2.0", "--dry-run"}} {
				d, _, stderr := releaseDeps(t)
				if code := runReleaseWith(t.Context(), dir, args, d); code != exitcode.LandSkipped {
					t.Fatalf("%v: code = %v stderr=%q", args, code, stderr)
				}
				if !strings.Contains(stderr.String(), "no ## [Unreleased] entries to release") {
					t.Errorf("stderr = %q", stderr)
				}
			}
			if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD")); got != before || gitOut(t, dir, "status", "--porcelain") != "" {
				t.Errorf("refusal changed the repo")
			}
		})
	}
}

func TestReleaseAcceptsMajorMinorVersion(t *testing.T) {
	t.Parallel()
	dir, bare := releaseRepo(t)
	gittest.Write(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- a thing\n")
	gittest.Commit(t.Context(), t, dir, "changelog")
	gitOut(t, dir, "push", "origin", "HEAD")

	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v1.38"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if body := gitOut(t, bare, "tag", "-l", "--format=%(contents:body)", "v1.38"); !strings.Contains(body, "- a thing") {
		t.Errorf("tag body = %q", body)
	}
	if got, _ := util.ReadFileInRoot(dir, "package.json"); !strings.Contains(string(got), `"version": "1.38"`) {
		t.Errorf("package.json = %q", got)
	}
}
