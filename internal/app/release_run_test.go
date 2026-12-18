package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// fleetRepo is a pushed repo with a go.mod and a changelog entry so rgit release accepts it.
func fleetRepo(t *testing.T, gomod string) string {
	t.Helper()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "go.mod", gomod)
	gittest.Write(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- thing\n")
	gittest.Commit(t.Context(), t, dir, "mod")
	gitOut(t, dir, "push", "origin", "HEAD")
	return dir
}

func fleet(t *testing.T) (leaf, mid, top string) {
	leaf = fleetRepo(t, "module example.com/org/leaf\n")
	mid = fleetRepo(t, "module example.com/org/mid\n\nrequire example.com/org/leaf v0.0.0\n")
	top = fleetRepo(t, "module example.com/org/top\n\nrequire example.com/org/mid v0.0.0\n")
	return
}

// fakeRepoOps puts a repo-ops on PATH that appends its cwd and arguments to a log.
func fakeRepoOps(t *testing.T) string {
	t.Helper()
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	script := "#!/bin/sh\necho \"$(basename \"$PWD\") $*\" >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(bin, "repo-ops"), []byte(script), 0o755); err != nil { //nolint:gosec // test stub must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestReleaseRunSkipsWhenNewestTagIsRemoteOnly(t *testing.T) { //nolint:paralleltest // t.Setenv
	leaf := fleetRepo(t, "module example.com/org/leaf\n")
	fakeRepoOps(t)
	gitOut(t, leaf, "tag", "v0.0.1")
	gitOut(t, leaf, "push", "origin", "v0.0.1")
	gitOut(t, leaf, "tag", "-d", "v0.0.1")

	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), "", []string{"run", "--dry-run", leaf}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	out := stdout.String()
	if !strings.Contains(out, "skip "+filepath.Base(leaf)) {
		t.Errorf("stdout = %q, want skip of unchanged repo", out)
	}
	if strings.Contains(out, "release ") {
		t.Errorf("released despite remote-only tag: %q", out)
	}
}

func TestReleaseRunChainsLayersAndPushesLeafFirst(t *testing.T) { //nolint:paralleltest // t.Setenv
	leaf, mid, top := fleet(t)
	log := fakeRepoOps(t)
	b := func(p string) string { return filepath.Base(p) }

	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), "", []string{"run", "--dry-run", "--push", top, leaf, mid}, d); code != exitcode.Success {
		t.Fatalf("dry code = %v %q", code, stderr)
	}
	if got := gitOut(t, leaf, "tag", "--list"); got != "" {
		t.Errorf("dry run tagged: %q", got)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("dry run called repo-ops")
	}

	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), "", []string{"run", "--push", "--minor", b(leaf), top, leaf, mid}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	out := stdout.String()
	order := []string{
		"release " + b(leaf) + " v0.1.0 --no-push", "apply " + b(mid), "release " + b(mid) + " v0.0.1 --no-push",
		"apply " + b(top), "release " + b(top) + " v0.0.1 --no-push",
		"push " + b(leaf) + " v0.1.0", "push " + b(mid) + " v0.0.1", "push " + b(top) + " v0.0.1",
	}
	last := -1
	for _, w := range order {
		i := strings.Index(out, w)
		if i <= last {
			t.Fatalf("%q out of order or missing in:\n%s", w, out)
		}
		last = i
	}
	calls := readLog(t, log)
	if want := b(mid) + " apply --local-tags\n" + b(top) + " apply --local-tags\n"; string(calls) != want {
		t.Errorf("repo-ops calls = %q, want %q", calls, want)
	}
	if !strings.Contains(gitOut(t, leaf, "ls-remote", "--tags", "origin"), "v0.1.0") {
		t.Error("leaf tag not pushed")
	}
}

func TestReleaseRunStopsOnRedGateAndRefusesMajor(t *testing.T) { //nolint:paralleltest // t.Setenv
	leaf, mid, top := fleet(t)
	log := fakeRepoOps(t)
	d, stdout, stderr := releaseDeps(t)
	d.gate = func(dir string, _ bool) (string, error) {
		if filepath.Base(dir) == filepath.Base(mid) {
			return "red", errors.New("exit 1")
		}
		return "", nil
	}
	if code := runReleaseWith(t.Context(), "", []string{"run", "--push", leaf, mid, top}, d); code == exitcode.Success {
		t.Fatalf("red gate succeeded: %q", stdout)
	}
	if !strings.Contains(stderr.String(), "stopped at "+filepath.Base(mid)) {
		t.Errorf("stderr = %q", stderr)
	}
	if gitOut(t, leaf, "tag", "--list") == "" || gitOut(t, mid, "tag", "--list") != "" || gitOut(t, top, "tag", "--list") != "" {
		t.Error("expected only the leaf tagged")
	}
	if strings.Contains(gitOut(t, leaf, "ls-remote", "--tags", "origin"), "v0.0.1") {
		t.Error("pushed despite the failure")
	}
	if calls := readLog(t, log); strings.Contains(string(calls), filepath.Base(top)) {
		t.Errorf("applied beyond the failed layer: %q", calls)
	}
	d2, _, stderr2 := releaseDeps(t)
	if code := runReleaseWith(t.Context(), "", []string{"run", "--major", leaf}, d2); code != exitcode.InvalidUsage || !strings.Contains(stderr2.String(), "human") {
		t.Errorf("major: code = %v %q", code, stderr2)
	}
}

func readLog(t *testing.T, path string) []byte {
	t.Helper()
	b, _ := os.ReadFile(filepath.Clean(path))
	return b
}
