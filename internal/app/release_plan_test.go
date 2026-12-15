package app

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// planRepoAt makes a repo with a go.mod, tagged and pushed at pushed, then tagged locally at local.
func planRepoAt(t *testing.T, gomod, pushed, local string) string {
	t.Helper()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "go.mod", gomod)
	gittest.Commit(t.Context(), t, dir, "mod")
	gitOut(t, dir, "push", "origin", "HEAD")
	if pushed != "" {
		gitOut(t, dir, "tag", pushed)
		gitOut(t, dir, "push", "origin", pushed)
	}
	if local != "" {
		gitOut(t, dir, "tag", local)
	}
	return dir
}

func TestReleasePlanOrdersAndFlagsLaggingPins(t *testing.T) {
	t.Parallel()
	lib := planRepoAt(t, "module example.com/org/lib/v2\n", "v1.0.0", "v1.1.0")
	mid := planRepoAt(t, "module example.com/org/mid\n\nrequire (\n\texample.com/org/lib/v2 v1.0.0\n)\n", "v0.1.0", "")
	app := planRepoAt(t, "module example.com/org/app\n\nrequire example.com/org/mid v0.1.0 // indirect\nrequire golang.org/x/text v0.3.0\n", "", "")

	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), "", []string{"plan", app, lib, mid}, d); code != exitcode.LandRed {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	for _, want := range []string{
		"level 0: " + filepath.Base(lib), "level 1: " + filepath.Base(mid), "level 2: " + filepath.Base(app),
		"tag " + filepath.Base(lib) + ": v1.1.0 local only",
		"tag " + filepath.Base(mid) + ": v0.1.0 pushed",
		"tag " + filepath.Base(app) + ": none",
		"lag " + filepath.Base(mid) + ": pinned v1.0.0 on " + filepath.Base(lib) + "; newest v1.1.0 (local only)",
		"push " + filepath.Base(lib) + " before " + filepath.Base(mid),
		"push " + filepath.Base(mid) + " before " + filepath.Base(app),
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout.String(), "lag "+filepath.Base(app)) {
		t.Errorf("current pin reported as lagging:\n%s", stdout)
	}
}

func TestReleasePlanReportsCycleAndCleanExit(t *testing.T) {
	t.Parallel()
	a := planRepoAt(t, "module example.com/org/a\n\nrequire example.com/org/b v0.1.0\n", "", "")
	b := planRepoAt(t, "module example.com/org/b\n\nrequire example.com/org/a v0.1.0\n", "", "")
	d, stdout, _ := releaseDeps(t)
	if code := runReleaseWith(t.Context(), "", []string{"plan", a, b}, d); code != exitcode.LandRed || !strings.Contains(stdout.String(), "cycle: ") {
		t.Errorf("cycle: code = %v stdout=%q", code, stdout)
	}
	c := planRepoAt(t, "module example.com/org/c\n", "v1.0.0", "")
	e := planRepoAt(t, "module example.com/org/e\n\nrequire example.com/org/c v1.0.0\n", "", "")
	d2, stdout2, _ := releaseDeps(t)
	if code := runReleaseWith(t.Context(), "", []string{"plan", e, c}, d2); code != exitcode.Success {
		t.Errorf("clean: code = %v stdout=%q", code, stdout2)
	}
}
