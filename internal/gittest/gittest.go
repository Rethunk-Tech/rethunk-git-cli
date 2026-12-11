// Package gittest builds real temporary git repositories for tests.
//
// It exists so internal/app, internal/cli, internal/diff, and
// internal/synth can share one implementation of init, force a known
// branch name, set an identity, run a command and fail the test on its
// output, instead of each carrying its own copy.
//
// It is deliberately a plain package rather than a _test.go helper: Go
// scopes test files to their own package, so those four packages cannot
// share one otherwise. Nothing in the production build imports it.
//
// What it does NOT do is stand in for git. Every function here shells out
// to the real binary, because these tests exist to prove rgit agrees with
// git, and a stand-in would only prove rgit agrees with our belief about
// git (CONTRIBUTING.md § Tests).
package gittest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/go-quicktest/qt"
)

// These package-level assignments cut every test process that imports this
// package off from the developer's own git configuration, system and global.
// Ambient settings such as commit.gpgsign=true or gpg.format=ssh otherwise
// change what git (and the rgit binary the e2e tests exec) does underneath
// assertions that never mention them. Setenv only fails on an invalid key, and
// these are literals. Tests that want a setting write it into their own
// repository.
var (
	_ = os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	_ = os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// An ssh remote fails at once with exit 128 instead of dialing the network.
	_ = os.Setenv("GIT_SSH_COMMAND", "false")
)

// fixtureTemplate is a git template directory carrying the two things every
// fixture repository needs, so New does not pay four `git config`
// subprocesses per repository:
//
//   - user.name/user.email, so a repository created off it can commit
//     without inheriting the developer's identity or needing one set.
//   - gc.auto=0 and maintenance.auto=false, which turn off the one thing
//     that touches .git after the command that triggered it has exited: git
//     forks auto-maintenance detached, so no caller waits on it, and it can
//     still be writing under .git/objects when t.TempDir()'s RemoveAll runs
//     -- surfacing as a "directory not empty" cleanup failure in whichever
//     test happened to trip it. No fixture here is remotely large enough to
//     need either pass.
//
// `git init` copies a template's config into the new repository, so one
// process replaces five. The template is published complete and then shared
// read-only; the hooks directory is created empty because a
// template replaces the ones git would otherwise copy in, and
// InstallHook writes real hooks into .git/hooks.
var fixtureTemplate = sync.OnceValues(templateIn)

// templateIn publishes a complete directory under one fixed per-user name.
// Git enumerates the directory during init, so even an atomic replacement of
// config can make it miss that entry while another process is copying it.
func templateIn() (string, error) {
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("rgit-git-template-v2-%d", os.Getuid()))
	if err := checkTemplateOwner(dir); err != nil {
		return "", err
	}
	config := "[user]\n" +
		"\temail = rgit-test@example.com\n" +
		"\tname = rgit Test\n" +
		"[gc]\n" +
		"\tauto = 0\n" +
		"[maintenance]\n" +
		"\tauto = false\n"
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		tmp, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+"-")
		if err != nil {
			return "", err
		}
		defer func() { _ = os.RemoveAll(tmp) }()
		if err := os.Mkdir(filepath.Join(tmp, "hooks"), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(tmp, "config"), []byte(config), 0o600); err != nil {
			return "", err
		}
		// Another process may have published first; validate its directory below.
		if err := os.Rename(tmp, dir); err != nil {
			if _, statErr := os.Stat(dir); statErr != nil {
				return "", err
			}
		}
	} else if err != nil {
		return "", err
	}
	if err := checkTemplateOwner(dir); err != nil {
		return "", err
	}
	got, err := os.ReadFile(filepath.Join(dir, "config")) //nolint:gosec // dir is the per-user template under os.TempDir, owner-checked above
	if err != nil {
		return "", err
	}
	if string(got) != config {
		return "", fmt.Errorf("git template %s: unexpected config", dir)
	}
	info, err := os.Stat(filepath.Join(dir, "hooks"))
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("git template %s: hooks is not a directory", dir)
	}
	return dir, nil
}

// New initialises an empty repository in a temp directory and returns it
// alongside a gitx.Repo rooted there.
//
// The branch is forced to "main" and the identity comes from
// fixtureTemplate rather than the environment: a developer's own
// init.defaultBranch or global user.email would otherwise decide what these
// tests assert against, and a repository with no identity cannot commit at
// all.
func New(ctx context.Context, t testing.TB) (dir string, repo *gitx.Repo) {
	t.Helper()
	dir = t.TempDir()

	Git(ctx, t, dir, "init", "-q", "-b", "main")

	return dir, gitx.New(dir)
}

// RepoWithFile is New plus one committed file, the starting state most
// tests want: an anchor can only resolve against a symbol that exists at
// HEAD, so a repository with no commit is useless to them.
//
// It returns the gitx.Repo as well as the directory because the two are
// wanted together often enough that a dir-only variant just pushes every
// such caller back to spelling the three calls out again.
func RepoWithFile(ctx context.Context, t testing.TB, rel, content, message string) (dir string, repo *gitx.Repo) {
	t.Helper()
	dir, repo = New(ctx, t)
	Write(t, dir, rel, content)
	Commit(ctx, t, dir, message)
	return dir, repo
}

// Git runs one git command in dir and returns its combined output, failing
// the test if git does. The output is returned rather than discarded so a
// caller can assert on it without a second spelling of this function.
//
// `git init` is routed through fixtureTemplate, so every repository this
// package creates -- bare remotes included, since they go through git's own
// init too -- starts with an identity and auto-maintenance off.
func Git(ctx context.Context, t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := GitErr(ctx, t, dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return out
}

// GitErr runs one git command in dir and returns combined output and the
// error. Tests that expect git to fail use this instead of Git, which
// fatals.
func GitErr(ctx context.Context, t testing.TB, dir string, args ...string) (string, error) {
	t.Helper()
	if len(args) > 0 && args[0] == "init" {
		args = withFixtureTemplate(t, args)
	}
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // fixture arguments go directly to the real git binary, never through a shell
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Head is the trimmed SHA at dir's HEAD.
func Head(ctx context.Context, t testing.TB, dir string) string {
	t.Helper()
	return strings.TrimSpace(Git(ctx, t, dir, "rev-parse", "HEAD"))
}

// Clone copies src into a temp directory and applies the fixture identity.
// git clone does not use a template directory, so without this a clone
// cannot commit under GIT_CONFIG_NOSYSTEM.
func Clone(ctx context.Context, t testing.TB, src string) string {
	t.Helper()
	dir := t.TempDir()
	Git(ctx, t, dir, "clone", "-q", "-c", "user.email=rgit-test@example.com", "-c", "user.name=rgit Test", src, ".")
	return dir
}

// TerminalPromptLog installs a git shim that records GIT_TERMINAL_PROMPT
// and returns the log path plus the shim directory for PATH.
func TerminalPromptLog(t *testing.T) (logPath, binDir string) {
	t.Helper()
	logPath = filepath.Join(t.TempDir(), "env.log")
	binDir = GitShim(t, `printf '%s\n' "${GIT_TERMINAL_PROMPT-unset}" >> '`+logPath+`'`)
	return logPath, binDir
}

// withFixtureTemplate returns args with --template=<fixtureTemplate> inserted
// directly after "init". A caller that set its own --template keeps it: the
// template under test is then the point of that call.
func withFixtureTemplate(t testing.TB, args []string) []string {
	t.Helper()
	for _, arg := range args[1:] {
		if strings.HasPrefix(arg, "--template") {
			return args
		}
	}
	template, err := fixtureTemplate()
	if err != nil {
		t.Fatalf("create git template: %v", err)
	}
	return append([]string{"init", "--template=" + template}, args[1:]...)
}

// GitInput runs one git command with input on stdin and returns its output,
// failing the test if git does. It is useful for plumbing commands whose
// input format is more precise than a sequence of command-line arguments.
func GitInput(ctx context.Context, t testing.TB, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // fixture arguments go directly to the real git binary, never through a shell
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

// BloblessClone returns a repository whose tracked.go entry names an
// unreachable blob while its configuration marks origin as a promisor remote.
// Git therefore reports the tracked path as an unavailable object rather than
// as an absent path.
func BloblessClone(ctx context.Context, t testing.TB) (dir string, repo *gitx.Repo) {
	t.Helper()
	dir, _ = New(ctx, t)
	const missingBlob = "1111111111111111111111111111111111111111"
	treeInput := "100644 blob " + missingBlob + "\ttracked.go\n"
	tree := strings.TrimSpace(GitInput(ctx, t, dir, treeInput, "mktree", "--missing"))
	commit := Git(ctx, t, dir, "commit-tree", tree, "-m", "chore: add tracked file")
	Git(ctx, t, dir, "update-ref", "refs/heads/main", strings.TrimSpace(commit))
	Git(ctx, t, dir, "symbolic-ref", "HEAD", "refs/heads/main")
	Git(ctx, t, dir, "remote", "add", "origin", filepath.Join(t.TempDir(), "unreachable"))
	Git(ctx, t, dir, "config", "remote.origin.promisor", "true")
	Git(ctx, t, dir, "config", "extensions.partialClone", "origin")
	return dir, gitx.New(dir)
}

// Write creates a file under dir, making any parent directories it needs.
func Write(t testing.TB, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// StagedBlob reads path's staged (index) content — `git cat-file -p :path`,
// the same ":path" form gitx.CatFile already produces when rev is empty.
func StagedBlob(t *testing.T, repo *gitx.Repo, path string) string {
	t.Helper()
	content, exists, err := repo.CatFile(t.Context(), "", path)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(exists))
	return string(content)
}

// Commit stages everything and commits it, for a fixture whose starting
// state matters but whose history does not.
func Commit(ctx context.Context, t testing.TB, dir, message string) {
	t.Helper()
	Git(ctx, t, dir, "add", "-A")
	Git(ctx, t, dir, "commit", "-q", "-m", message)
}

// CommitAt is Commit with author and committer date pinned to date on that
// one command, so a test needs neither t.Setenv nor to give up t.Parallel.
func CommitAt(ctx context.Context, t testing.TB, dir, message, date string) {
	t.Helper()
	Git(ctx, t, dir, "add", "-A")
	cmd := exec.CommandContext(ctx, "git", "commit", "-q", "-m", message) //nolint:gosec // fixed arguments to the real git binary
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
}

// Unmerged rewrites path's index entry as a conflict, staging the same blob
// at all three merge stages. A real merge is not needed to produce one, and
// the index is the only thing rgit reads to tell a conflicted path apart.
func Unmerged(ctx context.Context, t testing.TB, dir, blob, path string) {
	GitInput(ctx, t, dir, fmt.Sprintf(
		"100644 %s 1\t%s\n100644 %s 2\t%s\n100644 %s 3\t%s\n",
		blob, path, blob, path, blob, path,
	), "update-index", "--index-info")
}

// ConflictedFile creates a repository with an unmerged worktree file.
func ConflictedFile(t *testing.T, rel string) (string, *gitx.Repo) {
	t.Helper()
	ctx := t.Context()
	dir, repo := RepoWithFile(ctx, t, rel, "base\n", "chore: add conflict fixture")
	Write(t, dir, rel, "<<<<<<< ours\nworktree\n>>>>>>> theirs\n")
	blob := strings.TrimSpace(Git(ctx, t, dir, "rev-parse", "HEAD:"+rel))
	Unmerged(ctx, t, dir, blob, rel)
	return dir, repo
}

// PathWithGitOnly isolates git and optional fake executables from the host PATH.
func PathWithGitOnly(t *testing.T, extra ...string) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("git not on PATH: %v", err)
	}
	bin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	for _, name := range extra {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // executable test helper
			t.Fatal(err)
		}
	}
	return bin
}

// InstallHook writes an executable git hook into dir's real .git/hooks --
// e.g. a pre-commit hook that exits non-zero, to exercise docs/USAGE.md's
// "a rejected commit rolls staging back to its pre-commit state, index-only
// with no worktree writes" rule against a real hook rather than something
// rgit only believes git does with one.
func InstallHook(ctx context.Context, t testing.TB, dir, name, script string) {
	t.Helper()
	path := filepath.Join(dir, ".git", "hooks", name)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // this fixture's git hooks must retain owner execute permission
		t.Fatal(err)
	}
}

// GitShim returns a directory holding an executable "git" that runs the shell
// lines in body, then execs the real git with the original arguments. body may
// refuse a call with its own `exit`. The shim carries git's absolute path, so
// it also works when the caller replaces PATH with the returned directory.
// Skips the test when sh or git is not on PATH.
func GitShim(t *testing.T, body string) (bin string) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skipf("sh not on PATH: %v", err)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("git not on PATH: %v", err)
	}
	bin = t.TempDir()
	script := "#!/bin/sh\n" + body + "\nexec " + gitx.ShellQuote(gitPath) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil { //nolint:gosec // executable git shim is the behavior under test
		t.Fatal(err)
	}
	return bin
}

// CountingGit is a GitShim that appends one byte to countFile per git call
// whose argument list contains subcommand, or per call at all when subcommand
// is empty. The file's size is the count; it does not exist before a match.
func CountingGit(t *testing.T, subcommand string) (bin, countFile string) {
	t.Helper()
	countFile = filepath.Join(t.TempDir(), "count")
	count := "printf x >> " + gitx.ShellQuote(countFile)
	if subcommand != "" {
		count = "case \" $* \" in *" + gitx.ShellQuote(" "+subcommand+" ") + "*) " + count + " ;; esac"
	}
	return GitShim(t, count), countFile
}
