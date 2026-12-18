package app

import (
	"fmt"
	"os"
	"path/filepath"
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
	if code := commitReleaseBump(t.Context(), dir, "v0.2.0", "0", "0.2.0", nil, nil, nil, "origin", d); code != exitcode.Success {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	files := strings.Fields(gitOut(t, dir, "show", "--name-only", "--format=", "HEAD"))
	if len(files) != 1 || files[0] != "package.json" {
		t.Errorf("release commit files = %v; want [package.json]", files)
	}
}

func TestReleaseBumpsOnlyWebExtensionManifest(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ in, want string }{
		"webextension": {`{"manifest_version": 3, "version": "1.0.0"}`, `{"manifest_version": 3, "version": "1.1.0"}`},
		"thunderstore": {`{"name": "x", "version_number": "1.0.0"}`, `{"name": "x", "version_number": "1.1.0"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, _ := repoWithOrigin(t)
			gittest.Write(t, dir, "manifest.json", tc.in)
			gittest.Commit(t.Context(), t, dir, "m")
			d, _, _ := releaseDeps(t)
			if _, _, err := bumpVersionSites(t.Context(), dir, d, "1", "1.1.0"); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(dir, "manifest.json")) //nolint:gosec // test fixture path
			if err != nil || string(b) != tc.want {
				t.Errorf("manifest.json = %q, %v; want %q", b, err, tc.want)
			}
		})
	}
}

func TestReleaseBumpsDotnetAndThunderstoreSites(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	files := map[string][2]string{
		"a/My App.csproj":         {"<Version>1.0.0</Version><VersionPrefix>1.0.0</VersionPrefix>", "<Version>1.2</Version><VersionPrefix>1.0.0</VersionPrefix>"},
		"Directory.Build.props":   {"<Version>1.0.0</Version>\n", "<Version>1.2</Version>\n"},
		"obj/x.csproj":            {"<Version>1.0.0</Version>", "<Version>1.0.0</Version>"},
		"ts/manifest.json":        {"{\"version_number\": \"1.0.0\"}\n", "{\"version_number\": \"1.2.0\"}\n"},
		"vendor/ts/manifest.json": {"{\"version_number\": \"1.0.0\"}", "{\"version_number\": \"1.0.0\"}"},
	}
	for f, c := range files {
		gittest.Write(t, dir, f, c[0])
	}
	gittest.Commit(t.Context(), t, dir, "sites")
	d, _, _ := releaseDeps(t)
	changed, paths, err := bumpVersionSites(t.Context(), dir, d, "1", "1.2")
	if err != nil || len(changed) != 3 || len(paths) != 3 {
		t.Fatalf("changed=%v paths=%v err=%v; want 3 sites", changed, paths, err)
	}
	for f, c := range files {
		b, err := os.ReadFile(filepath.Join(dir, f)) //nolint:gosec // test fixture path
		if err != nil || string(b) != c[1] {
			t.Errorf("%s = %q, %v; want %q", f, b, err, c[1])
		}
	}
}

func TestReleasePrepareJoinsCommitAndFailureRestores(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "package.json", "{\n  \"version\": \"0.1.0\"\n}\n")
	gittest.Write(t, dir, "info.txt", "0.1.0\n")
	gittest.Commit(t.Context(), t, dir, "manifest")
	gittest.Write(t, dir, "base.txt", "pre-existing dirty\n")
	gittest.Write(t, dir, "pre.txt", "pre-existing untracked\n")

	d, _, stderr := releaseDeps(t)
	bad := []string{`echo "$RGIT_RELEASE_VERSION" > info.txt; echo x > new.txt`, "exit 3"}
	if code := commitReleaseBump(t.Context(), dir, "v0.2.0", "0", "0.2.0", bad, nil, nil, "origin", d); code != exitcode.LandRed {
		t.Fatalf("failing prepare code = %v stderr=%q", code, stderr)
	}
	if st := gitOut(t, dir, "status", "--porcelain"); st != " M base.txt\n?? pre.txt\n" {
		t.Errorf("tree after failed prepare = %q", st)
	}

	ok := []string{`echo "$RGIT_RELEASE_VERSION" > info.txt; echo x > new.txt`}
	if code := commitReleaseBump(t.Context(), dir, "v0.2.0", "0", "0.2.0", ok, nil, nil, "origin", d); code != exitcode.Success {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	files := strings.Fields(gitOut(t, dir, "show", "--name-only", "--format=", "HEAD"))
	if strings.Join(files, " ") != "info.txt new.txt package.json" {
		t.Errorf("release commit files = %v", files)
	}
}

func TestReleasePrepareFailureRestoresSpacedAndQuotedPaths(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "package.json", "{\n  \"version\": \"0.1.0\"\n}\n")
	gittest.Write(t, dir, "a b.txt", "space\n")
	gittest.Write(t, dir, "é.txt", "accent\n")
	gittest.Commit(t.Context(), t, dir, "manifest")
	before := releaseWorktreeBytes(t, dir)

	d, _, stderr := releaseDeps(t)
	bad := []string{`printf changed > "a b.txt"; printf changed > "é.txt"`, "exit 3"}
	if code := commitReleaseBump(t.Context(), dir, "v0.2.0", "0", "0.2.0", bad, nil, nil, "origin", d); code != exitcode.LandRed {
		t.Fatalf("failing prepare code = %v stderr=%q", code, stderr)
	}
	after := releaseWorktreeBytes(t, dir)
	if after != before {
		t.Errorf("tree after failed prepare =\n%s\nwant\n%s", after, before)
	}
}

func releaseWorktreeBytes(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == ".git" || strings.HasPrefix(rel, ".git"+string(os.PathSeparator)) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			return nil
		}
		body, err := os.ReadFile(path) //nolint:gosec // test fixture walk
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s\n%s\n", filepath.ToSlash(rel), body)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestReleaseDryRunListsPrepare(t *testing.T) {
	t.Parallel()
	dir, _ := releaseRepo(t)
	gittest.Write(t, dir, ".rgit.toml", "[release]\nprepare = [\"touch ran\"]\n")
	gittest.Commit(t.Context(), t, dir, "cfg")
	gitOut(t, dir, "push", "origin", "HEAD")
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0", "--dry-run"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout.String(), "would run prepare 1/1: touch ran") {
		t.Errorf("stdout = %q", stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("dry run executed prepare")
	}
}

func TestReleaseExtraSites(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	files := map[string]string{
		"plugin.yaml":                "name: x\nversion: 0.1.0\n",
		"gemini-extension.json":      "{\n  \"name\": \"x\",\n  \"version\": \"0.1.0\"\n}\n",
		".claude-plugin/plugin.json": "{\"version\":\"0.1.0\",\"meta\":{\"version\":\"0.1.0\"}}\n",
		".codex-plugin/plugin.json":  "{\"version\":\"0.1.0\"}\n",
		"skills/manifest.json":       "{\"skills\":{\"version\":\"9\"},\"version\":\"0.1.0\"}\n",
	}
	for f, c := range files {
		gittest.Write(t, dir, f, c)
	}
	gittest.Commit(t.Context(), t, dir, "sites")
	sites := []releaseSite{
		{Path: "plugin.yaml", Pattern: `(?m)^version:\s*"?([^"\s]*)`},
		{Path: "gemini-extension.json", Key: "version"},
		{Path: ".*-plugin/plugin.json", Key: "version"},
		{Path: "skills/manifest.json", Key: "version"},
	}
	d, _, _ := releaseDeps(t)
	changed, paths, err := bumpScoped(t.Context(), dir, nil, sites, d, "0", "0.2.0")
	if err != nil || len(changed) != 5 || len(paths) != 5 {
		t.Fatalf("changed = %v paths = %v err = %v; want 5 sites", changed, paths, err)
	}
	for f, want := range map[string]string{
		"plugin.yaml":                "name: x\nversion: 0.2.0\n",
		".claude-plugin/plugin.json": "{\"version\":\"0.2.0\",\"meta\":{\"version\":\"0.1.0\"}}\n",
		"skills/manifest.json":       "{\"skills\":{\"version\":\"9\"},\"version\":\"0.2.0\"}\n",
	} {
		if b, _ := os.ReadFile(filepath.Join(dir, f)); string(b) != want { //nolint:gosec // test fixture path
			t.Errorf("%s = %q; want %q", f, b, want)
		}
	}
	if _, _, err := bumpScoped(t.Context(), dir, nil, []releaseSite{{Path: ".claude-plugin/plugin.json", Key: "meta.version"}}, d, "0", "0.3.0"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".claude-plugin/plugin.json")); !strings.Contains(string(b), `"meta":{"version":"0.3.0"}`) { //nolint:gosec // test fixture path
		t.Errorf("nested key not bumped: %q", b)
	}
}

func TestReleaseExtraSitesTwoKeysAndPatternsInOneFile(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "plugin.json", "{\"version\":\"0.1.0\",\"meta\":{\"version\":\"0.1.0\"}}\n")
	gittest.Write(t, dir, "plugin.txt", "name: x\nversion: 0.1.0\nbuild: 0.1.0\n")
	gittest.Commit(t.Context(), t, dir, "sites")
	d, _, _ := releaseDeps(t)
	changed, paths, err := bumpScoped(t.Context(), dir, nil, []releaseSite{
		{Path: "plugin.json", Key: "version"},
		{Path: "plugin.json", Key: "meta.version"},
	}, d, "0", "0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || len(paths) != 1 || paths[0] != "plugin.json" {
		t.Fatalf("json sites changed=%v paths=%v; want one plugin.json", changed, paths)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "plugin.json")); string(b) != "{\"version\":\"0.2.0\",\"meta\":{\"version\":\"0.2.0\"}}\n" { //nolint:gosec // test fixture path
		t.Errorf("plugin.json = %q", b)
	}
	changed, paths, err = bumpScoped(t.Context(), dir, nil, []releaseSite{
		{Path: "plugin.txt", Pattern: `(?m)^version:\s*"?([^"\s]*)`},
		{Path: "plugin.txt", Pattern: `(?m)^build:\s*"?([^"\s]*)`},
	}, d, "0", "0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || len(paths) != 1 || paths[0] != "plugin.txt" {
		t.Fatalf("pattern sites changed=%v paths=%v; want one plugin.txt", changed, paths)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "plugin.txt")); string(b) != "name: x\nversion: 0.2.0\nbuild: 0.2.0\n" { //nolint:gosec // test fixture path
		t.Errorf("plugin.txt = %q", b)
	}
}

func TestReleaseRefusesMissingSiteBeforeChanging(t *testing.T) {
	t.Parallel()
	dir, _ := releaseRepo(t)
	gittest.Write(t, dir, ".rgit.toml", "[release]\nsites = [{ path = \"skills/manifest.json\", key = \"version\" }]\n")
	gittest.Commit(t.Context(), t, dir, "config")
	head := gittest.Head(t.Context(), t, dir)
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.LandSkipped || !strings.Contains(stderr.String(), "no file matches") {
		t.Fatalf("code = %v stderr=%q; want refusal", code, stderr)
	}
	if got := gittest.Head(t.Context(), t, dir); got != head {
		t.Errorf("HEAD moved")
	}
}

func TestReleaseRefusesTruncatedJSONSiteBeforeChanging(t *testing.T) {
	t.Parallel()
	dir, _ := releaseRepo(t)
	trunc := `{"version":"0.1.0"`
	gittest.Write(t, dir, "skills/manifest.json", trunc)
	gittest.Write(t, dir, ".rgit.toml", "[release]\nsites = [{ path = \"skills/manifest.json\", key = \"version\" }]\n")
	gittest.Commit(t.Context(), t, dir, "config")
	head := gittest.Head(t.Context(), t, dir)
	d, _, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.2.0"}, d); code != exitcode.LandSkipped || !strings.Contains(stderr.String(), "is not valid JSON") {
		t.Fatalf("code = %v stderr=%q; want refusal", code, stderr)
	}
	if got := gittest.Head(t.Context(), t, dir); got != head {
		t.Errorf("HEAD moved")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "skills/manifest.json")); err != nil || string(b) != trunc { //nolint:gosec // test fixture path
		t.Errorf("site file changed: %q %v", b, err)
	}
}

func TestReleaseBumpJSONVersionSkipsNestedVersionBeforeRoot(t *testing.T) {
	t.Parallel()
	in := `{
  "dependencies": {
    "version": "keep-me"
  },
  "version": "0.1.0",
  "description": "version"
}
`
	got := bumpJSONVersion(in, "0.2.0")
	want := `{
  "dependencies": {
    "version": "keep-me"
  },
  "version": "0.2.0",
  "description": "version"
}
`
	if got != want {
		t.Errorf("bumpJSONVersion =\n%q\nwant\n%q", got, want)
	}
}
