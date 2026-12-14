package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// hookRepo is releaseRepo with a committed .rgit.toml listing hooks.
func hookRepo(t *testing.T, hooks ...string) (dir, bare string) {
	t.Helper()
	dir, bare = releaseRepo(t)
	var q []string
	for _, h := range hooks {
		q = append(q, strconv.Quote(h))
	}
	gittest.Write(t, dir, ".rgit.toml", "[release]\nhook = ["+strings.Join(q, ", ")+"]\n")
	gittest.Commit(t.Context(), t, dir, "hooks")
	gitOut(t, dir, "push", "origin", "HEAD")
	return dir, bare
}

const commitHook = `echo "$RGIT_RELEASE_TAG $RGIT_RELEASE_VERSION $RGIT_RELEASE_SHA" > hook.out && git add hook.out && git -c user.name=t -c user.email=t@t commit -qm 'chore: hook'`

func TestReleaseHookSeesEnvAndItsCommitLands(t *testing.T) {
	t.Parallel()
	dir, bare := hookRepo(t, commitHook)
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	release := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.2.0^{commit}"))
	if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--format=%s", release)); got != "chore(release): v0.2.0" {
		t.Errorf("tag subject = %q", got)
	}
	want := "v0.2.0 0.2.0 " + release
	if got := strings.TrimSpace(gitOut(t, bare, "show", "main:hook.out")); got != want {
		t.Errorf("hook.out on remote = %q; want %q", got, want)
	}
	if got := gitOut(t, bare, "rev-parse", "main"); got != gitOut(t, dir, "rev-parse", "HEAD") {
		t.Errorf("hook commit not pushed")
	}
}

func TestReleaseHookWithoutCommitMakesNoSecondLand(t *testing.T) {
	t.Parallel()
	dir, bare := hookRepo(t, "true")
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got, tagged := gitOut(t, bare, "rev-parse", "main"), gitOut(t, bare, "rev-parse", "v0.2.0^{commit}"); got != tagged {
		t.Errorf("main %s != tag commit %s", got, tagged)
	}
}

func TestReleaseHookFailureStopsAndLeavesTag(t *testing.T) {
	t.Parallel()
	dir, bare := hookRepo(t, "exit 3", "touch second")
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.LandRed {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr.String(), "hook 1 failed (exit 3); rerun rgit release v0.2.0 to resume") {
		t.Errorf("stderr = %q", stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "second")); err == nil {
		t.Error("second hook ran after the first failed")
	}
	gitOut(t, bare, "rev-parse", "v0.2.0")
}

func TestReleaseDryRunListsHooksAndRunsNone(t *testing.T) {
	t.Parallel()
	dir, _ := hookRepo(t, "touch ran")
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0", "--dry-run"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	for _, w := range []string{"would run hook 1/1: touch ran", "would land any commits the hooks make"} {
		if !strings.Contains(stdout.String(), w) {
			t.Errorf("stdout lacks %q: %q", w, stdout)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("dry run ran a hook")
	}
}

func TestReleaseBadHookConfigRefusedBeforeAnyChange(t *testing.T) {
	t.Parallel()
	dir, _ := releaseRepo(t)
	gittest.Write(t, dir, ".rgit.toml", "[release]\nhooks = ['true']\n")
	gittest.Commit(t.Context(), t, dir, "bad config")
	before := gitOut(t, dir, "rev-parse", "HEAD")
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.InvalidUsage {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr.String(), "hooks") {
		t.Errorf("stderr does not name the key: %q", stderr)
	}
	if gitOut(t, dir, "rev-parse", "HEAD") != before {
		t.Error("HEAD moved")
	}
}

func TestReleaseHookFailureThenResumeRunsHooksOnly(t *testing.T) {
	t.Parallel()
	dir, bare := hookRepo(t, `test -f marker || { touch marker; exit 1; }`)
	// marker is untracked in the repo root, so keep the tree clean for land.
	gittest.Write(t, dir, ".git/info/exclude", "marker\n")
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.LandRed {
		t.Fatalf("first code = %v stderr=%q", code, stderr)
	}
	release := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.2.0^{commit}"))
	d2, stdout, stderr2 := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2); code != exitcode.Success {
		t.Fatalf("resume code = %v stdout=%q stderr=%q", code, stdout, stderr2)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "log", "--grep=^chore(release): v0.2.0$", "--format=%H")); got != release {
		t.Errorf("release commits = %q; want only %s", got, release)
	}
}

func TestReleasePushedCommitWithoutTagIsTaggedThenHooksRun(t *testing.T) {
	t.Parallel()
	dir, bare := hookRepo(t, "touch ran && echo $RGIT_RELEASE_SHA > ran")
	gittest.Write(t, dir, ".git/info/exclude", "ran\n")
	gittest.Write(t, dir, "package.json", "{\n  \"version\": \"0.2.0\"\n}\n")
	gittest.Commit(t.Context(), t, dir, "chore(release): v0.2.0")
	gitOut(t, dir, "push", "origin", "HEAD")
	head := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.2.0^{commit}")); got != head {
		t.Errorf("tag at %s; want %s", got, head)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "ran")); err != nil || strings.TrimSpace(string(b)) != head { //nolint:gosec // test fixture path
		t.Errorf("hook did not run with the tagged sha: %q %v", b, err)
	}
}

func TestReleaseExistingTagWithoutHooksStillRefused(t *testing.T) {
	t.Parallel()
	dir, _ := releaseRepo(t)
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("release code = %v stderr=%q", code, stderr)
	}
	d2, _, stderr2 := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2); code != exitcode.LandSkipped {
		t.Fatalf("rerun code = %v stderr=%q", code, stderr2)
	}
}
