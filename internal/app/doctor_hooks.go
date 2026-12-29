package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/prereq"
)

// lefthookHookRe matches a top-level lefthook.yml key naming a hook git runs.
var lefthookHookRe = regexp.MustCompile(`(?m)^(applypatch-msg|pre-applypatch|post-applypatch|pre-commit|pre-merge-commit|prepare-commit-msg|commit-msg|post-commit|pre-rebase|post-checkout|post-merge|pre-push|post-rewrite|pre-auto-gc):`)

// hooksCheck reports whether git will run the hooks dir's lefthook.yml declares. ok
// is false outside a repository or without a lefthook.yml, which gets no row.
func hooksCheck(ctx context.Context, dir string) (check prereq.Check, ok bool) {
	repo := gitx.New(dir)
	root, _, err := repo.RootAndPrefix(ctx)
	if err != nil {
		return check, false
	}
	config, err := os.ReadFile(filepath.Join(root, "lefthook.yml")) //nolint:gosec // the repository's own file
	if err != nil {
		return check, false
	}
	// Honours core.hooksPath, and resolves a linked worktree to the common folder.
	hooks, err := gitx.New(root).GitPath(ctx, "hooks")
	if err != nil {
		return check, false
	}
	var installed, missing []string
	for _, m := range lefthookHookRe.FindAllStringSubmatch(string(config), -1) {
		name := m[1]
		path := filepath.Join(hooks, name)
		script, err := os.ReadFile(path)                                                                                                            //nolint:gosec // git's own hooks folder
		if info, statErr := os.Stat(path); err == nil && statErr == nil && info.Mode()&0o111 != 0 && strings.Contains(string(script), "lefthook") { //nolint:gosec // git's own hooks folder
			installed = append(installed, name)
		} else {
			missing = append(missing, name)
		}
	}
	check = prereq.Check{Name: "git hooks"}
	_, err = exec.LookPath("lefthook")
	switch {
	case err != nil:
		check.Detail = "lefthook not on PATH -- install it, then run `lefthook install` in " + root
	case len(missing) > 0:
		check.Detail = strings.Join(missing, ", ") + " not installed -- run `lefthook install` in " + root
		if repo.HasConfig(ctx, "core.hooksPath") {
			check.Detail += " (core.hooksPath is set: add --force to install there, or --reset-hooks-path to unset it)"
		}
	default:
		check.OK = true
		check.Detail = strings.Join(installed, ", ") + " (" + hooks + ")"
	}
	return check, true
}
