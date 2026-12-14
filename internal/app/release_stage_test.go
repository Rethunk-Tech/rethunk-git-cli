package app

import (
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func TestReleaseCommitStagesOnlyBumpedPaths(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "package.json", "{\n  \"version\": \"0.1.0\"\n}\n")
	gittest.Commit(t.Context(), t, dir, "manifest")
	// A sibling edit that lands after the dirty check must stay out of the release commit.
	gittest.Write(t, dir, "base.txt", "sibling edit\n")

	d, _, stderr := releaseDeps(t)
	if code := commitReleaseBump(t.Context(), dir, "v0.2.0", "0", "0.2.0", d); code != exitcode.Success {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	files := strings.Fields(gitOut(t, dir, "show", "--name-only", "--format=", "HEAD"))
	if len(files) != 1 || files[0] != "package.json" {
		t.Errorf("release commit files = %v; want [package.json]", files)
	}
}
