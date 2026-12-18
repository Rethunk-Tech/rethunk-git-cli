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

func TestReleaseHookResumeRefusesDirtyTracked(t *testing.T) {
	t.Parallel()
	dir, _ := hookRepo(t, `test -f marker || { touch marker; exit 1; }; echo ran > hook.out`)
	gittest.Write(t, dir, ".git/info/exclude", "marker\nhook.out\n")
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.LandRed {
		t.Fatalf("first code = %v stderr=%q", code, stderr)
	}
	want := "{\n  \"version\": \"9.9.9\"\n}\n"
	gittest.Write(t, dir, "package.json", want)
	d2, _, stderr2 := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2); code != exitcode.LandSkipped {
		t.Fatalf("resume code = %v stderr=%q; want LandSkipped", code, stderr2)
	}
	if !strings.Contains(stderr2.String(), "refused") {
		t.Errorf("stderr = %q", stderr2)
	}
	got, err := os.ReadFile(filepath.Join(dir, "package.json")) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("package.json changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "hook.out")); err == nil {
		t.Error("hook ran on dirty resume")
	}
}

func TestReleaseHookResumeRefusesRemoteTagAtOtherCommit(t *testing.T) {
	t.Parallel()
	dir, bare := hookRepo(t, `test -f marker || { touch marker; exit 1; }; echo ran > hook.out`)
	gittest.Write(t, dir, ".git/info/exclude", "marker\nhook.out\n")
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.LandRed {
		t.Fatalf("first code = %v stderr=%q", code, stderr)
	}
	other := strings.TrimSpace(gitOut(t, bare, "rev-parse", "HEAD~1"))
	gitOut(t, bare, "update-ref", "refs/tags/v0.2.0", other)
	d2, _, stderr2 := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2); code != exitcode.LandSkipped {
		t.Fatalf("resume code = %v stderr=%q; want LandSkipped", code, stderr2)
	}
	if _, err := os.Stat(filepath.Join(dir, "hook.out")); err == nil {
		t.Error("hook ran with remote tag at another commit")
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

// componentRepo has a root package.json (0.1.0) and cli/ with its own package.json and
// CHANGELOG.md, released as the "cli" component with tag prefix cli-.
func componentRepo(t *testing.T) (dir, bare string) {
	t.Helper()
	dir, bare = releaseRepo(t)
	gittest.Write(t, dir, "cli/package.json", "{\n  \"version\": \"0.1.0\"\n}\n")
	gittest.Write(t, dir, "cli/CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- a cli change\n")
	gittest.Write(t, dir, ".rgit.toml", "[release]\nhook = [\"true\"]\n\n[release.cli]\ntag-prefix = \"cli-\"\npaths = [\"cli\"]\nhook = [\"echo $RGIT_RELEASE_TAG $RGIT_RELEASE_VERSION > hook.out\"]\n")
	gittest.Commit(t.Context(), t, dir, "cli component")
	gitOut(t, dir, "push", "origin", "HEAD")
	return dir, bare
}

func TestReleaseComponentTagsWithPrefixAndBumpsOnlyItsPaths(t *testing.T) {
	t.Parallel()
	dir, bare := componentRepo(t)
	gittest.Write(t, dir, ".git/info/exclude", "hook.out\n")
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"cli", "v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	sha := strings.TrimSpace(gitOut(t, bare, "rev-parse", "cli-v0.2.0^{commit}"))
	if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--format=%s", sha)); got != "chore(release): cli-v0.2.0" {
		t.Errorf("release subject = %q", got)
	}
	if got := gitOut(t, bare, "show", sha+":cli/package.json"); !strings.Contains(got, `"0.2.0"`) {
		t.Errorf("cli/package.json = %q", got)
	}
	if got := gitOut(t, bare, "show", sha+":package.json"); !strings.Contains(got, `"0.1.0"`) {
		t.Errorf("root package.json was bumped: %q", got)
	}
	if got := gitOut(t, bare, "show", sha+":cli/CHANGELOG.md"); !strings.Contains(got, "## [0.2.0]") {
		t.Errorf("cli/CHANGELOG.md = %q", got)
	}
	if got := gitOut(t, bare, "tag", "-l", "v0.2.0"); strings.TrimSpace(got) != "" {
		t.Errorf("plain tag made: %q", got)
	}
	if got := gitOut(t, bare, "tag", "-l", "--format=%(contents)", "cli-v0.2.0"); !strings.Contains(got, "a cli change") {
		t.Errorf("tag message = %q", got)
	}
	out, err := os.ReadFile(filepath.Join(dir, "hook.out")) //nolint:gosec // a fixture path under t.TempDir
	if err != nil || strings.TrimSpace(string(out)) != "cli-v0.2.0 0.2.0" {
		t.Errorf("hook.out = %q (%v)", out, err)
	}
}

func TestReleaseUnknownComponentRefusedBeforeAnyChange(t *testing.T) {
	t.Parallel()
	dir, _ := componentRepo(t)
	before := gitOut(t, dir, "rev-parse", "HEAD")
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"nope", "v0.2.0"}, d); code != exitcode.InvalidUsage {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr.String(), `unknown component "nope"`) {
		t.Errorf("stderr = %q", stderr)
	}
	if gitOut(t, dir, "rev-parse", "HEAD") != before {
		t.Error("HEAD moved")
	}
}

func TestReleaseNoPushHoldsPushAndHooksThenResumes(t *testing.T) {
	t.Parallel()
	dir, bare := hookRepo(t, commitHook)
	remoteMain := gitOut(t, bare, "rev-parse", "main")
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0", "--no-push"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if want := "push held: rerun rgit release v0.2.0 to push v0.2.0 and run 1 hook(s)"; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr missing %q: %q", want, stderr)
	}
	if got := gitOut(t, bare, "rev-parse", "main"); got != remoteMain {
		t.Errorf("remote main moved")
	}
	if got := strings.TrimSpace(gitOut(t, bare, "tag", "-l")); got != "" {
		t.Errorf("remote tags = %q", got)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "log", "-1", "--format=%s", "v0.2.0^{commit}")); got != "chore(release): v0.2.0" {
		t.Errorf("local tag subject = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "hook.out")); err == nil {
		t.Errorf("hook ran under --no-push")
	}

	d2, stdout2, stderr2 := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d2); code != exitcode.Success {
		t.Fatalf("resume code = %v stdout=%q stderr=%q", code, stdout2, stderr2)
	}
	release := strings.TrimSpace(gitOut(t, dir, "rev-parse", "v0.2.0^{commit}"))
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.2.0^{commit}")); got != release {
		t.Errorf("remote tag at %s; want %s", got, release)
	}
	if got := gitOut(t, bare, "rev-parse", "main"); got != gitOut(t, dir, "rev-parse", "HEAD") {
		t.Errorf("hook commit not pushed")
	}
}

func TestReleaseNoPushEnvEqualsFlag(t *testing.T) {
	dir, bare := hookRepo(t, "true")
	t.Setenv("RGIT_RELEASE_NO_PUSH", "1")
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr.String(), "push held:") || strings.TrimSpace(gitOut(t, bare, "tag", "-l")) != "" {
		t.Errorf("env did not hold the push: stderr=%q", stderr)
	}
}
