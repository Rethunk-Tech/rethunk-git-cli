package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRestoreLockfiles(t *testing.T) {
	ctx := t.Context()
	dir, _ := gittest.New(ctx, t)
	for _, p := range []string{"go.sum", "go.mod", "web/bun.lock", "web/pkg/package.json", "staged/yarn.lock"} {
		gittest.Write(t, dir, p, "old\n")
	}
	gittest.Commit(ctx, t, dir, "init")
	for _, p := range []string{"go.sum", "web/bun.lock", "web/pkg/package.json", "staged/yarn.lock"} {
		gittest.Write(t, dir, p, "new\n")
	}
	gittest.Git(ctx, t, dir, "add", "staged/yarn.lock")
	gittest.Write(t, dir, "staged/yarn.lock", "newer\n")
	gittest.Write(t, dir, "uv.lock", "untracked\n")

	out, errOut, code := runApp(t, "-C", dir, "restore-lockfiles")
	if code != exitcode.Success {
		t.Fatalf("code %d: %s", code, errOut)
	}
	// go.sum is churn; web/bun.lock has a changed manifest below it; the rest are staged or untracked.
	for p, want := range map[string]string{"go.sum": "old\n", "web/bun.lock": "new\n", "staged/yarn.lock": "newer\n", "uv.lock": "untracked\n"} {
		if got := mustRead(t, filepath.Join(dir, p)); got != want {
			t.Errorf("%s = %q, want %q (output %q)", p, got, want, out)
		}
	}
}

func TestSetupWorktree(t *testing.T) {
	ctx := t.Context()
	dir, _ := gittest.New(ctx, t)
	gittest.Write(t, dir, ".gitignore", "node_modules\n.env*\n")
	gittest.Write(t, dir, "slash/.gitignore", "!node_modules\nnode_modules/\n")
	gittest.Write(t, dir, "linked/package.json", `{"dependencies":{"a":"link:../a"}}`)
	gittest.Commit(ctx, t, dir, "init")
	for _, p := range []string{"node_modules/x", "slash/node_modules/x", "linked/node_modules/x", "node_modules/dep/.env"} {
		gittest.Write(t, dir, p, "x")
	}
	gittest.Write(t, dir, ".env", "main")
	gittest.Write(t, dir, ".env.local", "main")

	if _, errOut, code := runApp(t, "-C", dir, "setup-worktree"); code != exitcode.InvalidUsage {
		t.Fatalf("main checkout: code %d: %s", code, errOut)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Git(ctx, t, dir, "worktree", "add", "-q", "-b", "br", wt)
	gittest.Write(t, wt, ".env.local", "mine")

	out, errOut, code := runApp(t, "-C", wt, "setup-worktree")
	if code != exitcode.Success {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if got := mustRead(t, filepath.Join(wt, ".env")) + mustRead(t, filepath.Join(wt, ".env.local")); got != "mainmine" {
		t.Errorf("env files = %q", got)
	}
	if _, err := os.Readlink(filepath.Join(wt, "node_modules")); err != nil {
		t.Errorf("node_modules not linked: %v (%s)", err, out)
	}
	for _, p := range []string{"slash/node_modules", "linked/node_modules"} {
		if _, err := os.Lstat(filepath.Join(wt, p)); !os.IsNotExist(err) || !strings.Contains(out, "skipped "+p) {
			t.Errorf("%s should be skipped: %s", p, out)
		}
	}
	if s := gittest.Git(ctx, t, wt, "status", "--porcelain"); strings.TrimSpace(s) != "" {
		t.Errorf("worktree dirty: %q", s)
	}
}
