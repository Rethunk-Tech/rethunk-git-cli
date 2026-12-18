package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func TestFleetLagChecks(t *testing.T) {
	root := t.TempDir()
	clone := filepath.Join(root, "Org", "demo")
	if err := os.MkdirAll(clone, 0o750); err != nil {
		t.Fatal(err)
	}
	gitOut(t, clone, "init", "-q")
	gittest.Write(t, clone, "a", "1\n")
	gittest.Commit(t.Context(), t, clone, "init")
	gitOut(t, clone, "tag", "v0.28.0")
	gitOut(t, clone, "tag", "v0.29.0")

	bin := t.TempDir()
	script := "#!/bin/sh\necho 'demo-tool v0.28.0 (abc)'\n"
	if err := os.WriteFile(filepath.Join(bin, "demo-tool"), []byte(script), 0o700); err != nil { //nolint:gosec // test script must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	tools := []fleetTool{
		{"demo-tool", "Org", "demo", "reinstall %s"},
		{"demo-tool", "Org", "no-clone", ""},
		{"no-such-tool", "Org", "demo", ""},
	}
	got := fleetLagChecks(t.Context(), root, tools)
	want := "v0.28.0 installed, clone at v0.29.0: reinstall with reinstall " + clone
	if len(got) != 1 || !got[0].OK || got[0].Detail != want {
		t.Fatalf("checks = %+v; want one OK check with %q", got, want)
	}

	gitOut(t, clone, "tag", "-d", "v0.29.0")
	if got := fleetLagChecks(t.Context(), root, tools[:1]); len(got) != 0 {
		t.Errorf("current tool warned: %+v", got)
	}
}

func TestDoctorFleetLagChecksOrder(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	tools := []fleetTool{
		{"tool-b", "Org", "b", ""},
		{"tool-a", "Org", "a", ""},
		{"tool-c", "Org", "c", ""},
	}
	for _, tool := range tools {
		clone := filepath.Join(root, tool.org, tool.repo)
		if err := os.MkdirAll(clone, 0o750); err != nil {
			t.Fatal(err)
		}
		gitOut(t, clone, "init", "-q")
		gittest.Write(t, clone, "a", "1\n")
		gittest.Commit(t.Context(), t, clone, "init")
		gitOut(t, clone, "tag", "v2.0.0")
		script := "#!/bin/sh\necho '" + tool.bin + " v1.0.0'\n"
		if err := os.WriteFile(filepath.Join(bin, tool.bin), []byte(script), 0o700); err != nil { //nolint:gosec // test script must be executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	got := fleetLagChecks(t.Context(), root, tools)
	if len(got) != 3 {
		t.Fatalf("checks = %+v; want 3", got)
	}
	for i, tool := range tools {
		if got[i].Name != tool.bin+" (lags clone)" {
			t.Errorf("checks[%d].Name = %q; want %s (lags clone)", i, got[i].Name, tool.bin)
		}
	}
}
