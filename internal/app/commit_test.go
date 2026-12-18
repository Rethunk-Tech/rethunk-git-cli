package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/cli"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

func TestRunCommit_LiteralPathspecEnvironment(t *testing.T) {
	dir, _ := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: init")
	gittest.Write(t, dir, "a.txt", "a\nb\n")
	t.Setenv("GIT_LITERAL_PATHSPECS", "1")

	stdout, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: lit", "--file", "a.txt")
	if code != exitcode.Success {
		t.Fatalf("runApp commit --file a.txt = %v; stderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, "a.txt") {
		t.Errorf("stdout = %q; want a.txt commit summary", stdout)
	}
	if got := gitOut(t, dir, "cat-file", "-p", "HEAD:a.txt"); got != "a\nb\n" {
		t.Errorf("HEAD:a.txt = %q; want updated content", got)
	}
}

// TestRunCommit_RefusesSymbolAnchorOnStructuredData pins the end-to-end
// behaviour of the structured-data guard: a FILE:SYMBOL anchor into a
// structured-data file is refused at exit 12 naming the file (which extensions count is
// pinned in internal/resolve/structured_test.go), and the
// identical change committed by path still works -- the guard must never make
// a structured-data file uncommittable, only unaddressable by symbol.
func TestRunCommit_RefusesSymbolAnchorOnStructuredData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		path       string
		before     string
		after      string
		anchorName string
	}{
		{
			name:       "JSON",
			path:       "package.json",
			before:     `{"name": "before"}` + "\n",
			after:      `{"name": "after"}` + "\n",
			anchorName: "name",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := gittest.RepoWithFile(t.Context(), t, tc.path, tc.before, "chore: add structured data")
			gittest.Write(t, dir, tc.path, tc.after)

			var stdout, stderr strings.Builder
			anchor := tc.path + ":" + tc.anchorName
			code := runCommit(t.Context(), dir, []string{"-m", "chore: bump", anchor}, &stdout, &stderr)
			if code != exitcode.StructuredDataAnchorRefused {
				t.Fatalf("runCommit FILE:SYMBOL = %v; want exitcode.StructuredDataAnchorRefused; stderr: %s", code, stderr.String())
			}
			wantStderr := "rgit: " + tc.path + ": structured-data file; commit it by path instead of a symbol anchor (e.g. rgit commit -m ... " + tc.path + ")\n"
			if stderr.String() != wantStderr {
				t.Errorf("stderr = %q; want %q", stderr.String(), wantStderr)
			}
			if stdout.String() != "" {
				t.Errorf("stdout = %q; want empty", stdout.String())
			}

			stdout.Reset()
			stderr.Reset()
			code = runCommit(t.Context(), dir, []string{"-m", "chore: bump", tc.path}, &stdout, &stderr)
			if code != exitcode.Success {
				t.Fatalf("runCommit by path = %v; want exitcode.Success; stderr: %s", code, stderr.String())
			}
			if stderr.String() != "" {
				t.Errorf("stderr = %q; want empty", stderr.String())
			}
			if !strings.Contains(stdout.String(), tc.path) {
				t.Errorf("stdout = %q; want package listing", stdout.String())
			}
			if got := gitOut(t, dir, "cat-file", "-p", "HEAD:"+tc.path); !strings.Contains(got, strings.TrimRight(tc.after, "\n")) {
				t.Errorf("HEAD:%s = %q; want updated content", tc.path, got)
			}
		})
	}
}

// TestRun_CommitRefusesStructuredDataSymbolViaRunApp pins runApp dispatch:
// symbols lists the resolvable key name, while commit refuses package.json:name.
func TestRun_CommitRefusesStructuredDataSymbolViaRunApp(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "package.json", `{"name": "before"}`+"\n", "chore: add structured data")

	stdout, stderr, code := runApp(t, "-C", dir, "symbols", "package.json")
	if code != exitcode.Success {
		t.Fatalf("runApp symbols = %v; want exitcode.Success; stderr: %s", code, stderr)
	}
	if !slices.Contains(strings.Fields(stdout), "name") {
		t.Errorf("symbols stdout = %q; want discrete key token %q", stdout, "name")
	}

	gittest.Write(t, dir, "package.json", `{"name": "after"}`+"\n")
	stdout, stderr, code = runApp(t, "-C", dir, "commit", "-m", "chore: bump", "package.json:name")
	if code != exitcode.StructuredDataAnchorRefused {
		t.Fatalf("runApp commit FILE:SYMBOL = %v; want exitcode.StructuredDataAnchorRefused; stderr: %s", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q; want empty", stdout)
	}
	wantStderr := "rgit: package.json: structured-data file; commit it by path instead of a symbol anchor (e.g. rgit commit -m ... package.json)\n"
	if stderr != wantStderr {
		t.Errorf("stderr = %q; want %q", stderr, wantStderr)
	}

	stdout, stderr, code = runApp(t, "-C", dir, "commit", "-m", "chore: bump", "package.json")
	if code != exitcode.Success {
		t.Fatalf("runApp commit by path = %v; want exitcode.Success; stderr: %s", code, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q; want empty", stderr)
	}
	if !strings.Contains(stdout, "package.json") {
		t.Errorf("stdout = %q; want package listing", stdout)
	}
	if got := gitOut(t, dir, "cat-file", "-p", "HEAD:package.json"); !strings.Contains(got, strings.TrimRight(`{"name": "after"}`+"\n", "\n")) {
		t.Errorf("HEAD:package.json = %q; want updated content", got)
	}
}

// TestRunCommit_CountingWarningsReachStderr proves synth.Plan's
// CountingWarnings reaches a caller through commit.go. An unreadable untracked file is a real,
// reproducible case where line counts genuinely cannot be computed, not a
// fake or injected error.
func TestRunCommit_CountingWarningsReachStderr(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "new.txt", "hello\n")
	full := filepath.Join(dir, "new.txt")
	if err := os.Chmod(full, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(full, 0o644); err != nil { //nolint:gosec // restore the test fixture mode
			t.Errorf("restore test fixture mode: %v", err)
		}
	})

	var stdout, stderr strings.Builder
	code := runCommit(t.Context(), dir, []string{"-m", "chore: add new.txt", "--dry-run", "new.txt"}, &stdout, &stderr)
	if code != exitcode.Success {
		t.Fatalf("runCommit --dry-run = %v; stdout: %s; stderr: %s", code, stdout.String(), stderr.String())
	}

	got := stderr.String()
	if !strings.Contains(got, "[warning] new.txt: line counts unavailable") {
		t.Errorf("stderr = %q; want a [warning] line about new.txt's unavailable line counts", got)
	}
}

// TestCommitTargets_UnhandledKindErrorsRatherThanSkips pins n10: an
// unexpected cli.Classification.Kind must return a named internal error
// rather than silently omitting the target it was classified from.
// Unreachable today through runCommit itself -- classified is always built
// with allowRevisions=false, so only KindPathspec and KindAnchor ever
// reach here -- but a future flip of that flag must fail loudly the
// moment it does, not stage a partial commit with nothing on stderr to
// say why.
func TestCommitTargets_UnhandledKindErrorsRatherThanSkips(t *testing.T) {
	t.Parallel()
	_, err := commitTargets(t.Context(), "/repo", "", []cli.Classification{{Kind: cli.KindRevision, Revision: "HEAD"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("commitTargets: want an error for an unhandled classification kind, got nil")
	}
	if !strings.Contains(err.Error(), "unhandled classification kind") {
		t.Errorf("commitTargets error = %q; want it to name the unhandled kind", err.Error())
	}
}

func TestRunCommit_IndexOnlyPathSymbolAnchor(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "new.go", "package p\n\nfunc New() {}\n")
	gittest.Git(t.Context(), t, dir, "add", "new.go")
	if err := os.Remove(dir + "/new.go"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir + "/new.go"); !os.IsNotExist(err) {
		t.Fatalf("os.Stat(new.go) = %v; want os.IsNotExist", err)
	}
	if got := gitOut(t, dir, "show", ":new.go"); !strings.Contains(got, "func New()") {
		t.Errorf("git show :new.go = %q; want New function", got)
	}

	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "feat(p): add New", "new.go:New")
	if code != exitcode.Success {
		t.Fatalf("runApp commit FILE:SYMBOL = %v; want exitcode.Success; stderr: %s", code, stderr)
	}
	if got := gitOut(t, dir, "cat-file", "-p", "HEAD:new.go"); !strings.Contains(got, "func New()") {
		t.Errorf("HEAD:new.go = %q; want New function", got)
	}
}

// TestCommit_HookFailureRestoresPrestagedState pins the hook-rejection
// rollback: when the commit fails, the index reads exactly as before rgit
// staged anything -- the named anchor is unstaged, unrelated pre-staged
// work survives, the worktree is byte-identical, and stderr names the
// touched path with the no-worktree-changes hint. The exit code is
// unchanged: a hook rejection is still exitcode.GitFailure.
func TestCommit_HookFailureRestoresPrestagedState(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Write(t, dir, "sibling.txt", "base\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")

	// Unrelated pre-staged work the rollback must preserve.
	gittest.Write(t, dir, "sibling.txt", "staged change\n")
	gittest.Git(t.Context(), t, dir, "add", "--", "sibling.txt")
	// The named edit to stage.
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	workA, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "a.go")))
	if err != nil {
		t.Fatal(err)
	}
	gittest.InstallHook(t.Context(), t, dir, "pre-commit", "#!/bin/sh\nexit 1\n")

	var stdout, stderr strings.Builder
	code := runCommit(t.Context(), dir, []string{"-i", "-m", "fix(a): update A", "a.go:A"}, &stdout, &stderr)
	if code != exitcode.GitFailure {
		t.Fatalf("runCommit = %v; want exitcode.GitFailure; stderr: %s", code, stderr.String())
	}
	if got := gittest.Git(t.Context(), t, dir, "show", ":a.go"); strings.Contains(got, "return 111") {
		t.Errorf(":a.go = %q; want HEAD content, named anchor rolled back", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "show", ":sibling.txt"); !strings.Contains(got, "staged change") {
		t.Errorf(":sibling.txt = %q; want pre-staged change preserved", got)
	}
	// a.go unstaged again (worktree differs from index) while the sibling
	// stays staged exactly as it was: entries sort by path, and the
	// unstaged " M" sorts before the staged "M ".
	if got := gittest.Git(t.Context(), t, dir, "status", "--porcelain"); got != " M a.go\nM  sibling.txt\n" {
		t.Errorf("status = %q; want the unstaged a.go edit plus the pre-staged sibling", got)
	}
	for _, want := range []string{"a.go", "no worktree files were changed"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q; want it to mention %q", stderr.String(), want)
		}
	}
	if after, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "a.go"))); err != nil {
		t.Fatal(err)
	} else if string(after) != string(workA) {
		t.Errorf("worktree a.go changed by the failed commit: before %q, after %q", workA, after)
	}
}

// A rejected commit shows the hook's own output, and a retry after the
// rollback reaches the hook again instead of being swallowed.
// TestCommit_HookFailureRollsBackWhenRepositoryHadNoIndex is the same rule
// for a repository that has never staged anything, so no index file exists
// to snapshot. There is nothing to read back, which is not the same thing as
// "whatever the index says now": treating the absent snapshot as the live
// index made the rollback compare the index against itself, see no
// difference, and leave the rejected commit's entry staged.
func TestCommit_HookFailureRollsBackWhenRepositoryHadNoIndex(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 1\n}\n")
	gittest.InstallHook(t.Context(), t, dir, "pre-commit", "#!/bin/sh\nexit 1\n")

	var stdout, stderr strings.Builder
	code := runCommit(t.Context(), dir, []string{"-i", "-m", "feat: A", "a.go:A"}, &stdout, &stderr)
	if code != exitcode.GitFailure {
		t.Fatalf("runCommit = %v; want GitFailure; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "staging rolled back") {
		t.Errorf("stderr = %q; want the rollback notice", stderr.String())
	}
	if got := gittest.Git(t.Context(), t, dir, "status", "--porcelain"); got != "?? a.go\n" {
		t.Errorf("status = %q; want a.go left untracked with nothing staged", got)
	}
}

func TestCommit_HookFailureShowsHookOutputOnEveryAttempt(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "a.txt", "base\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	gittest.Write(t, dir, "a.txt", "changed\n")
	gittest.Write(t, dir, "new.txt", "new\n")
	gittest.InstallHook(t.Context(), t, dir, "pre-commit", "#!/bin/sh\necho 'LINT-FAILED' >&2\necho 'LINT-STDOUT'\nexit 1\n")

	for attempt := 1; attempt <= 2; attempt++ {
		var stdout, stderr strings.Builder
		code := runCommit(t.Context(), dir, []string{"-i", "-m", "fix(a): change", "a.txt", "new.txt"}, &stdout, &stderr)
		if code != exitcode.GitFailure {
			t.Fatalf("attempt %d: runCommit = %v; want GitFailure; stderr: %s", attempt, code, stderr.String())
		}
		for _, want := range []string{"LINT-FAILED", "LINT-STDOUT", "staging rolled back"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("attempt %d: stderr = %q; want %q", attempt, stderr.String(), want)
			}
		}
	}
}

func TestCommit_HooksSilentOnSuccessUnlessVerbose(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 1\n}\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 2\n}\n")
	const banner = "HOOK-BANNER"
	gittest.InstallHook(t.Context(), t, dir, "pre-commit", "#!/bin/sh\necho "+banner+" >&2\necho "+banner+"-out\nexit 0\n")

	var stdout, stderr strings.Builder
	code := runCommit(t.Context(), dir, []string{"-m", "fix(a): update A", "a.go:A"}, &stdout, &stderr)
	if code != exitcode.Success {
		t.Fatalf("runCommit = %v; stderr: %s", code, stderr.String())
	}
	if strings.Contains(stderr.String(), banner) {
		t.Errorf("success stderr = %q; want hook banner omitted", stderr.String())
	}
	if strings.Contains(stdout.String(), banner) {
		t.Errorf("success stdout = %q; want hook banner omitted", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 3\n}\n")
	code = runCommit(t.Context(), dir, []string{"--verbose", "-m", "fix(a): update A again", "a.go:A"}, &stdout, &stderr)
	if code != exitcode.Success {
		t.Fatalf("runCommit --verbose = %v; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), banner) {
		t.Errorf("--verbose stderr = %q; want hook banner", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	gittest.Write(t, dir, "a.go", "package a\n\nfunc A() int {\n\treturn 4\n}\n")
	gittest.InstallHook(t.Context(), t, dir, "pre-commit", "#!/bin/sh\necho "+banner+" >&2\nexit 1\n")
	code = runCommit(t.Context(), dir, []string{"-m", "fix(a): rejected", "a.go:A"}, &stdout, &stderr)
	if code != exitcode.GitFailure {
		t.Fatalf("runCommit rejected = %v; want GitFailure; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), banner) {
		t.Errorf("failure stderr = %q; want hook banner", stderr.String())
	}
}

func TestSplitCommitStdout_SeparatesHookTextFromSummary(t *testing.T) {
	t.Parallel()
	stdout := []byte("lefthook banner\n[main abcdef0] fix(a): update A\n 1 file changed, 1 insertion(+)\npost-commit noise\n")
	summary, hooks := splitCommitStdout(stdout)
	if !strings.Contains(string(summary), "[main abcdef0]") {
		t.Errorf("summary = %q; want git's [branch sha] line", summary)
	}
	if strings.Contains(string(summary), "lefthook") || strings.Contains(string(summary), "post-commit") {
		t.Errorf("summary = %q; want hook text stripped", summary)
	}
	if !strings.Contains(string(hooks), "lefthook banner") || !strings.Contains(string(hooks), "post-commit noise") {
		t.Errorf("hooks = %q; want pre- and post-commit text", hooks)
	}
}

// Concurrent --only commits in one checkout each land exactly their own
// path, and staged work that belongs to none of them stays staged.
func TestRunCommit_OnlyConcurrentCommitsAllLand(t *testing.T) {
	t.Parallel()
	const workers, rounds = 6, 3
	dir, _ := gittest.New(t.Context(), t)
	for i := range workers {
		gittest.Write(t, dir, fmt.Sprintf("f%d", i), "base\n")
	}
	gittest.Write(t, dir, "foreign", "base\n")
	gittest.Commit(t.Context(), t, dir, "chore: base")
	gittest.Write(t, dir, "foreign", "staged by someone else\n")
	gittest.Git(t.Context(), t, dir, "add", "foreign")

	errs := make(chan string, workers*rounds)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			name := fmt.Sprintf("f%d", i)
			content := "base\n"
			for r := range rounds {
				content += fmt.Sprintf("w%d r%d\n", i, r)
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					errs <- err.Error()
					return
				}
				var stdout, stderr strings.Builder
				msg := fmt.Sprintf("chore(%s): round %d", name, r)
				if code := runCommit(t.Context(), dir, []string{"--only", "-q", "-m", msg, name}, &stdout, &stderr); code != exitcode.Success {
					errs <- fmt.Sprintf("%s: %v: %s", msg, code, stderr.String())
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}

	if got := gittest.Git(t.Context(), t, dir, "rev-list", "--count", "HEAD"); got != fmt.Sprintf("%d\n", workers*rounds+1) {
		t.Errorf("commit count = %q; want %d", got, workers*rounds+1)
	}
	touched := map[string]string{}
	subject := ""
	for line := range strings.SplitSeq(gittest.Git(t.Context(), t, dir, "log", "--format=@%s", "--name-only", "HEAD~"+fmt.Sprint(workers*rounds)+"..HEAD"), "\n") {
		if s, ok := strings.CutPrefix(line, "@"); ok {
			subject = s
		} else if line != "" {
			touched[subject] += line + " "
		}
	}
	for i := range workers {
		for r := range rounds {
			if msg := fmt.Sprintf("chore(f%d): round %d", i, r); touched[msg] != fmt.Sprintf("f%d ", i) {
				t.Errorf("commit %q touched %q; want only f%d", msg, touched[msg], i)
			}
		}
	}
	if got := gittest.Git(t.Context(), t, dir, "log", "--format=%h", "--", "foreign"); strings.Count(got, "\n") != 1 {
		t.Errorf("commits touching foreign = %q; want the base commit only", got)
	}
	if got := gittest.Git(t.Context(), t, dir, "status", "--porcelain"); got != "M  foreign\n" {
		t.Errorf("status = %q; want only foreign staged, every committed path clean", got)
	}
}

// TestRunCommit_LeftLine pins the final "left:" line that spares callers a
// follow-up git status/log: clean with no upstream, then dirty and ahead.
func TestRunCommit_LeftLine(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir, _ := gittest.New(ctx, t)
	gittest.Write(t, dir, "a.txt", "1\n")

	stdout, stderr, code := runApp(t, "-C", dir, "commit", "-m", "feat(p): add a", "a.txt")
	if code != exitcode.Success {
		t.Fatalf("commit = %v; stderr: %s", code, stderr)
	}
	if !strings.HasSuffix(stdout, "left: clean\n") {
		t.Errorf("stdout = %q; want trailing %q", stdout, "left: clean")
	}

	remote := t.TempDir()
	gittest.Git(ctx, t, remote, "init", "-q", "--bare")
	gittest.Git(ctx, t, dir, "remote", "add", "origin", remote)
	gittest.Git(ctx, t, dir, "push", "-q", "-u", "origin", "main")
	for _, n := range []string{"b.txt", "c.txt", "d.txt", "e.txt"} {
		gittest.Write(t, dir, n, "x\n")
	}
	gittest.Write(t, dir, "a.txt", "2\n")
	stdout, stderr, code = runApp(t, "-C", dir, "commit", "-m", "feat(p): change a", "a.txt")
	if code != exitcode.Success {
		t.Fatalf("commit = %v; stderr: %s", code, stderr)
	}
	const want = "left: 4 dirty (b.txt, c.txt, d.txt, …) · 1 ahead of origin/main\n"
	if !strings.HasSuffix(stdout, want) {
		t.Errorf("stdout = %q; want trailing %q", stdout, want)
	}
}

// TestRun_CommitMessageFileResolvesFromInvocationDir pins -F's path rule:
// git resolves it against the directory it runs in, which for rgit is the
// repository root, so a bare relative name read a different file than
// `git commit -F` in the same directory would -- silently committing the
// wrong message whenever a same-named file exists at the root. The path is
// the caller's, named where the caller stands.
func TestRun_CommitMessageFileResolvesFromInvocationDir(t *testing.T) {
	dir := chdirTempRepo(t)
	writeAppFile(t, dir, "sub/a.go", "package sub\n\nfunc A() int {\n\treturn 1\n}\n")
	writeAppFile(t, dir, "m.txt", "chore: root message\n\nRoot body.\n")
	writeAppFile(t, dir, "sub/m.txt", "chore: sub message\n\nSub body.\n")
	t.Chdir(filepath.Join(dir, "sub"))

	_, stderr, code := runApp(t, "commit", "-F", "m.txt", "a.go")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Equals(gitOut(t, dir, "log", "-1", "--format=%s"), "chore: sub message\n"))
}

func TestCollapseRepeats(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"a\na\nb\n":                 "a\nb\n",
		"sum\n  ok\nsum\n  ok\nz\n": "sum\n  ok\nsum\n  ok\nz\n",
		"a\nb\na\n":                 "a\nb\na\n",
		"":                          "",
	} {
		if got := string(collapseRepeats([]byte(in))); got != want {
			t.Errorf("collapseRepeats(%q) = %q; want %q", in, got, want)
		}
	}
}

// TestCommitDryRunNeedsNoMessage pins that a preview takes no message, as git commit --dry-run.
func TestCommitDryRunNeedsNoMessage(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "new.txt", "hello\n")
	var stdout, stderr strings.Builder
	if code := runCommit(t.Context(), dir, []string{"--dry-run", "new.txt"}, &stdout, &stderr); code != exitcode.Success {
		t.Fatalf("runCommit --dry-run = %v; stderr: %s", code, stderr.String())
	}
}

// TestCommitDryRun_RefusesMissingCommitAndWordsStageOnly pins that a preview fails like the real
// commit on a --fixup commit that does not exist, and says "stage" for --stage-only.
func TestCommitDryRun_RefusesMissingCommitAndWordsStageOnly(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "new.txt", "hello\n")
	var stdout, stderr strings.Builder
	if code := runCommit(t.Context(), dir, []string{"--dry-run", "--fixup=nosuch", "new.txt"}, &stdout, &stderr); code != exitcode.GitFailure {
		t.Fatalf("--fixup=nosuch = %v; want GitFailure; stderr: %s", code, stderr.String())
	}
	stdout.Reset()
	if code := runCommit(t.Context(), dir, []string{"--dry-run", "--stage-only", "new.txt"}, &stdout, &stderr); code != exitcode.Success || !strings.Contains(stdout.String(), "Would stage:") {
		t.Fatalf("--stage-only dry run = %v; stdout: %s", code, stdout.String())
	}
}

// TestCommit_FailedGitCommitPrintsFatalOnce pins that git's stderr is not relayed beside the error that carries it.
func TestCommit_FailedGitCommitPrintsFatalOnce(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "new.txt", "hello\n")
	var stdout, stderr strings.Builder
	if code := runCommit(t.Context(), dir, []string{"-F", "nosuchfile", "new.txt"}, &stdout, &stderr); code != exitcode.GitFailure {
		t.Fatalf("-F nosuchfile = %v; stderr: %s", code, stderr.String())
	}
	if n := strings.Count(stderr.String(), "could not read log file"); n != 1 {
		t.Fatalf("fatal line printed %d times; stderr: %s", n, stderr.String())
	}
}

// TestCommit_DirectoryTargetStagesUntrackedFiles pins that a directory (dotdir included) stages its
// untracked files as git add would, beside its tracked edits, and leaves ignored files out.
func TestCommit_DirectoryTargetStagesUntrackedFiles(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "t/old.txt", "one\n", "init")
	gittest.Write(t, dir, ".gitignore", "*.log\n")
	gittest.Git(t.Context(), t, dir, "add", ".gitignore")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "chore: ignore")
	gittest.Write(t, dir, "t/old.txt", "two\n")
	gittest.Write(t, dir, "crates/x/f.rs", "a\n")
	gittest.Write(t, dir, ".cargo/config.toml", "b\n")
	gittest.Write(t, dir, ".cargo/skip.log", "c\n")
	if _, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: dirs", "t", "crates", ".cargo"); code != exitcode.Success {
		t.Fatalf("code = %v stderr = %q", code, stderr)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "status", "--porcelain")); got != "" {
		t.Errorf("status = %q; want clean (ignored files hidden)", got)
	}
	if got := gitOut(t, dir, "ls-files"); !strings.Contains(got, "crates/x/f.rs") || !strings.Contains(got, ".cargo/config.toml") || strings.Contains(got, "skip.log") {
		t.Errorf("ls-files = %q", got)
	}
}

// TestCommit_MissingPathspecStaysGitAddsRefusal pins that a path matching nothing is git add's own
// fatal error, not a clean "nothing to commit".
func TestCommit_MissingPathspecStaysGitAddsRefusal(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "init")
	_, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: x", "--", "nosuch")
	if code != exitcode.GitFailure || !strings.Contains(stderr, "nosuch") {
		t.Errorf("code = %v stderr = %q; want GitFailure naming nosuch", code, stderr)
	}
}

func TestCommit_StageOnlyResolvesUnmergedPathMatchingHEAD(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir, _ := gittest.RepoWithFile(ctx, t, "f", "a\n", "chore: base")
	base := strings.TrimSpace(gittest.Git(ctx, t, dir, "rev-parse", "HEAD"))

	gittest.Git(ctx, t, dir, "checkout", "-b", "upstream")
	gittest.Write(t, dir, "f", "a\nb\n")
	gittest.Commit(ctx, t, dir, "chore: upstream")

	gittest.Git(ctx, t, dir, "checkout", "-b", "topic", base)
	gittest.Write(t, dir, "f", "a\nB\n")
	gittest.Commit(ctx, t, dir, "chore: topic")

	gittest.Git(ctx, t, dir, "checkout", "upstream")
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "merge", "topic") //nolint:gosec // fixed test arguments; the conflict is by design
	if err := cmd.Run(); err == nil {
		t.Fatal("git merge topic succeeded; want an unmerged path")
	}
	gittest.Write(t, dir, "f", "a\nb\n")
	if got := gittest.Git(ctx, t, dir, "ls-files", "-u", "--", "f"); got == "" {
		t.Fatal("git ls-files -u f is empty; want conflict stages before rgit")
	}

	var stdout, stderr strings.Builder
	code := runCommit(ctx, dir, []string{"--stage-only", "f"}, &stdout, &stderr)
	if code != exitcode.Success {
		t.Fatalf("runCommit --stage-only f = %v; stderr: %s", code, stderr.String())
	}
	if got := gittest.Git(ctx, t, dir, "ls-files", "-u", "--", "f"); got != "" {
		t.Errorf("git ls-files -u f = %q; want resolved index", got)
	}
	if got := gittest.Git(ctx, t, dir, "show", ":f"); got != "a\nb\n" {
		t.Errorf("git show :f = %q; want the resolved worktree content", got)
	}
}

// TestCommit_RepoRootDotStagesTrackedFilesOnly pins that "." follows the directory rule: an untracked file stays untracked.
func TestCommit_RepoRootDotStagesTrackedFilesOnly(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "d/f.txt", "one\n", "init")
	gittest.Write(t, dir, "d/f.txt", "two\n")
	gittest.Write(t, dir, "d/new.txt", "secret\n")
	if _, stderr, code := runApp(t, "-C", dir, "commit", "-m", "chore: edit", "."); code != exitcode.Success {
		t.Fatalf("code = %v stderr = %q", code, stderr)
	}
	if got := gitOut(t, dir, "status", "--porcelain"); !strings.Contains(got, "?? d/new.txt") {
		t.Errorf("status = %q; want d/new.txt still untracked", got)
	}
}

// TestCommit_DanglingSymlinkPositionalClassifies pins that a dangling link is a path in the worktree.
func TestCommit_DanglingSymlinkPositionalClassifies(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "init")
	if err := os.Symlink("nonexistent-target", filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "link"); code != exitcode.Success {
		t.Errorf("code = %v stderr = %q; want the link previewed", code, stderr)
	}
}

// TestRunCommit_ProbesHeadOnce pins that a commit's only --quiet rev-parse is
// the race check: the private index reads HEAD and its tree in one call and
// the plan reuses that answer. Before: 3 calls.
func TestRunCommit_ProbesHeadOnce(t *testing.T) {
	dir, _ := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "chore: init")
	gittest.Write(t, dir, "a.txt", "a\nb\n")
	bin, countFile := gittest.CountingGit(t, "--quiet")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, stderr, code := runApp(t, "-C", dir, "commit", "-q", "-m", "feat: b", "a.txt")
	if code != exitcode.Success {
		t.Fatalf("code = %v stderr = %q", code, stderr)
	}
	info, err := os.Stat(countFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 1 {
		t.Errorf("rev-parse --quiet ran %d times; want 1", info.Size())
	}
}

// TestEmitLeftPorcelainReadsNoRepoState pins that -q and --porcelain, which print no "left:" line,
// spend no git process on the remaining-state read.
func TestEmitLeftPorcelainReadsNoRepoState(t *testing.T) {
	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "init")
	bin, countFile := gittest.CountingGit(t, "")
	t.Setenv("PATH", bin)

	var stdout, stderr strings.Builder
	code := emitLeft(t.Context(), gitx.New(dir), &stdout, &stderr, leftPorcelain, "", nil)
	if code != exitcode.Success || stdout.Len() != 0 {
		t.Fatalf("code = %v stdout = %q", code, stdout.String())
	}
	if _, err := os.Stat(countFile); err == nil {
		t.Error("emitLeft in porcelain mode ran git")
	}
}
