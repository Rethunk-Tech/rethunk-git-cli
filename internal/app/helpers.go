package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

const restoreLockfilesHelp = `usage: rgit restore-lockfiles

Restore each tracked lockfile that has an unstaged change while no manifest at or below its
directory is modified, staged or untracked. A staged lockfile is left alone.

Flags:
  -h, --help  show this help and exit

Full reference: docs/USAGE.md
`

//nolint:gosec // help text naming .env files, not a credential
const setupWorktreeHelp = `usage: rgit setup-worktree

Run in a linked worktree (or with -C): symlink the main checkout's ignored node_modules
and copy its ignored .env, .env.local and .env.*.local files. Nothing is overwritten.

Flags:
  -h, --help  show this help and exit

Full reference: docs/USAGE.md
`

// lockManifests maps a lockfile's name to the manifests whose change explains a change to it.
var lockManifests = map[string][]string{
	"go.sum":              {"go.mod"},
	"go.work.sum":         {"go.work", "go.mod"},
	"bun.lock":            {"package.json"},
	"bun.lockb":           {"package.json"},
	"yarn.lock":           {"package.json"},
	"package-lock.json":   {"package.json"},
	"npm-shrinkwrap.json": {"package.json"},
	"pnpm-lock.yaml":      {"package.json", "pnpm-workspace.yaml"},
	"Cargo.lock":          {"Cargo.toml"},
	"uv.lock":             {"pyproject.toml"},
	"poetry.lock":         {"pyproject.toml"},
}

// runHelper dispatches the helper commands, neither of which takes --json.
func runHelper(ctx context.Context, asJSON bool, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), args[0], stderr); code != exitcode.Success {
		return code
	}
	if args[0] == "setup-worktree" {
		return runSetupWorktree(ctx, dir, args[1:], stdout, stderr)
	}
	return runRestoreLockfiles(ctx, dir, args[1:], stdout, stderr)
}

// helperRepo handles the shared --help and no-argument surface, then opens the repository.
func helperRepo(ctx context.Context, name, help, dir string, args []string, stdout, stderr io.Writer) (root string, repo *gitx.Repo, code exitcode.Code, done bool) {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(stdout, help)
		return "", nil, exitcode.Success, true
	}
	if len(args) != 0 {
		return "", nil, refuseExtraArgs(name, args, stderr, help), true
	}
	root, _, repo, code = openRepo(ctx, dir, stderr)
	return root, repo, code, code != exitcode.Success
}

func runRestoreLockfiles(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	root, repo, code, done := helperRepo(ctx, "restore-lockfiles", restoreLockfilesHelp, dir, args, stdout, stderr)
	if done {
		return code
	}
	status, err := repo.Status(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return exitcode.GitFailure
	}
	dirty, err := repo.DirtyPaths(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return exitcode.GitFailure
	}
	dirty = append(dirty, status.Staged...)
	git := execGit{ctx: ctx}
	for _, lock := range status.Unstaged {
		manifests, ok := lockManifests[path.Base(lock)]
		if !ok || slices.Contains(status.Staged, lock) {
			continue
		}
		// A deleted or unmerged lockfile is not resolver churn.
		if _, err := os.Lstat(filepath.Join(root, lock)); err != nil { //nolint:gosec // a path git status listed
			continue
		}
		if unmerged, err := repo.IsUnmerged(ctx, lock); err != nil || unmerged {
			continue
		}
		under := strings.TrimSuffix(lock, path.Base(lock))
		if i := slices.IndexFunc(dirty, func(p string) bool {
			return strings.HasPrefix(p, under) && slices.Contains(manifests, path.Base(p))
		}); i >= 0 {
			fmt.Fprintf(stdout, "kept %s: %s changed\n", lock, dirty[i])
			continue
		}
		if out, err := git.run(root, "restore", "--worktree", "--", ":(literal)"+lock); err != nil { //nolint:contextcheck // git carries ctx
			fmt.Fprintf(stderr, "rgit: restore %s: %s\n", lock, out)
			return exitcode.GitFailure
		}
		fmt.Fprintf(stdout, "restored %s\n", lock)
	}
	return exitcode.Success
}

func runSetupWorktree(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	wt, _, code, done := helperRepo(ctx, "setup-worktree", setupWorktreeHelp, dir, args, stdout, stderr)
	if done {
		return code
	}
	d := landDeps{ctx: ctx, git: execGit{ctx: ctx}, stderr: stderr}
	main, _, bare := mainCheckout(wt, d)
	if bare || !isLinkedWorktree(wt, d) {
		fmt.Fprintf(stderr, "rgit: setup-worktree: %s is not a linked worktree of a main checkout\n", wt)
		return exitcode.InvalidUsage
	}
	ignored, err := lsFilesOthers(main, d, true)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: setup-worktree: %v\n", err)
		return exitcode.GitFailure
	}
	dirs, err := d.git.run(main, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		fmt.Fprintf(stderr, "rgit: setup-worktree: %v\n", err)
		return exitcode.GitFailure
	}
	for _, rel := range gitx.SplitNUL([]byte(dirs)) {
		if rel = strings.TrimSuffix(rel, "/"); path.Base(rel) == "node_modules" {
			linkNodeModules(main, wt, rel, d, stdout)
		}
	}
	for _, rel := range ignored {
		if !isIgnoredEnvName(path.Base(rel)) || slices.Contains(strings.Split(rel, "/"), "node_modules") {
			continue
		}
		copied, err := copyNew(filepath.Join(main, rel), filepath.Join(wt, rel))
		if err != nil {
			fmt.Fprintf(stderr, "rgit: setup-worktree: %v\n", err)
			return exitcode.GitFailure
		}
		if copied {
			fmt.Fprintf(stdout, "copied %s\n", rel)
		}
	}
	return exitcode.Success
}

// linkNodeModules symlinks main's rel into wt unless something is there, the package uses link:
// dependencies (an install through the symlink would repoint the main checkout's links), or git
// would see the symlink (a "node_modules/" ignore pattern matches only directories).
func linkNodeModules(main, wt, rel string, d landDeps, stdout io.Writer) {
	dst := filepath.Join(wt, rel)
	if _, err := os.Lstat(dst); !os.IsNotExist(err) { //nolint:gosec // a path inside the worktree
		return
	}
	manifest, _ := os.ReadFile(filepath.Join(main, filepath.Dir(rel), "package.json")) //nolint:gosec // inside the repository
	if strings.Contains(string(manifest), `"link:`) {
		fmt.Fprintf(stdout, "skipped %s: package.json has link: dependencies; install in the worktree\n", rel)
		return
	}
	if err := os.Symlink(filepath.Join(main, rel), dst); err != nil {
		fmt.Fprintf(stdout, "skipped %s: %v\n", rel, err)
		return
	}
	if _, err := d.git.run(wt, "check-ignore", "-q", "--", rel); err != nil {
		_ = os.Remove(dst) //nolint:gosec // the symlink made above
		fmt.Fprintf(stdout, "skipped %s: git would not ignore the symlink; ignore it as node_modules, without a slash\n", rel)
		return
	}
	fmt.Fprintf(stdout, "linked %s\n", rel)
}

// copyNew copies src to dst with src's permissions, and reports false when dst already exists.
func copyNew(src, dst string) (bool, error) {
	info, err := os.Stat(src)
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(src) //nolint:gosec // an ignored env file inside the repository
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil { //nolint:gosec // inside the worktree
		return false, err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()) //nolint:gosec // inside the worktree
	if os.IsExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err == nil, err
}
