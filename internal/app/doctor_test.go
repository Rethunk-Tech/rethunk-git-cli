package app

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/prereq"
)

func TestRun_DoctorHelpAndUsage(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	for _, arg := range []string{"--help", "-h"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runApp(t, "-C", cwd, "doctor", arg)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			qt.Assert(t, qt.Equals(stdout, doctorHelp))
			qt.Assert(t, qt.Equals(stderr, ""))
		})
	}

	stdout, stderr, code := runApp(t, "-C", cwd, "doctor", "extra")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.Equals(stdout, ""))
	wantUsage := "rgit: doctor: unrecognized argument \"extra\"\n" + usageHint(doctorHelp)
	qt.Assert(t, qt.Equals(stderr, wantUsage))
}

// TestRun_DoctorJSON pins that --json emits one object whose checks are the
// same rows --porcelain prints, including every check runEnvironmentChecks
// contributes, and that the two output modes refuse to combine.
func TestRun_DoctorJSON(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	stdout, stderr, code := runApp(t, "-C", cwd, "doctor", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "Environment:")))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "Grammars compiled in")))

	var top map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
	qt.Assert(t, qt.DeepEquals(mapKeys(top), []string{"checks", "schema"}))
	qt.Assert(t, qt.Equals(strings.TrimSpace(string(top["schema"])), "1"))
	qt.Assert(t, qt.StringContains(stdout, "{\n  \"schema\": 1"))

	var checks []map[string]string
	qt.Assert(t, qt.IsNil(json.Unmarshal(top["checks"], &checks)))

	porcelain, _, pcode := runApp(t, "-C", cwd, "doctor", "--porcelain")
	qt.Assert(t, qt.Equals(pcode, exitcode.Success))
	assertPorcelainRows(t, porcelain, checks, "kind", "name", "status", "detail")

	envChecks, _ := runEnvironmentChecks(t.Context())
	for _, want := range envChecks {
		status := "ok"
		if !want.OK {
			status = "MISSING"
		}
		found := false
		for _, got := range checks {
			if got["kind"] == "env" && got["name"] == want.Name {
				qt.Assert(t, qt.Equals(got["status"], status))
				qt.Assert(t, qt.Equals(got["detail"], want.Detail))
				found = true
			}
		}
		qt.Assert(t, qt.IsTrue(found), qt.Commentf("missing env check %q", want.Name))
	}

	for _, args := range [][]string{
		{"-C", cwd, "doctor", "--json", "--porcelain"},
		{"-C", cwd, "doctor", "--porcelain", "--json"},
	} {
		_, stderr, code = runApp(t, args...)
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
		qt.Assert(t, qt.StringContains(stderr, "--porcelain and --json are mutually exclusive"))
	}
}

// assertPorcelainRows checks that each porcelain line carries cols, in order,
// as the values of the matching JSON row, and that each row has exactly those keys.
func assertPorcelainRows(t *testing.T, porcelain string, rows []map[string]string, cols ...string) {
	t.Helper()
	lines := strings.Split(strings.TrimRight(porcelain, "\n"), "\n")
	qt.Assert(t, qt.Equals(len(rows), len(lines)))
	want := slices.Sorted(slices.Values(cols))
	for i, line := range lines {
		fields := strings.Split(line, "\t")
		qt.Assert(t, qt.Equals(len(fields), len(cols)))
		qt.Assert(t, qt.DeepEquals(mapKeys(rows[i]), want))
		for j, col := range cols {
			qt.Assert(t, qt.Equals(rows[i][col], fields[j]))
		}
	}
}

func mapKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// TestRunEnvironmentChecksNamesLandTools pins that doctor reports the tools rgit land shells out to.
func TestRunEnvironmentChecksNamesLandTools(t *testing.T) {
	t.Parallel()
	checks, _ := runEnvironmentChecks(t.Context())
	var names []string
	for _, c := range checks {
		names = append(names, c.Name)
	}
	for _, want := range []string{"gate", "gh"} {
		if !slices.Contains(names, want) {
			t.Errorf("checks %v lack %q", names, want)
		}
	}
}

// TestWithGHAuth pins that doctor says whether gh holds a login, without changing the check's OK.
func TestWithGHAuth(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, bin, want string
	}{
		{"logged in", "true", "(authenticated)"},
		{"logged out", "false", "(not authenticated"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// A shim written here can hit ETXTBSY when a parallel test forks while its fd is open.
			gh, err := exec.LookPath(c.bin)
			if err != nil {
				t.Skipf("no %s on PATH", c.bin)
			}
			got := withGHAuth(t.Context(), prereq.Check{Name: "gh", OK: true, Detail: gh})
			if !got.OK || !strings.Contains(got.Detail, c.want) {
				t.Errorf("check = %+v; want OK with %q", got, c.want)
			}
		})
	}
}

// A lefthook.yml whose hooks git will not run says so, from git's own hooks folder.
func TestRun_DoctorHooks(t *testing.T) {
	bin := t.TempDir()
	lefthook := filepath.Join(bin, "lefthook")
	qt.Assert(t, qt.IsNil(os.WriteFile(lefthook, []byte("#!/bin/sh\n"), 0o700)))
	gitBin, err := exec.LookPath("git")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsNil(os.Symlink(gitBin, filepath.Join(bin, "git"))))
	t.Setenv("PATH", bin)

	dir, _ := gittest.New(t.Context(), t)
	row := func(at string) string {
		out, _, code := runApp(t, "-C", at, "doctor", "--porcelain")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		for line := range strings.Lines(out) {
			if strings.HasPrefix(line, "env\tgit hooks\t") {
				return strings.TrimSuffix(line, "\n")
			}
		}
		return ""
	}
	install := func(hooks, name string) {
		qt.Assert(t, qt.IsNil(os.MkdirAll(hooks, 0o750)))
		qt.Assert(t, qt.IsNil(os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\nlefthook run "+name+"\n"), 0o700)))
	}

	qt.Assert(t, qt.Equals(row(dir), ""))

	gittest.Write(t, dir, "lefthook.yml", "min_version: 2.0.0\npre-commit:\n  jobs: []\npre-push:\n  jobs: []\n")
	install(filepath.Join(dir, ".git", "hooks"), "pre-commit")
	got := row(dir)
	qt.Assert(t, qt.StringContains(got, "MISSING\tpre-push not installed -- run `lefthook install` in "))

	install(filepath.Join(dir, ".git", "hooks"), "pre-push")
	qt.Assert(t, qt.StringContains(row(dir), "\tok\tpre-commit, pre-push"))

	// A linked worktree runs the common folder's hooks.
	gittest.Git(t.Context(), t, dir, "add", "lefthook.yml")
	gittest.Commit(t.Context(), t, dir, "hooks")
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Git(t.Context(), t, dir, "worktree", "add", wt)
	qt.Assert(t, qt.StringContains(row(wt), "\tok\t"))

	gittest.Git(t.Context(), t, dir, "config", "core.hooksPath", "githooks")
	qt.Assert(t, qt.StringContains(row(dir), "MISSING\tpre-commit, pre-push not installed"))
	qt.Assert(t, qt.StringContains(row(dir), "core.hooksPath"))
	install(filepath.Join(dir, "githooks"), "pre-commit")
	install(filepath.Join(dir, "githooks"), "pre-push")
	qt.Assert(t, qt.StringContains(row(dir), "\tok\t"))

	qt.Assert(t, qt.IsNil(os.Remove(lefthook)))
	qt.Assert(t, qt.StringContains(row(dir), "MISSING\tlefthook not on PATH"))
}
