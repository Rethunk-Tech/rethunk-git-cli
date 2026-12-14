package app

import (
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
	if code := commitReleaseBump(t.Context(), dir, "v0.2.0", "0", "0.2.0", d); code != exitcode.Success {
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
