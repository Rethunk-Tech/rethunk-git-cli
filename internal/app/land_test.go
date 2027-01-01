package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

func TestLandSummaryWording(t *testing.T) {
	t.Parallel()
	if got := summaryPushed("/r", "abc"); got != "/r: pushed abc" {
		t.Errorf("summaryPushed = %q", got)
	}
	if got := summarySkippedAlreadyUpstream("/r"); got != "/r: skipped (already upstream)" {
		t.Errorf("summarySkippedAlreadyUpstream = %q", got)
	}
	if got := summaryPR("/r", "https://example/pr/1", "queued"); got != "/r: PR https://example/pr/1 (queued)" {
		t.Errorf("summaryPR queued = %q", got)
	}
	if got := summaryPR("/r", "https://example/pr/1", "auto-merge"); got != "/r: PR https://example/pr/1 (auto-merge)" {
		t.Errorf("summaryPR auto-merge = %q", got)
	}
	if got := summaryPR("/r", "https://example/pr/1", "merged"); got != "/r: PR https://example/pr/1 (merged)" {
		t.Errorf("summaryPR merged = %q", got)
	}
}

func TestLandSummaryRed(t *testing.T) {
	t.Parallel()
	logPath := filepath.Join(t.TempDir(), "gate.log")
	if err := os.WriteFile(logPath, []byte("ok pkg\n\n--- FAIL: TestFoo (0.01s)\nFAIL\nFAIL\tpkg\t0.02s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bosun := "exit status 1\n────\nsummary: (done in 51.56 seconds)\n✗ gates (48.03 seconds)\nerror: failed to push some refs ...\n"
	cases := []struct {
		name, repo, out, want string
	}{
		{
			name: "lefthook summary box",
			repo: "bosun",
			out:  bosun,
			want: "bosun: red (gates | error: failed to push some refs ...)",
		},
		{
			name: "gate verdict",
			repo: "bosun",
			out: "────\nsummary: (done in 51.56 seconds)\n✗ gates (48.03 seconds)\ngate: failed: go test -race -short ./... -> " +
				logPath + "\nerror: failed to push some refs ...\n",
			want: "bosun: red (go test -race -short ./... | --- FAIL: TestFoo (0.01s) | FAIL | FAIL\tpkg\t0.02s)",
		},
		{
			name: "plain git rejection",
			repo: "repo",
			out: "Enumerating objects: 5, done.\nTo github.com:org/repo.git\n" +
				" ! [rejected] main -> main (non-fast-forward)\n" +
				"error: failed to push some refs to 'origin'\n" +
				"hint: Updates were rejected\nhint: git pull before pushing again\n",
			want: "repo: red (To github.com:org/repo.git | ! [rejected] main -> main (non-fast-forward) | " +
				"error: failed to push some refs to 'origin' | hint: Updates were rejected | " +
				"hint: git pull before pushing again)",
		},
		{
			name: "ANSI coloured lefthook",
			repo: "bosun",
			out:  "\x1b[31mexit status 1\x1b[0m\n\x1b[90m────\x1b[0m\nsummary: (done in 51.56 seconds)\n\x1b[31m✗ gates (48.03 seconds)\x1b[0m\n\x1b[1;31merror: failed to push some refs ...\x1b[0m\n",
			want: "bosun: red (gates | error: failed to push some refs ...)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := summaryRed(tc.repo, tc.out); got != tc.want {
				t.Errorf("summaryRed = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestLandJudgePRState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		info prInfo
		want string
	}{
		{prInfo{State: "MERGED"}, "merged"},
		{prInfo{Merged: true}, "merged"},
		{prInfo{State: "OPEN", HasQueue: true}, "queued"},
		{prInfo{State: "OPEN", HasAutoMerge: true}, "auto-merge"},
		{prInfo{State: "OPEN", HasQueue: true, HasAutoMerge: true}, "queued"},
		{prInfo{State: "OPEN"}, ""},
	}
	for _, tc := range cases {
		if got := judgePRState(tc.info); got != tc.want {
			t.Errorf("judgePRState(%+v) = %q; want %q", tc.info, got, tc.want)
		}
	}
}

func TestLandRuleDetection(t *testing.T) {
	t.Parallel()
	types := parseRuleTypes("pull_request\nmerge_queue\n")
	need, mq := rulesNeedPR(types)
	if !need || !mq {
		t.Errorf("line types need=%v mq=%v; want both true", need, mq)
	}
	need, mq = rulesNeedPR(parseRuleTypes("required_signatures\n"))
	if need || mq {
		t.Errorf("unrelated types need=%v mq=%v; want both false", need, mq)
	}
}

func TestLandAlreadyUpstream(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "local\n")
	gittest.Commit(t.Context(), t, dir, "local patch")
	sha := gittest.Head(t.Context(), t, dir)

	other := gittest.Clone(t.Context(), t, bare)
	gitOut(t, other, "remote", "add", "local", dir)
	gitOut(t, other, "fetch", "-q", "local")
	// Distinct committer from the fixture identity so the cherry-pick
	// cannot share SHA with dir's HEAD in the same second.
	gitOut(t, other, "-c", "user.email=other@test", "cherry-pick", sha)
	gitOut(t, other, "push", "origin", "HEAD")

	d := testLandDeps(t)
	res := landOne(dir, d)
	if res.Kind != landSkipped {
		t.Fatalf("kind = %v lines=%v; want skipped", res.Kind, res.Lines)
	}
	if len(res.Lines) != 1 || res.Lines[0] != dir+": skipped (already upstream)" {
		t.Errorf("lines = %v", res.Lines)
	}
}

func TestLandPushedLocalBare(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")

	d, stdout, _ := landDepsOut(t)
	code := landRepos(t.Context(), []string{dir}, false, false, d)
	if code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	want := dir + ": pushed " + gittest.Head(t.Context(), t, dir) + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q; want %q", stdout.String(), want)
	}
	assertNoFleetTouch(t, d)
}

func TestLandPlainGate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		gate     func(dir string) (string, error)
		wantCode exitcode.Code
		pushed   bool
		line     string
	}{
		{"green", func(string) (string, error) { return "", nil }, exitcode.Success, true, ": pushed "},
		{"red", func(string) (string, error) {
			return "gate: failed: unit -> /x.log\n", errors.New("exit 1")
		}, 1, false, ": red (gate failed: unit; log "},
		{"gate leaves untracked file", func(dir string) (string, error) {
			gittest.Write(t, dir, "coverage.out", "x\n")
			return "", nil
		}, 1, false, "untracked files appeared during the gate (coverage.out)"},
		{"moved", func(dir string) (string, error) {
			gittest.Write(t, dir, "more.txt", "m\n")
			gitOut(t, dir, "add", "more.txt")
			gitOut(t, dir, "commit", "-q", "-m", "during")
			return "", nil
		}, 1, false, "HEAD moved during the gate; nothing pushed, re-run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, bare := repoWithOrigin(t)
			gittest.Write(t, dir, "ahead.txt", "x\n")
			gittest.Commit(t.Context(), t, dir, "ahead")
			before := gittest.Head(t.Context(), t, bare)
			d, stdout, _ := landDepsOut(t)
			d.gate = func(dir string) (string, error) { return c.gate(dir) }
			code := landRepos(t.Context(), []string{dir}, false, false, d)
			if code != c.wantCode || !strings.Contains(stdout.String(), c.line) {
				t.Fatalf("code = %v stdout=%q; want %v with %q", code, stdout.String(), c.wantCode, c.line)
			}
			if after := gittest.Head(t.Context(), t, bare); (after != before) != c.pushed {
				t.Errorf("origin moved = %v; want %v", after != before, c.pushed)
			}
		})
	}
}

// TestLandSkipsUmbrellaWhenSubmoduleRepoRed pins that an umbrella repo is not pushed
// while a repo it may point into failed its gate.
func TestLandSkipsUmbrellaWhenSubmoduleRepoRed(t *testing.T) {
	t.Parallel()
	sub, _ := repoWithOrigin(t)
	umb, umbBare := repoWithOrigin(t)
	gittest.Write(t, umb, ".gitmodules", "")
	gittest.Commit(t.Context(), t, umb, "umbrella")
	gittest.Write(t, sub, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, sub, "ahead")
	before := gittest.Head(t.Context(), t, umbBare)

	d, stdout, _ := landDepsOut(t)
	d.gate = func(dir string) (string, error) {
		if dir == sub {
			return "gate: failed: unit -> /x.log\n", errors.New("exit 1")
		}
		return "", nil
	}
	if code := landRepos(t.Context(), []string{umb, sub}, false, false, d); code != 1 {
		t.Fatalf("code = %v stdout=%q; want 1", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), umb+": skipped (a submodule repo is red)") {
		t.Errorf("stdout = %q", stdout.String())
	}
	if after := gittest.Head(t.Context(), t, umbBare); after != before {
		t.Errorf("umbrella origin moved to %s", after)
	}
}

func TestLandInstallAfterDirectPush(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo test-bin > installed.marker\n\t@echo test-bin\n")
	gittest.Commit(t.Context(), t, dir, "add install")

	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--install")
	out := stdout.String()
	if !strings.Contains(out, dir+": pushed ") {
		t.Errorf("stdout = %q", out)
	}
	if !strings.Contains(out, dir+": installed test-bin\n") {
		t.Errorf("missing installed line: %q", out)
	}
	body, err := os.ReadFile(filepath.Join(dir, "installed.marker"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "test-bin\n" {
		t.Errorf("marker = %q", body)
	}
}

// Not parallel: it sets the environment a calling make would leave behind.
func TestMakeInstallIgnoresACallingMake(t *testing.T) {
	t.Setenv("MAKELEVEL", "1")
	t.Setenv("MAKEFLAGS", "w")
	dir := t.TempDir()
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo test-bin\n")
	out, err := runMakeInstall(t.Context(), dir)
	if err != nil || out != "test-bin\n" {
		t.Fatalf("out = %q err = %v", out, err)
	}
}

func TestLandInstallSkipsWithoutMakefile(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")

	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--install")
	if !strings.Contains(stdout.String(), dir+": skipped (no Makefile)\n") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestLandInstallSkipsWithoutTarget(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "Makefile", "all:\n\t@true\n")
	gittest.Commit(t.Context(), t, dir, "makefile without install")

	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--install")
	if !strings.Contains(stdout.String(), dir+": skipped (no install target)\n") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestLandInstallFailureExit5(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo boom\n\t@false\n")
	gittest.Commit(t.Context(), t, dir, "add failing install")

	d, stdout, _ := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--install"}, d)
	if code != 5 {
		t.Fatalf("code = %v stdout=%q; want 5", code, stdout.String())
	}
	out := stdout.String()
	if !strings.Contains(out, dir+": pushed ") {
		t.Errorf("stdout = %q", out)
	}
	if strings.Contains(out, ": installed ") {
		t.Errorf("printed installed on failure: %q", out)
	}
	if !strings.Contains(out, "boom") && !strings.Contains(out, "Error") {
		t.Errorf("missing failing tail: %q", out)
	}
}

func TestLandInstallSkipsPR(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo test-bin > installed.marker\n\t@echo test-bin\n")
	gittest.Commit(t.Context(), t, dir, "ahead")

	d, _ := prDepsWithGH(t, dir, bare, &fakeGH{
		rules:  []string{"pull_request"},
		squash: true,
		url:    "https://github.com/acme/demo/pull/4",
		number: 4,
		prs:    []prInfo{{State: "OPEN", HasAutoMerge: true, URL: "https://github.com/acme/demo/pull/4"}},
	})
	var stdout strings.Builder
	d.stdout = &stdout
	runLandOK(t, d, dir, "--install")
	if _, err := os.Stat(filepath.Join(dir, "installed.marker")); !os.IsNotExist(err) {
		t.Errorf("PR route ran install: %v", err)
	}
	if strings.Contains(stdout.String(), "installed ") {
		t.Errorf("PR route printed install: %q", stdout.String())
	}
}

func TestFastForwardDefaultFastForwardsCleanDefault(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	originTip := pushToOrigin(t, bare, "merged.txt", "from-pr\n", "merged via pr")
	localBefore := gittest.Head(t.Context(), t, dir)
	if localBefore == originTip {
		t.Fatal("origin did not advance past the local default")
	}

	d := testLandDeps(t)
	fastForwardDefaultAfterMerge(dir, "main", d)
	got := gittest.Head(t.Context(), t, dir)
	if got != originTip {
		t.Errorf("local HEAD = %s; want origin tip %s", got, originTip)
	}
}

func TestFastForwardDefaultLeavesDirtyDefault(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "merged.txt", "from-pr\n", "merged via pr")
	before := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "base.txt", "dirty\n")

	d, _, stderr := landDepsOut(t)
	fastForwardDefaultAfterMerge(dir, "main", d)
	got := gittest.Head(t.Context(), t, dir)
	if got != before {
		t.Errorf("dirty HEAD moved %s -> %s", before, got)
	}
	body, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "dirty\n" {
		t.Errorf("dirty worktree = %q", body)
	}
	if !strings.Contains(stderr.String(), "dirty tracked files") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestLandPRViaRules(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")

	d, gh := prDepsWithGH(t, dir, bare, &fakeGH{
		rules:    []string{"pull_request"},
		squash:   true,
		url:      "https://github.com/acme/demo/pull/4",
		number:   4,
		plainErr: errors.New("required status checks are expected"),
		prs:      []prInfo{{State: "OPEN", HasAutoMerge: true, URL: "https://github.com/acme/demo/pull/4"}},
	})
	var stdout strings.Builder
	d.stdout = &stdout
	code := landRepos(t.Context(), []string{dir}, false, false, d)
	if code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	out := stdout.String()
	if !strings.Contains(out, dir+": PR https://github.com/acme/demo/pull/4 (auto-merge)") {
		t.Errorf("stdout = %q", out)
	}
	if strings.Contains(out, "watching") {
		t.Errorf("land still announces a watcher: %q", out)
	}
	if len(gh.merges) != 2 || gh.merges[0] != "plain:--squash" || gh.merges[1] != "auto:--squash" {
		t.Errorf("merges = %#v; want plain:--squash then auto:--squash", gh.merges)
	}
	assertNoFleetTouch(t, d)
	if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "--abbrev-ref", "HEAD")); got != "main" {
		t.Errorf("HEAD = %q; want main after reset --keep", got)
	}
	if refs := gitOut(t, dir, "for-each-ref", "--format=%(refname)", "refs/heads/land", "refs/remotes/*/land"); strings.TrimSpace(refs) != "" {
		t.Errorf("land refs left behind: %q", refs)
	}
}

// A plain merge that succeeds has merged or queued the PR; --auto would be a
// second gh call that changes nothing.
func TestLandPRViaRules_PlainMergeSkipsAuto(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")

	d, gh := prDepsWithGH(t, dir, bare, &fakeGH{
		rules:  []string{"pull_request"},
		squash: true,
		url:    "https://github.com/acme/demo/pull/4",
		number: 4,
		prs:    []prInfo{{State: "MERGED", URL: "https://github.com/acme/demo/pull/4"}},
	})
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != exitcode.Success {
		t.Fatalf("code = %v", code)
	}
	if len(gh.merges) != 1 || gh.merges[0] != "plain:--squash" {
		t.Errorf("merges = %#v; want plain:--squash alone", gh.merges)
	}
}

// A failed PR-route push must still remove the local land/ branch.
func TestLandPRViaRules_FailedPushRemovesBranch(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	fakeGitHubOrigin(t, dir, filepath.Join(t.TempDir(), "missing.git"))
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d := testLandDeps(t)
	d.gh = &fakeGH{rules: []string{"pull_request"}, squash: true}
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != exitcode.LandRed {
		t.Fatalf("code = %v; want LandRed", code)
	}
	if refs := gitOut(t, dir, "for-each-ref", "--format=%(refname)", "refs/heads/land"); strings.TrimSpace(refs) != "" {
		t.Errorf("land branch left behind: %q", refs)
	}
}

func TestLandBranchRulesFollowUpstreamPushURL(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gitOut(t, dir, "remote", "add", "up", bare)
	gitOut(t, dir, "remote", "set-url", "--push", "up", "git@github.com:acme/pushed.git")
	gitOut(t, dir, "config", "branch.main.remote", "up")
	gitOut(t, dir, "remote", "set-url", "origin", "git@github.com:acme/other.git")
	featWorktree(t, dir)
	d, _, _ := landDepsOut(t)
	gh := &fakeGH{}
	d.gh = gh
	runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
	if len(gh.ruleSlugs) == 0 || gh.ruleSlugs[0] != "acme/pushed" {
		t.Errorf("rules looked up for %v; want acme/pushed", gh.ruleSlugs)
	}
}

// Every gh PR command names the land destination's repo: the upstream remote's slug, not origin's.
func TestLandPRCommandsNameDestinationRepo(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch=%v", branch), func(t *testing.T) {
			t.Parallel()
			dir, bare := repoWithOrigin(t)
			gitOut(t, dir, "remote", "rename", "origin", "up")
			gitOut(t, dir, "remote", "add", "origin", "git@github.com:acme/origin.git")
			gitOut(t, dir, "remote", "set-url", "up", "git@github.com:acme/up.git")
			gitOut(t, dir, "remote", "set-url", "--push", "up", bare)
			d, _, stderr := landDepsOut(t)
			gh := &fakeGH{rules: []string{"pull_request"}, url: "https://github.com/acme/up/pull/1"}
			d.gh = gh
			if branch {
				featWorktree(t, dir)
				runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
			} else {
				gittest.Write(t, dir, "ahead.txt", "x\n")
				gittest.Commit(t.Context(), t, dir, "ahead")
				runLandWith(t.Context(), dir, nil, d)
			}
			if len(gh.prSlugs) == 0 {
				t.Fatalf("no PR command ran; stderr=%q", stderr.String())
			}
			for _, s := range gh.prSlugs {
				if s != "acme/up" {
					t.Errorf("PR command slugs = %v; want all acme/up", gh.prSlugs)
					break
				}
			}
		})
	}
}

func TestFFLandBranchMergesGatedShaNotMovedBranch(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt, gated := featWorktree(t, dir)
	gittest.Write(t, wt, "late.txt", "late\n")
	gittest.Commit(t.Context(), t, wt, "after the gate")
	d, _, _ := landDepsOut(t)
	prep := landBranchPrep{repo: dir, branch: "feat", def: "main", wt: wt, gated: strings.TrimSpace(gated)}
	if code := ffLandBranch(prep, true, d); code != exitcode.Success {
		t.Fatalf("code = %v", code)
	}
	if got := gittest.Head(t.Context(), t, dir); got != prep.gated {
		t.Errorf("main = %s; want the gated %s", got, prep.gated)
	}
}

// A hung child is killed at its bound, so the caller holding rgit-land.lock gets control back.
func TestLandChildTimeoutKillsHungChild(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nsleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldTimeout, oldDelay := childTimeout, childWaitDelay
	// The stub's sleep outlives sh and holds the pipe, so the wait delay is on the path too.
	childTimeout, childWaitDelay = 200*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { childTimeout, childWaitDelay = oldTimeout, oldDelay })
	start := time.Now()
	out, err := runGH(t.Context(), "", "api", "x")
	if err == nil {
		t.Fatal("hung gh returned success")
	}
	if want := "gh exceeded the 200ms land limit; killed"; err.Error() != want || !strings.Contains(out, want) {
		t.Errorf("err = %v out = %q; want both to name the limit", err, out)
	}
	wrapped := fmt.Errorf("gate wrote no result file: %w", &landLimitError{name: "gate", limit: 30 * time.Minute})
	if names, _ := redGateNames("/r", "partial output\n", "/log", wrapped, testLandDeps(t)); names != "gate exceeded the 30m land limit; killed" {
		t.Errorf("red gate names = %q; want the limit named", names)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("hung gh held the caller for %v", took)
	}
}

func TestLandParseBranchReposSpellings(t *testing.T) {
	t.Parallel()
	wantBranches := []string{"A", "B", "C"}
	check := func(args, wantRepos []string) {
		t.Helper()
		var stdout, stderr strings.Builder
		d := defaultLandDeps(t.Context(), &stdout, &stderr)
		p, code := parseLandArgs("", args, &d)
		if p.help || code != exitcode.Success {
			t.Fatalf("%v: help=%v code=%v stderr=%q", args, p.help, code, stderr.String())
		}
		if !slices.Equal(p.branches, wantBranches) || !slices.Equal(p.repos, wantRepos) {
			t.Errorf("%v: branches=%q repos=%q; want %q %q", args, p.branches, p.repos, wantBranches, wantRepos)
		}
	}
	check([]string{"--branch", "A", "B", "C", "--repos", "DIR"}, []string{"DIR"})
	check([]string{"--repos", "DIR", "--branch", "A", "B", "C"}, []string{"DIR"})
	check([]string{"--branch", "A", "--branch", "B", "--branch", "C"}, []string{"."})

	var stderr strings.Builder
	d := defaultLandDeps(t.Context(), io.Discard, &stderr)
	p, code := parseLandArgs("", []string{"--repos", "r1", "r2", "--branch", "A"}, &d)
	if code != exitcode.Success {
		t.Fatalf("two-repo parse code=%v stderr=%q", code, stderr.String())
	}
	stderr.Reset()
	if c := landDispatch(t.Context(), p.repos, p.branches, false, false, false, d); c != exitcode.InvalidUsage {
		t.Errorf("two-repo dispatch=%v; want InvalidUsage", c)
	}
	got := stderr.String()
	if !strings.Contains(got, "r1") || !strings.Contains(got, "r2") || !strings.Contains(got, "--branch lands one repo") {
		t.Errorf("stderr=%q; want the two repos named", got)
	}
}

func TestLandJobsFlag(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--jobs"}, {"--jobs", "0"}, {"--jobs", "-2"}, {"--jobs", "x"}} {
		var stdout, stderr strings.Builder
		if code := runLand(t.Context(), "", args, &stdout, &stderr); code != exitcode.InvalidUsage {
			t.Errorf("%v: code = %v; want %v", args, code, exitcode.InvalidUsage)
		}
	}
	var stdout, stderr strings.Builder
	d := defaultLandDeps(t.Context(), &stdout, &stderr)
	if code := runLandWith(t.Context(), "", []string{"--jobs", "3", "--help"}, d); code != exitcode.Success {
		t.Errorf("--jobs 3: code = %v; stderr %q", code, stderr.String())
	}
}

// Every parsed flag must reach the help text, the completion constant and the docs.
func TestLandFlagsReachHelpCompletionDocs(t *testing.T) {
	t.Parallel()
	usage, err := os.ReadFile("../../docs/USAGE.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range landFlags {
		if !strings.Contains(landHelp, "  "+f.name) {
			t.Errorf("%s missing from land help", f.name)
		}
		if !tokenSet(rgitLandFlags)[f.name] {
			t.Errorf("%s missing from rgitLandFlags", f.name)
		}
		if !strings.Contains(string(usage), f.name) {
			t.Errorf("%s missing from docs/USAGE.md", f.name)
		}
	}
}

func TestLandHelp(t *testing.T) {
	t.Parallel()
	var stdout, stderr strings.Builder
	code := runLand(t.Context(), "", []string{"--help"}, &stdout, &stderr)
	if code != exitcode.Success {
		t.Fatalf("code = %v", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "usage: rgit land") {
		t.Errorf("stdout = %q", out)
	}
	if !strings.Contains(out, "--branch") {
		t.Errorf("help missing --branch: %q", out)
	}
	if !strings.Contains(out, "--install") {
		t.Errorf("help missing --install: %q", out)
	}
}

func TestLandBranchCleanMainFFPush(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, tip := featWorktree(t, dir)

	d, _, _ := landDepsOut(t)
	out := runLandOK(t, d, dir, "--branch", "feat", "--push")
	if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--pretty=%s")); got != "feat" {
		t.Errorf("origin subject = %q", got)
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err == nil {
		t.Error("clean-main left branch feat")
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("clean-main left worktree: %v", err)
	}
	if !strings.Contains(out, "removed worktree "+wt+"\n") {
		t.Errorf("missing worktree removal: %q", out)
	}
	if !strings.Contains(out, "deleted branch feat\n") {
		t.Errorf("missing branch deletion: %q", out)
	}
	last := lastNonEmptyLine(out)
	got := strings.Fields(last)
	if len(got) != 5 || got[0] != dir || got[1] != "feat" || got[2] != tip || got[4] != "direct" {
		t.Errorf("summary = %q", last)
	}
	if !strings.Contains(got[3], "land-branch") {
		t.Errorf("gate log path = %q", got[3])
	}
	assertNoFleetTouch(t, d)
}

// ignoredWorktree adds a pre-existing worktree for branch feat with one commit and an ignored node_modules.
func ignoredWorktree(t *testing.T, dir string) string {
	t.Helper()
	wt, _ := featWorktree(t, dir)
	gittest.Write(t, wt, ".gitignore", "node_modules/\n")
	gittest.Commit(t.Context(), t, wt, "ignore")
	gittest.Write(t, wt, "node_modules/x.js", "s\n")
	return wt
}

func TestLandBranchRemovesWorktreeWithOnlyIgnoredFiles(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt := ignoredWorktree(t, dir)
	d, _, stderr := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat", "--push")
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("worktree kept: %v stderr=%q", err, stderr.String())
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err == nil {
		t.Error("branch feat kept")
	}
}

func TestLandBranchLockedWorktree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason, wantErr string
		removed               bool
	}{
		{"agent lock clean", "claude agent agent-x (pid 1 start 2)", "", true},
		{"other lock", "held by hand", "lock reason: held by hand", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := repoWithOrigin(t)
			wt, _ := featWorktree(t, dir)
			gitOut(t, dir, "worktree", "lock", "--reason", tc.reason, wt)
			d, _, stderr := landDepsOut(t)
			runLandOK(t, d, dir, "--branch", "feat", "--push")
			_, statErr := os.Stat(wt)
			_, brErr := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat")
			if tc.removed != os.IsNotExist(statErr) || tc.removed != (brErr != nil) {
				t.Errorf("removed=%v want %v; branch err=%v stderr=%q", os.IsNotExist(statErr), tc.removed, brErr, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantErr) {
				t.Errorf("stderr = %q, want %q", stderr.String(), tc.wantErr)
			}
		})
	}
}

func TestLandBranchKeepWorktreeFlag(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt := ignoredWorktree(t, dir)
	d, _, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat", "--push", "--keep-worktree")
	if _, err := os.Stat(filepath.Join(wt, "node_modules", "x.js")); err != nil {
		t.Errorf("worktree removed: %v", err)
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err != nil {
		t.Error("branch feat deleted")
	}
}

func TestLandWorktreeBlocker(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt := ignoredWorktree(t, dir)
	d := testLandDeps(t)
	def := strings.TrimSpace(gitOut(t, dir, "rev-parse", "--abbrev-ref", "HEAD"))
	prep := landBranchPrep{repo: dir, branch: "feat", def: def, wt: wt}

	if got := landWorktreeBlocker(prep, d); !strings.Contains(got, "not an ancestor") {
		t.Errorf("unmerged: %q", got)
	}
	gitOut(t, dir, "merge", "-q", "--ff-only", "feat")
	if got := landWorktreeBlocker(prep, d); got != "" {
		t.Errorf("ignored only: %q", got)
	}
	gittest.Write(t, wt, "new.txt", "n\n")
	if got := landWorktreeBlocker(prep, d); !strings.Contains(got, "new.txt") {
		t.Errorf("untracked: %q", got)
	}
	_ = os.Remove(filepath.Join(wt, "new.txt"))
	gittest.Write(t, wt, "feat.txt", "changed\n")
	if got := landWorktreeBlocker(prep, d); !strings.Contains(got, "feat.txt") {
		t.Errorf("tracked: %q", got)
	}
	gitOut(t, wt, "stash", "-q")
	if got := landWorktreeBlocker(prep, d); !strings.Contains(got, "stash@{0}") {
		t.Errorf("stash: %q", got)
	}
	gitOut(t, wt, "stash", "drop", "-q")
	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	cmd.Dir = wt
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if got := landWorktreeBlocker(prep, d); !strings.Contains(got, "process "+strconv.Itoa(cmd.Process.Pid)+" (sleep)") {
		t.Errorf("cwd: %q", got)
	}
}

func TestLandBranchLocalLeavesOrigin(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, tip := featWorktree(t, dir)
	originBefore := gittest.Head(t.Context(), t, bare)

	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat")
	if got := gittest.Head(t.Context(), t, bare); got != originBefore {
		t.Errorf("origin HEAD = %s; want %s", got, originBefore)
	}
	if got := gittest.Head(t.Context(), t, dir); got != tip {
		t.Errorf("local default = %s; want %s", got, tip)
	}
	last := lastNonEmptyLine(stdout.String())
	got := strings.Fields(last)
	if len(got) != 5 || got[0] != dir || got[1] != "feat" || got[2] != tip || got[4] != "local" {
		t.Errorf("summary = %q", last)
	}
	if !strings.Contains(got[3], "land-branch") {
		t.Errorf("gate log path = %q", got[3])
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("worktree %s still present: %v", wt, err)
	}
	if out := gitOut(t, dir, "branch", "--list", "feat"); strings.TrimSpace(out) != "" {
		t.Errorf("branch feat still present: %q", out)
	}
}

func TestLandBranchDirtyMainLeavesMain(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, _ := featWorktree(t, dir)
	before := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "base.txt", "base\ndirty\n")

	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat", "--push")
	if got := gittest.Head(t.Context(), t, dir); got != before {
		t.Errorf("dirty main moved HEAD %s -> %s", before, got)
	}
	body, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "base\ndirty\n" {
		t.Errorf("dirty main worktree = %q", body)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--pretty=%s")); got != "feat" {
		t.Errorf("origin subject = %q", got)
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err == nil {
		t.Error("dirty-main left branch feat")
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("dirty-main left worktree: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "removed worktree "+wt+"\n") {
		t.Errorf("missing worktree removal: %q", out)
	}
	if !strings.Contains(out, "deleted branch feat\n") {
		t.Errorf("missing branch deletion: %q", out)
	}
	last := lastNonEmptyLine(out)
	if !strings.HasSuffix(last, " direct") {
		t.Errorf("summary = %q", last)
	}
}

func TestLandBranchesTwoShareOneGate(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	var wts [2]string
	for i, n := range []string{"a", "b"} {
		wts[i], _ = branchWorktree(t, dir, n, n+".txt", n+"\n")
	}
	d, _, _ := landDepsOut(t)
	gates := 0
	d.gate = func(string) (string, error) { gates++; return "", nil }
	runLandOK(t, d, dir, "--branch", "a", "--branch", "b")
	if gates != 1 {
		t.Errorf("gate ran %d times; want 1", gates)
	}
	for _, f := range []string{"a.txt", "b.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s not merged: %v", f, err)
		}
	}
	for i, n := range []string{"a", "b"} {
		if _, err := os.Stat(wts[i]); !os.IsNotExist(err) {
			t.Errorf("worktree %s still present", wts[i])
		}
		if out := gitOut(t, dir, "branch", "--list", n); strings.TrimSpace(out) != "" {
			t.Errorf("branch %s still present", n)
		}
	}
}

func TestLandBranchesRedGateRestoresTips(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	tips := map[string]string{}
	for _, name := range []string{"a", "b", "c"} {
		_, tip := branchWorktree(t, dir, name, name+".txt", name+"\n")
		tips[name] = tip
	}
	gittest.Write(t, dir, "main.txt", "main\n")
	gittest.Commit(t.Context(), t, dir, "advance main")
	d, _, stderr := landDepsOut(t)
	d.gate = func(string) (string, error) { return "red", errors.New("red") }
	args := []string{"--branch", "a", "--branch", "b", "--branch", "c"}
	if code := runLandWith(t.Context(), dir, args, d); code != exitcode.LandGateRed {
		t.Fatalf("code = %v stderr=%q", code, stderr.String())
	}
	for name, tip := range tips {
		if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", name)); got != tip {
			t.Errorf("%s moved from %s to %s", name, tip, got)
		}
	}
	d.gate = func(string) (string, error) { return "", nil }
	if code := runLandWith(t.Context(), dir, args, d); code != exitcode.Success {
		t.Fatalf("retry code = %v stderr=%q", code, stderr.String())
	}
}

func TestLandBranchesDefaultMovedDuringGate(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	tips := map[string]string{}
	for _, name := range []string{"a", "b"} {
		_, tip := branchWorktree(t, dir, name, name+".txt", name+"\n")
		tips[name] = tip
	}
	beforeMain := gittest.Head(t.Context(), t, dir)
	d, _, stderr := landDepsOut(t)
	d.gate = func(string) (string, error) {
		gittest.Write(t, dir, "during.txt", "during\n")
		gittest.Commit(t.Context(), t, dir, "during gate")
		return "", nil
	}
	args := []string{"--branch", "a", "--branch", "b"}
	if code := runLandWith(t.Context(), dir, args, d); code != exitcode.LandDefaultMoved {
		t.Fatalf("code = %v stderr=%q", code, stderr.String())
	}
	err := stderr.String()
	if !strings.Contains(err, "during gate") || !strings.Contains(err, "rerun") || !strings.Contains(err, "ungated combination") {
		t.Errorf("stderr = %q", err)
	}
	if got := gittest.Head(t.Context(), t, dir); got == beforeMain {
		t.Error("main did not keep the during-gate commit")
	}
	for name, tip := range tips {
		if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", name)); got != tip {
			t.Errorf("%s moved from %s to %s", name, tip, got)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err == nil {
		t.Error("fast-forwarded an ungated combination")
	}
}

func TestLandBranchesGateIncludesAdvancedMain(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	for _, name := range []string{"a", "b"} {
		branchWorktree(t, dir, name, name+".txt", name+"\n")
	}
	gittest.Write(t, dir, "main.txt", "main\n")
	gittest.Commit(t.Context(), t, dir, "advance main")
	mainTip := gittest.Head(t.Context(), t, dir)
	d, _, stderr := landDepsOut(t)
	d.gate = func(wt string) (string, error) {
		if _, err := d.git.run(wt, "merge-base", "--is-ancestor", mainTip, "HEAD"); err != nil {
			t.Error("gate did not include advanced main")
		}
		return "", nil
	}
	if code := runLandWith(t.Context(), dir, []string{"--branch", "a", "--branch", "b"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stderr=%q", code, stderr.String())
	}
}

func TestLandBranchesConflictLeavesDefault(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	for _, n := range []string{"a", "b"} {
		_, _ = branchWorktree(t, dir, n, "same.txt", n+"\n")
	}
	before := gittest.Head(t.Context(), t, dir)
	d, _, stderr := landDepsOut(t)
	gates := 0
	d.gate = func(string) (string, error) { gates++; return "", nil }
	code := runLandWith(t.Context(), dir, []string{"--branch", "a", "--branch", "b"}, d)
	if code != 2 {
		t.Fatalf("code = %v stderr=%q; want 2", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "b did not land") || gates != 0 {
		t.Errorf("stderr=%q gates=%d", stderr.String(), gates)
	}
	if got := gittest.Head(t.Context(), t, dir); got != before {
		t.Error("conflict moved the default branch")
	}
}

func TestLandBranchConflictExit2(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt, _ := branchWorktree(t, dir, "feat", "base.txt", "branch\n")
	gittest.Write(t, dir, "base.txt", "mainline\n")
	gittest.Commit(t.Context(), t, dir, "mainline")
	before := gittest.Head(t.Context(), t, dir)

	d, stdout, stderr := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
	if code != 2 {
		t.Fatalf("code = %v stdout=%q stderr=%q; want 2", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "conflict: hand to solver") {
		t.Errorf("stderr = %q", stderr.String())
	}
	if got := gittest.Head(t.Context(), t, dir); got != before {
		t.Errorf("conflict moved main")
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err != nil {
		t.Error("conflict deleted branch feat")
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("conflict removed worktree: %v", err)
	}
	gitDir := strings.TrimSpace(gitOut(t, wt, "rev-parse", "--absolute-git-dir"))
	if _, err := os.Stat(filepath.Join(gitDir, "rebase-merge")); err == nil {
		t.Error("conflict left the worktree mid-rebase")
	}
	if st := strings.TrimSpace(gitOut(t, wt, "status", "--short")); st != "" {
		t.Errorf("conflict left the worktree dirty: %q", st)
	}
}

func TestLandBranchRefusesDefaultBranch(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	d, _, stderr := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--branch", "main"}, d)
	if code != exitcode.InvalidUsage || !strings.Contains(stderr.String(), "is the default branch") {
		t.Errorf("code = %v stderr=%q; want InvalidUsage naming the default branch", code, stderr.String())
	}
}

// noHeadRevParse fails `rev-parse HEAD` inside one directory.
type noHeadRevParse struct {
	gitRunner
	in string
}

func (n noHeadRevParse) run(dir string, args ...string) (string, error) {
	if dir == n.in && len(args) == 2 && args[0] == "rev-parse" && args[1] == "HEAD" {
		return "", errors.New("exit status 128")
	}
	return n.gitRunner.run(dir, args...)
}

func TestLandBranchUnresolvableHeadIsGitFailure(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, _ := featWorktree(t, dir)
	originBefore := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main"))
	d, _, stderr := landDepsOut(t)
	d.git = noHeadRevParse{d.git, wt}
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
	if code != exitcode.GitFailure || !strings.Contains(stderr.String(), "cannot resolve HEAD") {
		t.Errorf("code = %v stderr=%q; want GitFailure naming the HEAD step", code, stderr.String())
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); got != originBefore {
		t.Errorf("origin main moved to %s", got)
	}
}

func TestExecGitParsedOutputIgnoresStderrWarning(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	ctx := t.Context()
	dir, _ := gittest.New(ctx, t)
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	gittest.Git(ctx, t, dir, "config", "core.excludesFile", filepath.Join(locked, "ignore"))
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	d := landDeps{git: execGit{}}
	if got, err := untrackedNames(dir, d); err != nil || got != "" {
		t.Errorf("untrackedNames = %q, %v; want none", got, err)
	}
	if len(dirtyTracked(dir, d)) > 0 {
		t.Error("dirtyTracked = true for a clean tree")
	}
}

func TestLandBranchUnrunnableGatePrintsReason(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	featWorktree(t, dir)
	d, _, stderr := landDepsOut(t)
	d.gate = func(string) (string, error) { return "", errors.New("gate: not on PATH") }
	if code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d); code != 3 {
		t.Fatalf("code = %v; want 3", code)
	}
	if !strings.Contains(stderr.String(), "gate: not on PATH") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestLandBranchNonConflictRebaseFailureExit128(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt, _ := branchWorktree(t, dir, "feat", "feat.txt", "branch\n")
	gittest.Write(t, wt, "newm", "untracked\n")
	gittest.Write(t, dir, "newm", "mainline\n")
	gittest.Commit(t.Context(), t, dir, "mainline adds newm")
	d, _, stderr := landDepsOut(t)
	if code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d); code != 128 {
		t.Fatalf("code = %v stderr=%q; want 128", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "conflict:") {
		t.Errorf("reported a conflict: %q", stderr.String())
	}
}

func TestLandBranchRedGateExit3(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, _ := featWorktree(t, dir)
	before := gittest.Head(t.Context(), t, dir)
	originBefore := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main"))

	n := 0
	d, stdout, stderr := landDepsOut(t)
	d.gate = func(string) (string, error) {
		n++
		return "stub-gate-fail\ngate: failed: unit -> /x.log\n", errors.New("exit 1")
	}
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
	if code != 3 {
		t.Fatalf("code = %v stdout=%q stderr=%q; want 3", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "stub-gate-fail") {
		t.Errorf("stderr missing log body: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), filepath.Join(d.cacheHome(), "land-branch")) {
		t.Errorf("stderr missing log path: %q", stderr.String())
	}
	if got := gittest.Head(t.Context(), t, dir); got != before {
		t.Error("red gate moved main")
	}
	if n != 1 {
		t.Errorf("gate ran %d times; want 1", n)
	}
	if _, err := os.Stat(filepath.Join(d.cacheHome(), "land-branch", "flakes.tsv")); err == nil {
		t.Error("flakes.tsv written")
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); got != originBefore {
		t.Errorf("origin main moved to %s", got)
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err != nil {
		t.Error("red gate deleted branch feat")
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("red gate removed worktree: %v", err)
	}
}

func worktreePorcelainPaths(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	for line := range strings.SplitSeq(gitOut(t, dir, "worktree", "list", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, p)
		}
	}
	return paths
}

func extraWorktrees(t *testing.T, dir string) []string {
	t.Helper()
	var extra []string
	for _, p := range worktreePorcelainPaths(t, dir) {
		if p != dir {
			extra = append(extra, p)
		}
	}
	return extra
}

func branchNoWorktree(t *testing.T, dir, branch, file, content string) {
	t.Helper()
	gitOut(t, dir, "checkout", "-q", "-b", branch)
	gittest.Write(t, dir, file, content)
	gittest.Commit(t.Context(), t, dir, branch)
	gitOut(t, dir, "checkout", "-q", "main")
}

func assertBranchKeptNoExtraWorktree(t *testing.T, dir, branch string, d landDeps) {
	t.Helper()
	if extra := extraWorktrees(t, dir); len(extra) != 0 {
		t.Errorf("extra worktrees after failed land: %q", extra)
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		t.Errorf("failed land deleted branch %s", branch)
	}
}

func TestLandCreatedWorktreeRemovedOnRedGate(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	branchNoWorktree(t, dir, "feat", "feat.txt", "feat\n")
	d, _, stderr := landDepsOut(t)
	d.gate = func(string) (string, error) {
		return "stub-gate-fail\n", errors.New("exit 1")
	}
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat"}, d)
	if code != 3 {
		t.Fatalf("code = %v stderr=%q; want 3", code, stderr.String())
	}
	assertBranchKeptNoExtraWorktree(t, dir, "feat", d)
}

func TestLandCreatedWorktreeRemovedOnRebaseConflict(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	branchNoWorktree(t, dir, "feat", "base.txt", "branch\n")
	gittest.Write(t, dir, "base.txt", "mainline\n")
	gittest.Commit(t.Context(), t, dir, "mainline")
	d, _, stderr := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat"}, d)
	if code != 2 {
		t.Fatalf("code = %v stderr=%q; want 2", code, stderr.String())
	}
	assertBranchKeptNoExtraWorktree(t, dir, "feat", d)
}

func TestLandExistingWorktreeKeptOnRedGate(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt, _ := featWorktree(t, dir)
	d, _, stderr := landDepsOut(t)
	d.gate = func(string) (string, error) {
		return "stub-gate-fail\n", errors.New("exit 1")
	}
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat"}, d)
	if code != 3 {
		t.Fatalf("code = %v stderr=%q; want 3", code, stderr.String())
	}
	extra := extraWorktrees(t, dir)
	if len(extra) != 1 || extra[0] != wt {
		t.Errorf("worktrees = %q; want only %s", extra, wt)
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err != nil {
		t.Error("red gate deleted branch feat")
	}
}

func TestLandBranchesCreatedWorktreesRemovedOnRedGate(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	branchNoWorktree(t, dir, "a", "a.txt", "a\n")
	branchNoWorktree(t, dir, "b", "b.txt", "b\n")
	d, _, stderr := landDepsOut(t)
	d.gate = func(string) (string, error) {
		return "stub-gate-fail\n", errors.New("exit 1")
	}
	code := runLandWith(t.Context(), dir, []string{"--branch", "a", "--branch", "b"}, d)
	if code != 3 {
		t.Fatalf("code = %v stderr=%q; want 3", code, stderr.String())
	}
	assertBranchKeptNoExtraWorktree(t, dir, "a", d)
	assertBranchKeptNoExtraWorktree(t, dir, "b", d)
}

func TestLandBranchesCreatedWorktreesRemovedOnChainConflict(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	branchNoWorktree(t, dir, "a", "same.txt", "a\n")
	branchNoWorktree(t, dir, "b", "same.txt", "b\n")
	d, _, stderr := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--branch", "a", "--branch", "b"}, d)
	if code != 2 {
		t.Fatalf("code = %v stderr=%q; want 2", code, stderr.String())
	}
	assertBranchKeptNoExtraWorktree(t, dir, "a", d)
	assertBranchKeptNoExtraWorktree(t, dir, "b", d)
}

func TestLandBranchDirtyWorktreeLeavesBoth(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, _ := featWorktree(t, dir)
	gittest.Write(t, wt, "scratch.txt", "untracked\n")

	d, stdout, stderr := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
	if code != exitcode.LandSkipped {
		t.Fatalf("code = %v stdout=%q stderr=%q; want LandSkipped", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "untracked files (scratch.txt)") {
		t.Errorf("stderr = %q; want the untracked file named", stderr.String())
	}
	if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--pretty=%s")); got == "feat" {
		t.Error("feat was pushed past an untracked file in its worktree")
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err != nil {
		t.Error("dirty worktree deleted branch feat")
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("dirty worktree removed worktree: %v", err)
	}
	if strings.Contains(stdout.String(), "removed worktree") || strings.Contains(stdout.String(), "deleted branch") {
		t.Errorf("dirty worktree printed removal: %q", stdout.String())
	}
}

func TestLandBranchRedPushLeavesBoth(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt, _ := featWorktree(t, dir)
	gitOut(t, dir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))

	d, stdout, stderr := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push", "--json"}, d)
	if code != exitcode.LandRed {
		t.Fatalf("code = %v stdout=%q stderr=%q; want LandRed", code, stdout.String(), stderr.String())
	}
	var got landBranchJSON
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil {
		t.Fatalf("stdout = %q (%v)", stdout.String(), err)
	}
	if got.Code != int(code) || got.Log == "" {
		t.Errorf("object = %+v; want the red code and the gate log", got)
	}
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err != nil {
		t.Error("red push deleted branch feat")
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("red push removed worktree: %v", err)
	}
}

func TestLandBranchQueuedPRLeavesBoth(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, _ := featWorktree(t, dir)

	d, _ := prDepsWithGH(t, dir, bare, &fakeGH{
		rules:  []string{"merge_queue"},
		url:    "https://github.com/acme/demo/pull/4",
		number: 4,
		prs:    []prInfo{{State: "OPEN", HasQueue: true, URL: "https://github.com/acme/demo/pull/4"}},
	})
	var stdout strings.Builder
	d.stdout = &stdout
	runLandOK(t, d, dir, "--branch", "feat", "--push")
	if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err != nil {
		t.Error("queued PR deleted branch feat")
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("queued PR removed worktree: %v", err)
	}
	if strings.Contains(stdout.String(), "removed worktree") || strings.Contains(stdout.String(), "deleted branch") {
		t.Errorf("queued PR printed removal: %q", stdout.String())
	}
	last := lastNonEmptyLine(stdout.String())
	if !strings.HasSuffix(last, " queue") {
		t.Errorf("summary = %q", last)
	}
}

func TestGateLandBranchLinksIgnoredEnvLocal(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, ".gitignore", ".env.local\n")
	gittest.Commit(t.Context(), t, dir, "ignore env.local")
	envDir := filepath.Join(dir, "apps", "web")
	if err := os.MkdirAll(envDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, ".env.local"), []byte("NEXT_PUBLIC_SITE_URL=https://example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	gitOut(t, dir, "worktree", "add", "-b", "feat", wt)

	d := testLandDeps(t)
	d.gate = func(gateDir string) (string, error) {
		if _, err := os.ReadFile(filepath.Join(gateDir, "apps", "web", ".env.local")); err != nil {
			return "missing env", err
		}
		return "ok\n", nil
	}
	prep := landBranchPrep{repo: dir, branch: "feat", def: "main", wt: wt}
	if _, code := gateLandBranch(prep, d); code != exitcode.Success {
		t.Fatalf("code = %v; want success", code)
	}
	if _, err := os.Lstat(filepath.Join(wt, "apps", "web", ".env.local")); !os.IsNotExist(err) {
		t.Errorf("env link still present: %v", err)
	}
}

func TestGateLandBranchLeavesExistingEnvLocal(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, ".gitignore", ".env.local\n")
	gittest.Commit(t.Context(), t, dir, "ignore env.local")
	if err := os.MkdirAll(filepath.Join(dir, "apps", "web"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "apps", "web", ".env.local"), []byte("from-main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	gitOut(t, dir, "worktree", "add", "-b", "feat", wt)
	if err := os.MkdirAll(filepath.Join(wt, "apps", "web"), 0o750); err != nil {
		t.Fatal(err)
	}
	wtEnv := filepath.Join(wt, "apps", "web", ".env.local")
	if err := os.WriteFile(wtEnv, []byte("from-worktree\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	d := testLandDeps(t)
	d.gate = func(gateDir string) (string, error) {
		body, err := os.ReadFile(filepath.Join(gateDir, "apps", "web", ".env.local"))
		if err != nil {
			return "missing env", err
		}
		if string(body) != "from-worktree\n" {
			return "replaced", errors.New("replaced")
		}
		return "ok\n", nil
	}
	prep := landBranchPrep{repo: dir, branch: "feat", def: "main", wt: wt}
	if _, code := gateLandBranch(prep, d); code != exitcode.Success {
		t.Fatalf("code = %v; want success", code)
	}
	fi, err := os.Lstat(wtEnv)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Error("existing worktree env file was replaced with a symlink")
	}
	body, err := os.ReadFile(wtEnv)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "from-worktree\n" {
		t.Error("existing worktree env file contents changed")
	}
}

func TestGHCLIBranchRuleTypes(t *testing.T) {
	t.Parallel()
	var got []string
	g := &ghCLI{runFn: func(dir string, args ...string) (string, error) {
		if dir != "" {
			t.Errorf("dir = %q; want empty", dir)
		}
		got = args
		return "pull_request\nmerge_queue\n", nil
	}}
	types, err := g.branchRuleTypes("acme/demo", "main")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(types, ",") != "pull_request,merge_queue" {
		t.Errorf("types = %v", types)
	}
	want := []string{"api", "repos/acme/demo/rules/branches/main", "-q", ".[].type"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("argv = %#v; want %#v", got, want)
	}
	g.runFn = func(string, ...string) (string, error) { return "", errors.New("gh down") }
	if _, err := g.branchRuleTypes("acme/demo", "main"); err == nil {
		t.Error("error not propagated")
	}
	g.runFn = func(string, ...string) (string, error) {
		return `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature.","status":"403"}`, errors.New("exit status 1")
	}
	if types, err := g.branchRuleTypes("acme/demo", "main"); err != nil || types != nil {
		t.Errorf("plan-unavailable 403 = %v, %v; want no rules, no error", types, err)
	}
}

func TestGHCLIMergeFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ out, flag string }{{"true", "squashMergeAllowed"}, {"true", "mergeCommitAllowed"}} {
		var got []string
		g := &ghCLI{runFn: func(_ string, args ...string) (string, error) {
			got = args
			return tc.out + "\n", nil
		}}
		check := g.squashMergeAllowed
		if tc.flag == "mergeCommitAllowed" {
			check = g.mergeCommitAllowed
		}
		ok, err := check("acme/demo")
		if err != nil || !ok {
			t.Errorf("%s = %v, %v; want true", tc.flag, ok, err)
		}
		want := []string{"repo", "view", "acme/demo", "--json", tc.flag, "-q", "." + tc.flag}
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("argv = %#v; want %#v", got, want)
		}
		g.runFn = func(string, ...string) (string, error) { return "", errors.New("gh down") }
		if _, err := check("acme/demo"); err == nil {
			t.Errorf("%s error not propagated", tc.flag)
		}
	}
}

func TestGHCLICreatePR(t *testing.T) {
	t.Parallel()
	var got []string
	g := &ghCLI{runFn: func(dir string, args ...string) (string, error) {
		if dir != "/src/r" {
			t.Errorf("dir = %q", dir)
		}
		got = args
		return "Creating pull request\nhttps://github.com/acme/demo/pull/4\n", nil
	}}
	url, err := g.createPR("/src/r", "o/r", "land/x", "- subject")
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://github.com/acme/demo/pull/4" {
		t.Errorf("url = %q", url)
	}
	want := []string{"pr", "create", "-R", "o/r", "--fill", "--head", "land/x", "--body", "- subject"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("argv = %#v; want %#v", got, want)
	}
	g.runFn = func(string, ...string) (string, error) { return "  boom  \n", errors.New("exit 1") }
	if _, err := g.createPR("/src/r", "o/r", "land/x", ""); err == nil || err.Error() != "boom" {
		t.Errorf("err = %v; want boom", err)
	}
}

func TestGHCLIMergePRandNumber(t *testing.T) {
	t.Parallel()
	cases := []struct {
		auto     bool
		strategy string
		want     []string
	}{
		{false, "", []string{"pr", "merge", "land/x", "-R", "o/r"}},
		{true, "", []string{"pr", "merge", "land/x", "-R", "o/r", "--auto"}},
		{true, "--squash", []string{"pr", "merge", "land/x", "-R", "o/r", "--auto", "--squash"}},
		{false, "--merge", []string{"pr", "merge", "land/x", "-R", "o/r", "--merge"}},
	}
	for _, tc := range cases {
		var got []string
		g := &ghCLI{runFn: func(_ string, args ...string) (string, error) {
			got = args
			return "", nil
		}}
		_ = g.mergePR("/src/r", "o/r", "land/x", tc.auto, tc.strategy)
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Errorf("argv = %#v; want %#v", got, tc.want)
		}
	}

	var got []string
	g := &ghCLI{runFn: func(_ string, args ...string) (string, error) {
		got = args
		return "42\n", nil
	}}
	n, err := g.prNumber("/src/r", "o/r", "land/x")
	if err != nil || n != 42 {
		t.Errorf("prNumber = %d, %v; want 42", n, err)
	}
	want := []string{"pr", "view", "land/x", "-R", "o/r", "--json", "number", "-q", ".number"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("argv = %#v; want %#v", got, want)
	}
	g.runFn = func(string, ...string) (string, error) { return "", errors.New("no pr") }
	if _, err := g.prNumber("/src/r", "o/r", "land/x"); err == nil {
		t.Error("run error not propagated")
	}
	g.runFn = func(string, ...string) (string, error) { return "not-a-number", nil }
	if _, err := g.prNumber("/src/r", "o/r", "land/x"); err == nil {
		t.Error("atoi error not propagated")
	}
}

func TestGHCLIPullRequestAndWorkflow(t *testing.T) {
	t.Parallel()
	var got []string
	g := &ghCLI{runFn: func(_ string, args ...string) (string, error) {
		got = args
		return `{"state":"OPEN","url":"u","auto":true,"queue":false,"sha":"s"}`, nil
	}}
	info, err := g.pullRequest("acme", "demo", 7)
	if err != nil {
		t.Fatal(err)
	}
	if info.State != "OPEN" || info.URL != "u" || !info.HasAutoMerge || info.MergeSHA != "s" {
		t.Errorf("info = %+v", info)
	}
	want := []string{
		"api", "graphql", "-f",
		`query={repository(owner:"acme",name:"demo"){pullRequest(number:7){state url autoMergeRequest{enabledAt} mergeQueueEntry{state} mergeCommit{oid}}}}`,
		"-q", `.data.repository.pullRequest | {state: .state, url: .url, auto: (.autoMergeRequest != null), queue: (.mergeQueueEntry != null), sha: .mergeCommit.oid}`,
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("argv = %#v; want %#v", got, want)
	}
	g.runFn = func(string, ...string) (string, error) { return "", errors.New("graphql down") }
	if _, err := g.pullRequest("acme", "demo", 7); err == nil {
		t.Error("pullRequest error not propagated")
	}
}

func TestCacheHome(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "/xdg/cache")
	if got := cacheHome(); got != "/xdg/cache" {
		t.Errorf("cacheHome = %q; want the XDG override", got)
	}
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	got := cacheHome()
	t.Cleanup(func() { _ = os.RemoveAll(got) })
	info, err := os.Lstat(got)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || filepath.Dir(got) != filepath.Clean(os.TempDir()) ||
		!strings.HasPrefix(filepath.Base(got), "rgit-cache-") || got == filepath.Join(os.TempDir(), "rgit-cache-") {
		t.Errorf("cacheHome without HOME = %q (%v, %v); want a private per-process temp dir", got, info, err)
	}
	if again := cacheHome(); again != got {
		t.Errorf("second cacheHome = %q; want the same dir %q", again, got)
	}
}

func TestLandRootsRelativeRepos(t *testing.T) {
	t.Parallel()
	d, stdout, _ := landDepsOut(t)
	base := filepath.Join(t.TempDir(), "work")
	git := &fakeGitRunner{respond: func(string, []string) (string, error) { return "", errors.New("no repo") }}
	d.git = git
	if code := runLandWith(t.Context(), base, []string{"one", "two"}, d); code != exitcode.LandSkipped {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	one, two := filepath.Join(base, "one"), filepath.Join(base, "two")
	// Each repo is probed once by the pin scan, then once by the land.
	want := []string{one, two, one, two}
	if strings.Join(git.dirs, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("dirs = %#v; want %#v", git.dirs, want)
	}
	for _, r := range []string{one, two} {
		if !strings.Contains(stdout.String(), r+": skipped (not a git repo)\n") {
			t.Errorf("stdout missing %q: %q", r, stdout.String())
		}
	}
}

func TestLandOneSkipReasons(t *testing.T) {
	t.Parallel()
	d := testLandDeps(t)

	loose := t.TempDir()
	if res := landOne(loose, d); res.Kind != landSkipped || res.Lines[0] != loose+": skipped (not a git repo)" {
		t.Errorf("loose dir = %+v", res)
	}

	dirty, _ := repoWithOrigin(t)
	gittest.Write(t, dirty, "base.txt", "changed\n")
	if res := landOne(dirty, d); res.Kind != landSkipped || res.Lines[0] != dirty+": skipped (dirty tracked files: base.txt)" {
		t.Errorf("dirty repo = %+v", res)
	}

	noUpstream, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "base")
	if res := landOne(noUpstream, d); res.Kind != landSkipped || res.Lines[0] != noUpstream+": skipped (no upstream)" {
		t.Errorf("no upstream = %+v", res)
	}

	even, _ := repoWithOrigin(t)
	if res := landOne(even, d); res.Kind != landSkipped || res.Lines[0] != even+": skipped (not ahead)" {
		t.Errorf("not ahead = %+v", res)
	}

	feature, _ := repoWithOrigin(t)
	gitOut(t, feature, "checkout", "-q", "-b", "feat")
	if res := landOne(feature, d); res.Kind != landSkipped || res.Lines[0] != feature+": skipped (on feat, not main)" {
		t.Errorf("feature branch = %+v", res)
	}
}

func TestLandOneNotesUnqueuedPR(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	fakeGitHubOrigin(t, dir, bare)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")

	d := testLandDeps(t)
	d.gh = &fakeGH{
		rules: []string{"pull_request"},
		url:   "https://github.com/acme/demo/pull/4",
		prs:   []prInfo{{State: "OPEN", URL: "https://github.com/acme/demo/pull/4"}},
	}
	res := landOne(dir, d)
	if res.Kind != landPR {
		t.Fatalf("kind = %v lines=%v", res.Kind, res.Lines)
	}
	want := dir + ": note: PR open but neither queued nor set to auto-merge"
	if len(res.Lines) == 0 || res.Lines[0] != want {
		t.Errorf("lines = %#v; want first %q", res.Lines, want)
	}
	if !res.NotEnqueued || landExit(false, false, false, res.NotEnqueued) != exitcode.LandNotEnqueued {
		t.Errorf("NotEnqueued = %v", res.NotEnqueued)
	}
	if n := strings.TrimSpace(gitOut(t, dir, "rev-list", "--count", "origin/main..HEAD")); n != "1" {
		t.Errorf("unqueued PR still reset main: %s commits ahead", n)
	}
}

func fakeGitHubOrigin(t *testing.T, dir, push string) {
	t.Helper()
	gitOut(t, dir, "remote", "set-url", "origin", "git@github.com:acme/demo.git")
	gitOut(t, dir, "remote", "set-url", "--push", "origin", push)
}

func prRouteDeps(t *testing.T, dir, bare string) (landDeps, *fakeGH) {
	t.Helper()
	return prDepsWithGH(t, dir, bare, &fakeGH{
		rules: []string{"pull_request"},
		url:   "https://github.com/acme/demo/pull/4",
		prs:   []prInfo{{State: "OPEN", HasAutoMerge: true, URL: "https://github.com/acme/demo/pull/4"}},
	})
}

func prDepsWithGH(t *testing.T, dir, bare string, gh *fakeGH) (landDeps, *fakeGH) {
	t.Helper()
	fakeGitHubOrigin(t, dir, bare)
	d, _, _ := landDepsOut(t)
	d.gh = gh
	return d, gh
}

func TestLandOnePRRouteKeepsSiblingCommit(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, f := prRouteDeps(t, dir, bare)
	f.number = 4
	f.onCreate = func() {
		gittest.Write(t, dir, "sib.txt", "s\n")
		gittest.Commit(t.Context(), t, dir, "sibling")
	}
	res := landOne(dir, d)
	if res.Kind != landPR {
		t.Fatalf("kind = %v lines=%v", res.Kind, res.Lines)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "log", "-1", "--pretty=%s")); got != "sibling" {
		t.Errorf("sibling commit dropped, HEAD = %q", got)
	}
	if got := strings.Join(res.Lines, "\n"); !strings.Contains(got, "warning: HEAD moved since the PR was opened; local branch not reset") {
		t.Errorf("lines = %q; want the HEAD-moved warning", got)
	}
}

func TestLandOnePRRouteReportsFailedReset(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "base.txt", "ahead\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, f := prRouteDeps(t, dir, bare)
	f.number = 4
	f.onCreate = func() { gittest.Write(t, dir, "base.txt", "sibling edit\n") }
	res := landOne(dir, d)
	if res.Kind != landPR {
		t.Fatalf("kind = %v lines=%v", res.Kind, res.Lines)
	}
	if got := strings.Join(res.Lines, "\n"); !strings.Contains(got, dir+": warning: local main not reset (") || !strings.Contains(got, "git reset --keep origin/main") {
		t.Errorf("lines = %q; want a not-reset warning", got)
	}
}

func TestLandOnePushesGatedCommit(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	gated := gittest.Head(t.Context(), t, dir)
	d := testLandDeps(t)
	f := &fakeGH{onRules: func() {
		gittest.Write(t, dir, "bad.txt", "b\n")
		gittest.Commit(t.Context(), t, dir, "ungated")
	}}
	d.gh = f
	fakeGitHubOrigin(t, dir, bare)
	res := landOne(dir, d)
	if res.Kind != landPushed || res.SHA != gated {
		t.Fatalf("kind = %v sha = %q want %q lines=%v", res.Kind, res.SHA, gated, res.Lines)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); got != gated {
		t.Errorf("origin main = %s, want gated %s", got, gated)
	}
}

func TestLandInstallSkipsDirtyTracked(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo installed\n")
	gittest.Commit(t.Context(), t, dir, "add install")
	gittest.Write(t, dir, "base.txt", "changed\n")

	d, stdout, _ := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--install"}, d)
	if code != exitcode.LandSkipped {
		t.Fatalf("code = %v stdout=%q; a dirty skip needs action", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), dir+": skipped (dirty tracked files: base.txt)\n") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestInstallOneSkipsDirtyTracked(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(".PHONY: install\ninstall:\n\t@echo installed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, dir, "base.txt", "changed\n")

	d, stdout, _ := landDepsOut(t)
	if failed := installOne(t.Context(), dir, d); failed {
		t.Error("dirty tracked repo reported a failed install")
	}
	if !strings.Contains(stdout.String(), dir+": skipped (dirty tracked files: base.txt)\n") {
		t.Errorf("stdout = %q", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "base.txt")); err != nil {
		t.Errorf("installOne removed the dirty file: %v", err)
	}
}

func TestInstallOneQuietFailure(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("recipe kills make with a POSIX signal")
	}
	dir, _ := repoWithOrigin(t)
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(".PHONY: install\ninstall:\n\t@kill -9 $$PPID\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	d, stdout, _ := landDepsOut(t)
	if failed := installOne(t.Context(), dir, d); !failed {
		t.Fatal("make install killed by a signal not reported as failed")
	}
	out := strings.TrimSpace(stdout.String())
	if !strings.HasPrefix(out, dir+": ") || !strings.Contains(out, "signal") {
		t.Errorf("stdout = %q; want %s: <signal error>", out, dir)
	}
}

func TestRunGHRunsInDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gh is a shell script")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "gh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\npwd\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	work := t.TempDir()
	out, err := runGH(t.Context(), work, "repo", "view")
	if err != nil {
		t.Fatalf("runGH: %v out=%q", err, out)
	}
	if strings.TrimSpace(out) != work {
		t.Errorf("runGH ran in %q; want %q", strings.TrimSpace(out), work)
	}
	if _, err := runGH(t.Context(), filepath.Join(work, "absent"), "repo", "view"); err == nil {
		t.Error("runGH in a missing dir: want error")
	}
}

func TestPrepareLandBranchWorktreeAddFailure(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gitOut(t, dir, "branch", "feat")
	if err := os.WriteFile(filepath.Join(dir, ".git", "worktrees"), []byte("not a dir\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	d, stdout, stderr := landDepsOut(t)
	if code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d); code != exitcode.GitFailure {
		t.Fatalf("code = %v stdout=%q stderr=%q; want 128", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "error: ") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestIsIgnoredEnvName(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		".env":           true,
		".env.local":     true,
		".env.dev.local": true,
		".env..local":    false,
		".env.dev":       false,
		".envrc":         false,
		"env.local":      false,
	}
	for name, want := range cases {
		if got := isIgnoredEnvName(name); got != want {
			t.Errorf("isIgnoredEnvName(%q) = %v; want %v", name, got, want)
		}
	}
}

func TestDefaultBranchFallbacks(t *testing.T) {
	t.Parallel()
	d := testLandDeps(t)
	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "base")
	if got, ok := defaultBranchChecked(dir, d); !ok || got != "main" {
		t.Errorf("defaultBranchChecked on main = %q,%v", got, ok)
	}
	gitOut(t, dir, "branch", "-M", "master")
	if got, ok := defaultBranchChecked(dir, d); !ok || got != "master" {
		t.Errorf("defaultBranchChecked on master = %q,%v", got, ok)
	}
	gitOut(t, dir, "branch", "-M", "trunk")
	gitOut(t, dir, "checkout", "-q", "--detach")
	if got, ok := defaultBranchChecked(dir, d); ok || got != "" {
		t.Errorf("defaultBranchChecked detached without main or master = %q,%v", got, ok)
	}
}

func TestLandUnknownDefaultBranchSkips(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "base")
	gitOut(t, dir, "branch", "-M", "trunk")
	// Detached, so the main checkout names no branch either.
	gitOut(t, dir, "checkout", "-q", "--detach")
	d, stdout, _ := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--no-gate"}, d)
	if code != exitcode.LandSkipped || !strings.Contains(stdout.String(), "skipped (cannot determine default branch)") {
		t.Errorf("code = %v stdout = %q", code, stdout.String())
	}
}

func TestLastNLinesTail(t *testing.T) {
	t.Parallel()
	if got := tail("a\nb\nc\n", 2); strings.Join(got, ",") != "b,c" {
		t.Errorf("tail tail = %v", got)
	}
	if got := tail("a\nb\nc\n", 9); strings.Join(got, ",") != "a,b,c" {
		t.Errorf("tail all = %v", got)
	}
	if got := tail("\n", 2); got != nil {
		t.Errorf("tail blank = %v", got)
	}
}

func TestMergeStrategyOrder(t *testing.T) {
	t.Parallel()
	d := testLandDeps(t)
	d.gh = &fakeGH{squash: true, merge: true}
	if got := mergeStrategy("acme/demo", d); got != "--squash" {
		t.Errorf("mergeStrategy = %q; want --squash", got)
	}
	d.gh = &fakeGH{merge: true}
	if got := mergeStrategy("acme/demo", d); got != "--merge" {
		t.Errorf("mergeStrategy = %q; want --merge", got)
	}
	d.gh = &fakeGH{}
	if got := mergeStrategy("acme/demo", d); got != "--rebase" {
		t.Errorf("mergeStrategy = %q; want --rebase", got)
	}
}

func TestSlugFromOriginForms(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"git@github.com:acme/demo.git":                  "acme/demo",
		"git@github.com:acme/demo":                      "acme/demo",
		"https://github.com/acme/demo.git":              "acme/demo",
		"http://github.com":                             "",
		"ssh://git@github.com/o/r":                      "o/r",
		"ssh://git@github.com:22/o/r.git":               "o/r",
		"https://user@github.com/o/r":                   "o/r",
		"https://x-access-token:tok@github.com/o/r.git": "o/r",
		"https://example.com/acme/demo":                 "",
		"ssh://git.example.com/acme/demo":               "",
		"git@ssh.dev.azure.com:v3/org/proj/repo":        "",
		"https://dev.azure.com/org/proj/_git/repo":      "",
		"git@gitlab.com:owner/repo.git":                 "",
		"/local/checkout/demo.git":                      "",
		"":                                              "",
	}
	for origin, want := range cases {
		if got := slugFromOrigin(origin); got != want {
			t.Errorf("slugFromOrigin(%q) = %q; want %q", origin, got, want)
		}
	}
}

func TestParsePRQueryJSON(t *testing.T) {
	t.Parallel()
	info := parsePRQuery(`{"state":"CLOSED","url":"u","auto":false,"queue":true,"sha":""}`)
	if !info.Closed || info.Merged || !info.HasQueue || info.URL != "u" {
		t.Errorf("closed info = %+v", info)
	}
	info = parsePRQuery(`{"state":"MERGED","sha":"abc"}`)
	if !info.Merged || info.MergeSHA != "abc" {
		t.Errorf("merged info = %+v", info)
	}
	if info := parsePRQuery(`{"url":"u"}`); info != (prInfo{}) {
		t.Errorf("stateless json = %+v; want empty", info)
	}
}

func TestSummaryPREmptyState(t *testing.T) {
	t.Parallel()
	if got := summaryPR("/r", "https://example/pr/1", ""); got != "/r: PR https://example/pr/1" {
		t.Errorf("summaryPR empty state = %q", got)
	}
}

func TestGateVerdictsBlankVerdict(t *testing.T) {
	t.Parallel()
	cmds, logs := gateVerdicts("gate: FAIL\n  \n")
	if len(cmds) != 0 || len(logs) != 0 {
		t.Errorf("cmds = %#v logs = %#v; want none", cmds, logs)
	}
	cmds, _ = gateVerdicts("gate: FAIL go test ./... (1.20s)\n")
	if len(cmds) != 1 || cmds[0] != "go test ./..." {
		t.Errorf("cmds = %#v; want the timing stripped", cmds)
	}
}

type fakeGitRunner struct {
	mu      sync.Mutex
	dirs    []string
	respond func(dir string, args []string) (string, error)
}

func (f *fakeGitRunner) run(dir string, args ...string) (string, error) {
	f.mu.Lock()
	f.dirs = append(f.dirs, dir)
	f.mu.Unlock()
	return f.respond(dir, args)
}

func TestLandArgNames(t *testing.T) {
	t.Parallel()
	d, stdout, stderr := landDepsOut(t)
	d.git = &fakeGitRunner{respond: func(string, []string) (string, error) { return "", errors.New("no repo") }}
	absent := filepath.Join(t.TempDir(), "absent")
	if code := runLandWith(withJSONFlag(t.Context(), true), absent, []string{"--json"}, d); code != exitcode.LandSkipped {
		t.Errorf("--json = %v stderr=%q", code, stderr.String())
	}
	var jr landJSON
	if err := json.Unmarshal([]byte(stdout.String()), &jr); err != nil {
		t.Fatalf("json output = %q: %v", stdout.String(), err)
	}
	if len(jr.Repos) != 1 || jr.Repos[0].Status != "skipped" {
		t.Errorf("json = %+v", jr)
	}
	for _, args := range [][]string{{"--repos"}, {"--json", "--repos"}} {
		stderr.Reset()
		if code := runLandWith(t.Context(), absent, args, d); code != exitcode.InvalidUsage {
			t.Errorf("%v code = %v; want InvalidUsage", args, code)
		}
		if !strings.Contains(stderr.String(), "--repos needs a directory") {
			t.Errorf("%v stderr = %q", args, stderr.String())
		}
	}
	stderr.Reset()
	if code := runLandWith(t.Context(), absent, []string{"--bogus"}, d); code != exitcode.InvalidUsage {
		t.Errorf("unknown flag code = %v; want InvalidUsage", code)
	}
	if !strings.Contains(stderr.String(), `unrecognized argument "--bogus"`) {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestLandPushNeedsBranch(t *testing.T) {
	t.Parallel()
	d, _, stderr := landDepsOut(t)
	if code := runLandWith(t.Context(), "", []string{"--push"}, d); code != exitcode.InvalidUsage {
		t.Errorf("code = %v; want InvalidUsage", code)
	}
	if !strings.Contains(stderr.String(), "--push needs --branch") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestLandFlagsNeedValues(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--sha", "--branch"} {
		d, _, stderr := landDepsOut(t)
		if code := runLandWith(t.Context(), "", []string{flag}, d); code != exitcode.InvalidUsage {
			t.Errorf("%s alone code = %v; want InvalidUsage", flag, code)
		}
		if !strings.Contains(stderr.String(), flag+" needs") {
			t.Errorf("%s stderr = %q", flag, stderr.String())
		}
	}
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

type fakeGH struct {
	rules    []string
	rulesErr error
	squash   bool
	merge    bool
	url      string
	err      error
	number   int
	prs      []prInfo
	pi       int
	merges   []string
	plainErr error // a plain merge refused, as for pending required checks
	bodies   []string
	prErr    error
	// onRules and onCreate run mid-land, where a concurrent session could commit.
	onRules, onCreate func()
	ruleSlugs         []string
	prSlugs           []string
}

func (f *fakeGH) branchRuleTypes(slug, _ string) ([]string, error) {
	f.ruleSlugs = append(f.ruleSlugs, slug)
	if f.onRules != nil {
		f.onRules()
	}
	return f.rules, f.rulesErr
}
func (f *fakeGH) squashMergeAllowed(string) (bool, error) { return f.squash, nil }
func (f *fakeGH) mergeCommitAllowed(string) (bool, error) { return f.merge, nil }
func (f *fakeGH) createPR(_, slug, _, body string) (string, error) {
	f.prSlugs = append(f.prSlugs, slug)
	f.bodies = append(f.bodies, body)
	if f.onCreate != nil {
		f.onCreate()
	}
	if f.err != nil {
		return "", f.err
	}
	return f.url, nil
}

func (f *fakeGH) mergePR(_, slug, _ string, auto bool, strategy string) error {
	f.prSlugs = append(f.prSlugs, slug)
	if auto {
		f.merges = append(f.merges, "auto:"+strategy)
	} else {
		f.merges = append(f.merges, "plain:"+strategy)
		return f.plainErr
	}
	return nil
}

func (f *fakeGH) prNumber(_, slug, _ string) (int, error) {
	f.prSlugs = append(f.prSlugs, slug)
	return f.number, nil
}

func (f *fakeGH) pullRequest(string, string, int) (prInfo, error) {
	if f.prErr != nil {
		return prInfo{}, f.prErr
	}
	if len(f.prs) == 0 {
		return prInfo{}, nil
	}
	if f.pi < len(f.prs) {
		info := f.prs[f.pi]
		f.pi++
		return info, nil
	}
	return f.prs[len(f.prs)-1], nil
}

func testLandDeps(t *testing.T) landDeps {
	t.Helper()
	cache := t.TempDir()
	d := defaultLandDeps(t.Context(), &strings.Builder{}, &strings.Builder{})
	d.cacheHome = func() string { return cache }
	d.jobs = 1
	d.gate = func(string) (string, error) { return "", nil }
	d.clock = &fakeClock{now: time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)}
	d.pid = 1
	return d
}

func landDepsOut(t *testing.T) (landDeps, *strings.Builder, *strings.Builder) {
	t.Helper()
	d := testLandDeps(t)
	var stdout, stderr strings.Builder
	d.stdout, d.stderr = &stdout, &stderr
	return d, &stdout, &stderr
}

func runLandOK(t *testing.T, d landDeps, dir string, args ...string) string {
	t.Helper()
	code := runLandWith(t.Context(), dir, args, d)
	stdout, stderr := "", ""
	if b, ok := d.stdout.(*strings.Builder); ok {
		stdout = b.String()
	}
	if b, ok := d.stderr.(*strings.Builder); ok {
		stderr = b.String()
	}
	if code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	return stdout
}

func repoWithOrigin(t *testing.T) (dir, bare string) {
	t.Helper()
	dir = copyFixture(t, originTemplate(t))
	bare = copyFixture(t, originTemplate(t)+"-bare")
	gitOut(t, dir, "remote", "set-url", "origin", bare)
	return dir, bare
}

// originTemplate builds the repoWithOrigin pair once per test binary: the
// work repository at the returned path, its bare origin at path+"-bare".
var originTemplate = onceFixture(func(t *testing.T, dir string) {
	gittest.Git(t.Context(), t, dir, "init", "-q", "-b", "main")
	gittest.Write(t, dir, "base.txt", "base\n")
	gittest.Commit(t.Context(), t, dir, "base")
	bare := dir + "-bare"
	if err := os.Mkdir(bare, 0o700); err != nil {
		t.Fatal(err)
	}
	gitOut(t, bare, "init", "--bare", "-b", "main")
	gitOut(t, dir, "remote", "add", "origin", bare)
	gitOut(t, dir, "push", "-u", "origin", "HEAD")
	gitOut(t, dir, "fetch", "origin")
	gitOut(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
})

func branchWorktree(t *testing.T, dir, branch, file, content string) (wt, tip string) {
	t.Helper()
	wt = filepath.Join(t.TempDir(), "wt")
	gitOut(t, dir, "worktree", "add", "-b", branch, wt)
	gittest.Write(t, wt, file, content)
	gittest.Commit(t.Context(), t, wt, branch)
	tip = gittest.Head(t.Context(), t, wt)
	return wt, tip
}

func featWorktree(t *testing.T, dir string) (wt, tip string) {
	t.Helper()
	return branchWorktree(t, dir, "feat", "feat.txt", "feat\n")
}

// assertNoFleetTouch pins that land leaves no fleet-touch inbox behind: nothing reads it any more.
func assertNoFleetTouch(t *testing.T, d landDeps) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(d.cacheHome(), "nomad-hud")); !os.IsNotExist(err) {
		t.Errorf("land wrote under the cache's nomad-hud dir (stat err %v)", err)
	}
}

func TestLandBranchLocalDirtyUnrelatedFileLands(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, tip := featWorktree(t, dir)
	originBefore := gittest.Head(t.Context(), t, bare)
	gittest.Write(t, dir, "base.txt", "base\ndirty\n")

	d, _, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat")
	if got := gittest.Head(t.Context(), t, dir); got != tip {
		t.Errorf("local default = %s; want %s", got, tip)
	}
	if got := gittest.Head(t.Context(), t, bare); got != originBefore {
		t.Errorf("origin moved %s -> %s", originBefore, got)
	}
	body, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "base\ndirty\n" {
		t.Errorf("dirty file = %q", body)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("worktree %s still present: %v", wt, err)
	}
	if out := gitOut(t, dir, "branch", "--list", "feat"); strings.TrimSpace(out) != "" {
		t.Errorf("branch feat still present: %q", out)
	}
}

func TestLandBranchLocalDirtyOverlapExitsDirtyOverlap(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt := filepath.Join(t.TempDir(), "wt")
	gitOut(t, dir, "worktree", "add", "-b", "feat", wt)
	gittest.Write(t, wt, "base.txt", "branch\n")
	gitOut(t, wt, "add", "base.txt")
	gitOut(t, wt, "commit", "-q", "-m", "feat touches base")
	before := gittest.Head(t.Context(), t, dir)
	originBefore := gittest.Head(t.Context(), t, bare)
	gittest.Write(t, dir, "base.txt", "base\ndirty\n")

	d, stdout, stderr := landDepsOut(t)
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat"}, d)
	if code != exitcode.DirtyOverlap {
		t.Fatalf("code = %v stdout=%q stderr=%q; want %v", code, stdout.String(), stderr.String(), exitcode.DirtyOverlap)
	}
	if !strings.Contains(stderr.String(), "base.txt") {
		t.Errorf("stderr does not name the overlapping file: %q", stderr.String())
	}
	if got := gittest.Head(t.Context(), t, dir); got != before {
		t.Errorf("HEAD moved %s -> %s", before, got)
	}
	if got := gittest.Head(t.Context(), t, bare); got != originBefore {
		t.Errorf("origin moved %s -> %s", originBefore, got)
	}
	body, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "base\ndirty\n" {
		t.Errorf("dirty file = %q; want untouched", body)
	}
	if out := gitOut(t, dir, "branch", "--list", "feat"); strings.TrimSpace(out) == "" {
		t.Error("branch feat deleted though it never landed")
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("worktree removed though it never landed: %v", err)
	}
}

func TestLandBranchLocalRebasesOntoLocalDefault(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	_, _ = featWorktree(t, dir)
	gittest.Write(t, dir, "local.txt", "unpushed\n")
	gittest.Commit(t.Context(), t, dir, "unpushed local work")
	localTip := gittest.Head(t.Context(), t, dir)
	originTip := gittest.Head(t.Context(), t, bare)
	if localTip == originTip {
		t.Fatal("the local default has no unpushed commit to rebase onto")
	}
	gittest.Write(t, dir, "unrelated.txt", "scratch\n")

	d, _, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat")
	if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD~1")); got != localTip {
		t.Errorf("landed branch parent = %s; want the local unpushed tip %s", got, localTip)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "log", "-1", "--pretty=%s")); got != "feat" {
		t.Errorf("default subject = %q", got)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "origin/main")); got != originTip {
		t.Errorf("origin/main = %s; want unchanged %s", got, originTip)
	}
}

func TestLandShaRefusesUngatableCommit(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "one.txt", "1\n")
	gittest.Commit(t.Context(), t, dir, "one")
	sha := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "two.txt", "2\n")
	gittest.Commit(t.Context(), t, dir, "two")
	before := gittest.Head(t.Context(), t, bare)
	d, stdout, _ := landDepsOut(t)
	d.sha = sha
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != 1 || !strings.Contains(stdout.String(), "gated only as HEAD") {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	if got := gittest.Head(t.Context(), t, bare); got != before {
		t.Error("refused --sha pushed")
	}
}

func TestLandShaDirectPushesOnlyThatCommit(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "one.txt", "1\n")
	gittest.Commit(t.Context(), t, dir, "one")
	sha := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "two.txt", "2\n")
	gittest.Commit(t.Context(), t, dir, "two")
	head := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "base.txt", "dirty\n")

	d, stdout, _ := landDepsOut(t)
	d.sha = sha
	d.noGate = true
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); got != sha {
		t.Errorf("remote main = %s; want %s", got, sha)
	}
	if got := gittest.Head(t.Context(), t, dir); got != head {
		t.Errorf("HEAD moved to %s; want %s", got, head)
	}
}

func TestLandShaPRKeepsLocalMain(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "one.txt", "1\n")
	gittest.Commit(t.Context(), t, dir, "one")
	sha := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "two.txt", "2\n")
	gittest.Commit(t.Context(), t, dir, "two")
	head := gittest.Head(t.Context(), t, dir)

	d, _ := prDepsWithGH(t, dir, bare, &fakeGH{
		rules:  []string{"pull_request"},
		squash: true,
		url:    "https://github.com/acme/demo/pull/5",
		number: 5,
		prs:    []prInfo{{State: "OPEN", HasAutoMerge: true, URL: "https://github.com/acme/demo/pull/5"}},
	})
	var stdout strings.Builder
	d.stdout = &stdout
	d.clock = &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	d.sha = sha
	d.noGate = true
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "land/20260102-030405")); got != sha {
		t.Errorf("land branch = %s; want %s", got, sha)
	}
	if got := gittest.Head(t.Context(), t, dir); got != head {
		t.Errorf("HEAD = %s; want %s (no reset)", got, head)
	}
	if !strings.Contains(stdout.String(), "pull/5") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestLandShaNotAhead(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	d := testLandDeps(t)
	d.sha = "HEAD"
	if res := landOne(dir, d); res.Kind != landSkipped || res.Lines[0] != dir+": skipped (already upstream)" {
		t.Errorf("res = %#v", res)
	}
}

// TestLandBranchPushRefusesToRebaseAfterGate pins that the --branch route
// never rebases onto an origin that moved during the gate: the ungated commit
// would be pushed. Both the clean and the dirty-checkout routes are covered.
func TestLandBranchPushRefusesToRebaseAfterGate(t *testing.T) {
	t.Parallel()
	for _, dirty := range []bool{false, true} {
		t.Run(fmt.Sprintf("dirty=%v", dirty), func(t *testing.T) {
			t.Parallel()
			dir, bare := repoWithOrigin(t)
			_, _ = featWorktree(t, dir)
			if dirty {
				gittest.Write(t, dir, "base.txt", "dirty\n")
			}

			mainBefore := strings.TrimSpace(gitOut(t, dir, "rev-parse", "main"))
			moveOnce := true
			d, stdout, stderr := landDepsOut(t)
			d.gate = func(string) (string, error) {
				if !moveOnce {
					return "ok\n", nil
				}
				moveOnce = false
				other := gittest.Clone(t.Context(), t, bare)
				gittest.Write(t, other, "moved.txt", "moved\n")
				gitOut(t, other, "add", "moved.txt")
				gitOut(t, other, "commit", "-q", "-m", "moved")
				gitOut(t, other, "push", "-q", "origin", "HEAD")
				return "ok\n", nil
			}
			code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
			if code != 1 {
				t.Fatalf("code = %v stdout=%q stderr=%q; want 1", code, stdout.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), "origin moved during the gate; nothing pushed, re-run") {
				t.Errorf("stderr = %q", stderr.String())
			}
			if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--pretty=%s")); got != "moved" {
				t.Errorf("origin tip = %q; want the competing commit untouched", got)
			}
			if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "main")); got != mainBefore {
				t.Errorf("local main = %s; want %s unchanged after the red return", got, mainBefore)
			}
			if dirty {
				return
			}
			stdout.Reset()
			stderr.Reset()
			if code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d); code != 0 {
				t.Errorf("re-run code = %v stderr=%q; want 0", code, stderr.String())
			}
		})
	}
}

// A branch that advances between the gate and the push never ships its ungated tip: origin gets the gated SHA.
func TestLandBranchPushShipsGatedShaWhenBranchMoves(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	wt, tip := featWorktree(t, dir)
	gated := strings.TrimSpace(tip)
	d, stdout, stderr := landDepsOut(t)
	d.git = &moveBeforePush{gitRunner: d.git, hook: func() {
		gittest.Write(t, wt, "ungated.txt", "x\n")
		gittest.Commit(t.Context(), t, wt, "ungated")
	}}
	runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); got != gated {
		t.Errorf("origin main = %s, want the gated %s; stdout=%q stderr=%q", got, gated, stdout.String(), stderr.String())
	}
}

// moveBeforePush runs hook once, just before the first push, standing in for
// another client landing on origin after land's last look at it.
type moveBeforePush struct {
	gitRunner
	hook func()
	once sync.Once
}

func (m *moveBeforePush) run(dir string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "push" {
		m.once.Do(m.hook)
	}
	return m.gitRunner.run(dir, args...)
}

// TestLandPlainRefusesToRebaseWhenOriginMoves pins that a rejected plain push
// stops with exit 1 and pushes nothing, instead of rebasing onto the new tip.
func TestLandPlainRefusesToRebaseWhenOriginMoves(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")

	d, stdout, stderr := landDepsOut(t)
	d.git = &moveBeforePush{gitRunner: d.git, hook: func() {
		other := gittest.Clone(t.Context(), t, bare)
		gittest.Write(t, other, "moved.txt", "moved\n")
		gitOut(t, other, "add", "moved.txt")
		gitOut(t, other, "commit", "-q", "-m", "moved")
		gitOut(t, other, "push", "-q", "origin", "HEAD")
	}}
	if code := runLandWith(t.Context(), dir, nil, d); code != 1 {
		t.Fatalf("code = %v stdout=%q stderr=%q; want 1", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "origin moved; nothing pushed, re-run") {
		t.Errorf("stderr = %q", stderr.String())
	}
	if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--pretty=%s")); got != "moved" {
		t.Errorf("origin tip = %q; want the competing commit untouched", got)
	}
}

// TestLandPushedDespiteLockedTrackingRef pins that a push which reached origin
// but failed to update the locked local tracking ref is reported as pushed.
func TestLandPushedDespiteLockedTrackingRef(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	lock := filepath.Join(dir, ".git", "refs", "remotes", "origin", "main.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	d, stdout, stderr := landDepsOut(t)
	if code := runLandWith(t.Context(), dir, nil, d); code != 0 {
		t.Fatalf("code = %v stdout=%q stderr=%q; want 0", code, stdout.String(), stderr.String())
	}
	head := gittest.Head(t.Context(), t, dir)
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); got != head {
		t.Errorf("origin main = %s; want %s", got, head)
	}
}

// TestLandRedGateReportsReasonLogAndJSON pins the red line when no gate names match, the
// distinct log per same-named repo, and the reason and log in --json.
func TestLandRedGateReportsReasonLogAndJSON(t *testing.T) {
	t.Parallel()
	a, _ := repoWithOrigin(t)
	b, _ := repoWithOrigin(t)
	for _, dir := range []string{a, b} {
		gittest.Write(t, dir, "ahead.txt", "x\n")
		gittest.Commit(t.Context(), t, dir, "ahead")
	}
	a2 := filepath.Join(t.TempDir(), "cli")
	b2 := filepath.Join(t.TempDir(), "cli")
	if err := os.Rename(a, a2); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(b, b2); err != nil {
		t.Fatal(err)
	}

	d, stdout, _ := landDepsOut(t)
	d.gate = func(dir string) (string, error) {
		return "", errors.New("exec: \"gate\": executable file not found in $PATH")
	}
	if code := landRepos(t.Context(), []string{a2, b2}, true, false, d); code != 1 {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	var got landJSON
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil || len(got.Repos) != 2 {
		t.Fatalf("json = %q err=%v", stdout.String(), err)
	}
	if got.Repos[0].Log == got.Repos[1].Log || got.Repos[0].Log == "" {
		t.Errorf("logs = %q, %q; want two distinct paths", got.Repos[0].Log, got.Repos[1].Log)
	}
	if !strings.Contains(got.Repos[0].Detail, "executable file not found") || strings.Contains(got.Repos[0].Detail, "gate failed: ?") {
		t.Errorf("detail = %q", got.Repos[0].Detail)
	}
	if body, _ := os.ReadFile(got.Repos[0].Log); !strings.Contains(string(body), "executable file not found") {
		t.Errorf("log body = %q", body)
	}
}

func TestLandBranchRejectsNoGate(t *testing.T) {
	t.Parallel()
	d, _, stderr := landDepsOut(t)
	if code := runLandWith(t.Context(), t.TempDir(), []string{"--branch", "feat", "--no-gate"}, d); code != exitcode.InvalidUsage {
		t.Fatalf("code = %v stderr=%q; want usage error", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--no-gate does not combine with --branch") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

// TestLandJSONAfterVerb pins that --json after the command emits JSON like the global form.
func TestLandJSONAfterVerb(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--json")
	var got landJSON
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil || len(got.Repos) != 1 || got.Repos[0].Status != "skipped" {
		t.Errorf("stdout = %q err=%v; want one skipped JSON repo", stdout.String(), err)
	}
}

// failAfterPush runs a real push, then reports it failed, like git failing only the
// local tracking-ref update.
type failAfterPush struct{ gitRunner }

func (f failAfterPush) run(dir string, args ...string) (string, error) {
	out, err := f.gitRunner.run(dir, args...)
	if err == nil && len(args) > 0 && args[0] == "push" {
		return out + "error: update_ref failed", errors.New("exit status 1")
	}
	return out, err
}

// TestLandPushedWhenPushErrsAfterReachingRemote pins the ls-remote check on the plain route.
func TestLandPushedWhenPushErrsAfterReachingRemote(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, stdout, _ := landDepsOut(t)
	d.git = failAfterPush{execGit{}}
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != 0 || !strings.Contains(stdout.String(), ": pushed ") {
		t.Fatalf("code = %v stdout=%q; want pushed", code, stdout.String())
	}
	head := gittest.Head(t.Context(), t, dir)
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); got != head {
		t.Errorf("origin main = %s; want %s", got, head)
	}
}

// TestLandPushesToUpstreamRemote pins that a branch tracking a remote other than origin
// is pushed, and checked, there.
func TestLandPushesToUpstreamRemote(t *testing.T) {
	t.Parallel()
	dir, originBare := repoWithOrigin(t)
	up := t.TempDir()
	gitOut(t, up, "init", "--bare", "-b", "main")
	gitOut(t, dir, "remote", "add", "up", up)
	gitOut(t, dir, "push", "-u", "up", "HEAD:main")
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	originBefore := strings.TrimSpace(gitOut(t, originBare, "rev-parse", "main"))

	d, stdout, _ := landDepsOut(t)
	d.git = failAfterPush{execGit{}}
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != 0 {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	head := gittest.Head(t.Context(), t, dir)
	if got := strings.TrimSpace(gitOut(t, up, "rev-parse", "main")); got != head {
		t.Errorf("upstream main = %s; want %s", got, head)
	}
	if got := strings.TrimSpace(gitOut(t, originBare, "rev-parse", "main")); got != originBefore {
		t.Errorf("origin moved to %s", got)
	}
}

// TestLandPRLookupFailureIsUnknownState pins that a failed PR lookup is
// reported as unknown, not as "neither queued nor auto-merge", and that the
// queue route does not treat it as a failed enqueue.
func TestLandPRLookupFailureIsUnknownState(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")

	d, _ := prDepsWithGH(t, dir, bare, &fakeGH{
		rules:  []string{"pull_request", "merge_queue"},
		url:    "https://github.com/acme/demo/pull/4",
		number: 4,
		prErr:  errors.New("api down"),
	})
	res := landOne(dir, d)
	if res.Kind != landPR || res.PRState != prStateUnknown {
		t.Fatalf("kind = %v state = %q lines=%v; want PR with unknown state", res.Kind, res.PRState, res.Lines)
	}
	if got := strings.Join(res.Lines, "\n"); !strings.Contains(got, "PR state unknown") || strings.Contains(got, "neither queued") {
		t.Errorf("lines = %q", got)
	}
}

// TestMergeOverlapFilesNonASCII pins that a dirty file whose name git would
// quote (non-ASCII) still counts as overlapping the branch's changes.
func TestMergeOverlapFilesNonASCII(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "é ü.txt", "base\n", "base")
	gitOut(t, dir, "branch", "feat")
	wt := filepath.Join(t.TempDir(), "wt")
	gitOut(t, dir, "worktree", "add", wt, "feat")
	gittest.Write(t, wt, "é ü.txt", "feat\n")
	gitOut(t, wt, "add", "é ü.txt")
	gitOut(t, wt, "commit", "-q", "-m", "feat")
	gittest.Write(t, dir, "é ü.txt", "dirty\n")

	got := mergeOverlapFiles(dir, "feat", testLandDeps(t))
	if len(got) != 1 || got[0] != "é ü.txt" {
		t.Errorf("overlap = %q; want [é ü.txt]", got)
	}
}

// TestIsLinkedWorktree pins the git-dir vs common-dir comparison: a main
// checkout living under a directory named "worktrees" is not a linked one.
func TestIsLinkedWorktree(t *testing.T) {
	t.Parallel()
	d := testLandDeps(t)
	dir, _ := gittest.RepoWithFile(t.Context(), t, "a.txt", "a\n", "base")
	nested := filepath.Join(t.TempDir(), "worktrees", "main")
	gitOut(t, t.TempDir(), "clone", "-q", dir, nested)
	wt := filepath.Join(t.TempDir(), "wt")
	gitOut(t, dir, "worktree", "add", "-b", "feat", wt)
	for _, tc := range []struct {
		path string
		want bool
	}{{dir, false}, {nested, false}, {wt, true}} {
		if got := isLinkedWorktree(tc.path, d); got != tc.want {
			t.Errorf("isLinkedWorktree(%s) = %t; want %t", tc.path, got, tc.want)
		}
	}
}

// pushToOrigin commits one file to a second clone of bare, pushes it and returns the pushed tip.
func pushToOrigin(t *testing.T, bare, file, content, subject string) (tip string) {
	t.Helper()
	other := gittest.Clone(t.Context(), t, bare)
	gittest.Write(t, other, file, content)
	gittest.Commit(t.Context(), t, other, subject)
	gitOut(t, other, "push", "origin", "HEAD")
	return gittest.Head(t.Context(), t, other)
}

const installMakefile = ".PHONY: install\ninstall:\n\t@echo caught > installed.marker\n\t@echo caught\n"

func TestCatchUpFastForwardsAndInstalls(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	tip := pushToOrigin(t, bare, "Makefile", installMakefile, "feat: thing (#51)")
	d, stdout, _ := landDepsOut(t)
	if failed, _ := catchUp(t.Context(), dir, d); failed {
		t.Fatalf("install failed: %q", stdout.String())
	}
	if got := gittest.Head(t.Context(), t, dir); got != tip {
		t.Errorf("HEAD = %s; want %s", got, tip)
	}
	out := stdout.String()
	if !strings.Contains(out, dir+": caught up to "+tip[:7]) || !strings.Contains(out, "(merged PR #51)\n") {
		t.Errorf("stdout = %q", out)
	}
	if !strings.Contains(out, dir+": installed caught\n") {
		t.Errorf("missing install line: %q", out)
	}
}

func TestCatchUpLeavesDivergedAndUnrelated(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "Makefile", installMakefile, "feat: thing (#52)")
	gittest.Write(t, dir, "local.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "local work")
	before := gittest.Head(t.Context(), t, dir)
	d, stdout, stderr := landDepsOut(t)
	_, _ = catchUp(t.Context(), dir, d)
	if got := gittest.Head(t.Context(), t, dir); got != before {
		t.Errorf("diverged HEAD moved to %s", got)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("a diverged default branch printed: stdout = %q stderr = %q", stdout.String(), stderr.String())
	}
}

// A squash-merged PR leaves the pre-squash commit on local main: ahead 1, behind 1, same tree.
func TestCatchUpDropsSquashMergedLocalCommit(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "feat.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "feat: thing")
	tip := pushToOrigin(t, bare, "feat.txt", "x\n", "feat: thing (#54)")
	d, stdout, _ := landDepsOut(t)
	_, _ = catchUp(t.Context(), dir, d)
	if got := gittest.Head(t.Context(), t, dir); got != tip {
		t.Errorf("HEAD = %s; want %s", got, tip)
	}
	if !strings.Contains(stdout.String(), "(merged PR #54)") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestCatchUpRebaseMergeWithoutPRNumber(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	tip := pushToOrigin(t, bare, "Makefile", installMakefile, "chore: direct push")
	d, stdout, _ := landDepsOut(t)
	_, _ = catchUp(t.Context(), dir, d)
	if got := gittest.Head(t.Context(), t, dir); got != tip {
		t.Errorf("HEAD = %s; want %s", got, tip)
	}
	if want := dir + ": caught up to " + tip[:7] + "\n"; !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout = %q; want %q", stdout.String(), want)
	}
}

// An untracked file the incoming commit adds blocks the fast-forward; catch-up must then report nothing.
func TestCatchUpStaysQuietWhenFastForwardIsRefused(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "x.txt", "remote\n", "feat: add x (#53)")
	gittest.Write(t, dir, "x.txt", "local\n")
	before := gittest.Head(t.Context(), t, dir)
	d, stdout, _ := landDepsOut(t)
	if failed, _ := catchUp(t.Context(), dir, d); failed {
		t.Error("catchUp reported an install failure")
	}
	if got := gittest.Head(t.Context(), t, dir); got != before || stdout.Len() != 0 {
		t.Errorf("refused fast-forward: HEAD %s out %q", got, stdout.String())
	}
}

func TestCatchUpLeavesDirtyClone(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "Makefile", installMakefile, "chore: direct push")
	gittest.Write(t, dir, "base.txt", "dirty\n")
	before := gittest.Head(t.Context(), t, dir)
	d, stdout, _ := landDepsOut(t)
	_, _ = catchUp(t.Context(), dir, d)
	if got := gittest.Head(t.Context(), t, dir); got != before || stdout.Len() != 0 {
		t.Errorf("dirty clone caught up: HEAD %s out %q", got, stdout.String())
	}
}

// TestLandJSONOneObject pins --json: catch-up and install lines stay off stdout, the object carries
// the pushed sha and each skip's reason.
func TestLandJSONOneObject(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "Makefile", installMakefile, "feat: thing (#61)")
	gitOut(t, dir, "pull", "-q", "--ff-only")
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo ok\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, stdout, stderr := landDepsOut(t)
	d.asJSON = true
	loose := t.TempDir()
	if code := landRepos(t.Context(), []string{dir, loose}, true, true, d); code != exitcode.LandSkipped {
		t.Fatalf("code = %v stderr=%q", code, stderr.String())
	}
	var got landJSON
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%q", err, stdout.String())
	}
	head := gittest.Head(t.Context(), t, dir)
	if len(got.Repos) != 2 || got.Repos[0].SHA != head || got.Repos[1].Detail != "not a git repo" {
		t.Errorf("repos = %+v; want sha %s and a skip reason", got.Repos, head)
	}
	if !strings.Contains(stderr.String(), ": installed ok") {
		t.Errorf("install line missing from stderr: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), ": pushed "+head) {
		t.Errorf("pushed line missing from stderr: %q", stderr.String())
	}
}

// TestGateHeadRefusesDirtyTree pins that an edit made after land's dirty check is never gated and pushed over.
func TestGateHeadRefusesDirtyTree(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "base.txt", "sibling edit\n")
	d := testLandDeps(t)
	gated := false
	d.gate = func(string) (string, error) {
		gated = true
		return "", nil
	}
	line, _, ok := gateHead(dir, d)
	if ok || gated || !strings.Contains(line, "tracked files changed before the gate (base.txt); nothing pushed") {
		t.Errorf("ok=%v gated=%v line=%q", ok, gated, line)
	}
}

func TestLandBranchJSON(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	_, _ = branchWorktree(t, dir, "feat", "f.txt", "f\n")
	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat", "--json")
	var got landBranchJSON
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil || got.Branch != "feat" || got.Route != "local" || got.SHA == "" {
		t.Errorf("stdout = %q (%v)", stdout.String(), err)
	}
}

// TestLandBranchJSONFailureNamesTheRepo pins that a failed --branch --json reports the resolved repo path, not the raw argument.
func TestLandBranchJSONFailureNamesTheRepo(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	d, stdout, _ := landDepsOut(t)
	if code := runLandWith(t.Context(), dir, []string{"--repos", dir + "/./", "--branch", "nope", "--json"}, d); code == exitcode.Success {
		t.Fatalf("want a failure; stdout=%q", stdout.String())
	}
	var got landBranchJSON
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil || got.Repo != dir {
		t.Errorf("stdout = %q (%v); want repo "+dir, stdout.String(), err)
	}
}

// TestLandHonestErrors pins the wording of a gate that edits tracked files, an origin that moved, and a dirty branch worktree.
func TestLandHonestErrors(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, stdout, _ := landDepsOut(t)
	d.gate = func(dir string) (string, error) {
		gittest.Write(t, dir, "base.txt", "gate edit\n")
		return "", nil
	}
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != 1 ||
		!strings.Contains(stdout.String(), "gate modified tracked files (base.txt)") || strings.Contains(stdout.String(), "HEAD moved") {
		t.Errorf("tree-only change: code=%v stdout=%q", code, stdout.String())
	}
	gitOut(t, dir, "checkout", "-q", "--", "base.txt")

	stdout.Reset()
	d.gate = func(dir string) (string, error) {
		gittest.Write(t, dir, "stray.txt", "gate output\n")
		return "", nil
	}
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != 1 ||
		!strings.Contains(stdout.String(), "untracked files appeared during the gate (stray.txt)") {
		t.Errorf("untracked file from the gate: code=%v stdout=%q", code, stdout.String())
	}
	if err := os.Remove(filepath.Join(dir, "stray.txt")); err != nil {
		t.Fatal(err)
	}

	d.gate = func(string) (string, error) {
		other := t.TempDir()
		gitOut(t, other, "clone", "-q", bare, "o")
		o := filepath.Join(other, "o")
		gittest.Write(t, o, "moved.txt", "m\n")
		gitOut(t, o, "add", "moved.txt")
		gitOut(t, o, "-c", "user.name=rgit test", "-c", "user.email=rgit@example.invalid", "commit", "-q", "-m", "moved")
		gitOut(t, o, "push", "-q", "origin", "HEAD")
		return "", nil
	}
	var stderr strings.Builder
	d.stderr = &stderr
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != 1 || !strings.HasPrefix(stderr.String(), dir+": error: origin moved") {
		t.Errorf("origin moved: code=%v stderr=%q", code, stderr.String())
	}

	dir2, _ := repoWithOrigin(t)
	wt := filepath.Join(t.TempDir(), "wt")
	gitOut(t, dir2, "worktree", "add", "-b", "d1", wt)
	gittest.Write(t, wt, "base.txt", "unstaged\n")
	d2, _, stderr2 := landDepsOut(t)
	if code := runLandWith(t.Context(), dir2, []string{"--branch", "d1"}, d2); code != exitcode.LandSkipped ||
		!strings.Contains(stderr2.String(), wt) || !strings.Contains(stderr2.String(), "base.txt") || strings.Contains(stderr2.String(), "conflict") {
		t.Errorf("dirty worktree: code=%v stderr=%q", code, stderr2.String())
	}
}

// TestLandSkipExitCodes pins that a skip the user must fix exits 14 while "not ahead" stays 0.
func TestLandSkipExitCodes(t *testing.T) {
	t.Parallel()
	even, _ := repoWithOrigin(t)
	d := testLandDeps(t)
	d.stdout = &strings.Builder{}
	if code := landRepos(t.Context(), []string{even}, false, false, d); code != exitcode.Success {
		t.Errorf("not ahead = %v; want 0", code)
	}
	dirty, _ := repoWithOrigin(t)
	gittest.Write(t, dirty, "base.txt", "changed\n")
	if code := landRepos(t.Context(), []string{dirty}, false, false, d); code != exitcode.LandSkipped {
		t.Errorf("dirty = %v; want 14", code)
	}
}

// TestLandBranchGateEditRefused pins that a gate that edits a tracked file in the
// worktree lands nothing, as plain land does.
func TestLandBranchGateEditRefused(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	_, _ = featWorktree(t, dir)
	before := gittest.Head(t.Context(), t, dir)

	d, _, stderr := landDepsOut(t)
	d.gate = func(dir string) (string, error) {
		gittest.Write(t, dir, "feat.txt", "gate edit\n")
		return "", nil
	}
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat"}, d)
	if code != exitcode.LandSkipped || !strings.Contains(stderr.String(), "gate modified tracked files (feat.txt)") {
		t.Fatalf("code = %v stderr=%q; want LandSkipped with gate-modified refusal", code, stderr.String())
	}
	if got := gittest.Head(t.Context(), t, dir); got != before {
		t.Error("ungated branch landed on main")
	}
}

// TestLandShaSkips pins that --sha skips like plain land: no upstream and a dirty tree
// are skips that need action, not a green or a red.
func TestLandShaSkips(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, line string }{
		{"no upstream", ": skipped (no upstream; origin has main: run git branch --set-upstream-to=origin/main)"},
		{"dirty tree", ": skipped (dirty tracked files: base.txt)"},
		{"wrong branch", ", not main)"},
		{"not on default", " is not on main)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, bare := repoWithOrigin(t)
			gittest.Write(t, dir, "one.txt", "1\n")
			gittest.Commit(t.Context(), t, dir, "one")
			sha := gittest.Head(t.Context(), t, dir)
			switch c.name {
			case "no upstream":
				gitOut(t, dir, "branch", "--unset-upstream")
			case "dirty tree":
				gittest.Write(t, dir, "base.txt", "dirty\n")
			case "wrong branch":
				gitOut(t, dir, "checkout", "-q", "-b", "feat")
			case "not on default":
				gitOut(t, dir, "checkout", "-q", "-b", "feat", "HEAD")
				gitOut(t, dir, "checkout", "-q", "main")
				gitOut(t, dir, "reset", "-q", "--hard", "HEAD~1")
			}
			before := gittest.Head(t.Context(), t, bare)
			d, stdout, _ := landDepsOut(t)
			d.sha = sha
			code := landRepos(t.Context(), []string{dir}, false, false, d)
			if code != exitcode.LandSkipped || !strings.Contains(stdout.String(), c.line) {
				t.Fatalf("code = %v stdout=%q; want 14 with %q", code, stdout.String(), c.line)
			}
			if got := gittest.Head(t.Context(), t, bare); got != before {
				t.Error("skipped --sha pushed")
			}
		})
	}
}

func TestInstallSkipsWhenHeadIsNotPushedSha(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	pushed := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "two.txt", "2\n")
	gittest.Commit(t.Context(), t, dir, "unpushed")
	d, stdout, _ := landDepsOut(t)
	d.sha = pushed
	failed := installPushedRepos(t.Context(), []landResult{{Repo: dir, Kind: landPushed, SHA: pushed}}, d)
	if !failed || !strings.Contains(stdout.String(), "skipped install (HEAD ") {
		t.Errorf("failed=%v stdout=%q", failed, stdout.String())
	}
}

func TestHasPrePushHook(t *testing.T) {
	dir, _ := gittest.New(t.Context(), t)
	if hasPrePushHook(t.Context(), dir) {
		t.Fatal("a repo with no hook reports one")
	}
	gittest.Write(t, dir, ".git/hooks/pre-push", "#!/bin/sh\n")
	if !hasPrePushHook(t.Context(), dir) {
		t.Fatal("an installed pre-push hook is not seen")
	}
}

// A pre-push hook that runs gate must find land's pass: both gate the same root.
func TestLandBranchPushHookReusesGatePass(t *testing.T) {
	if _, err := exec.LookPath("gate"); err != nil {
		t.Skip("gate not installed")
	}
	if help, _ := exec.CommandContext(t.Context(), "gate", "--help").CombinedOutput(); !strings.Contains(string(help), "--fuzz") || !strings.Contains(string(help), "--result") {
		t.Skip("installed gate has no --fuzz or --result")
	}
	for _, tc := range []struct {
		name  string
		flags []string
		want  string
	}{
		{"land pushes", []string{"--push"}, "unchanged"},
		{"pushed after a local land", nil, "reused the pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_STATE_DIR", t.TempDir())
			// gate otherwise first waits up to 2m per run for a busy machine's load to fall.
			t.Setenv("GATE_NO_LOAD_WAIT", "1")
			dir, _ := repoWithOrigin(t)
			gittest.Write(t, dir, ".gate.toml", "[gates.ok]\nrun = \"true\"\n")
			gitOut(t, dir, "add", ".gate.toml")
			gitOut(t, dir, "commit", "-q", "-m", "gate config")
			gitOut(t, dir, "push", "-q")
			hookLog := filepath.Join(t.TempDir(), "hook.log")
			gittest.InstallHook(t, dir, "pre-push", "#!/bin/sh\ngate >"+hookLog+" 2>&1\n")
			_, _ = featWorktree(t, dir)

			d, _, _ := landDepsOut(t)
			d.gate = func(dir string) (string, error) {
				out, _, err := runGateCmd(t.Context(), dir)
				return out, err
			}
			runLandOK(t, d, dir, append([]string{"--branch", "feat"}, tc.flags...)...)
			if len(tc.flags) == 0 {
				// The push that comes later runs the hook on main.
				gitOut(t, dir, "push", "-q")
			}
			b, err := os.ReadFile(hookLog)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), tc.want) {
				t.Errorf("hook re-ran the gate: %q", b)
			}
		})
	}
}

func TestLandOneRefusesUntrackedFiles(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	gittest.Write(t, dir, "helper.txt", "h\n")
	res := landOne(dir, testLandDeps(t))
	if res.Kind != landRed || !strings.Contains(strings.Join(res.Lines, "\n"), "helper.txt") {
		t.Errorf("kind = %v lines = %v; want red naming helper.txt", res.Kind, res.Lines)
	}
}

func TestLookupRulesCache(t *testing.T) {
	t.Parallel()
	d, _, stderr := landDepsOut(t)
	gh := &fakeGH{rules: []string{"pull_request"}}
	cache, advance := newSettingsTestCache(t, gh)
	d.gh = cache

	if got := lookupRules("acme/demo", "main", d); len(got) != 1 || got[0] != "pull_request" {
		t.Fatalf("success = %v", got)
	}
	advance(settingsTTL + time.Hour)
	gh.rules, gh.rulesErr = nil, errors.New("offline")
	if got := lookupRules("acme/demo", "main", d); len(got) != 1 || got[0] != "pull_request" {
		t.Fatalf("cached fallback = %v", got)
	}
	if !strings.Contains(stderr.String(), "using rules cached") {
		t.Errorf("stderr = %q", stderr.String())
	}
	stderr.Reset()
	if got := lookupRules("acme/other", "main", d); got != nil {
		t.Fatalf("uncached = %v", got)
	}
	if !strings.Contains(stderr.String(), "none cached; pushing direct") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

// TestLandSIGINTDuringGateExits130 pins that SIGINT while the gate is running
// exits 130 with one line naming that step, not the gate's ordinary failure code.
func TestLandSIGINTDuringGateExits130(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	started := filepath.Join(t.TempDir(), "started")
	// A stand-in gate on PATH, so the test needs no installed gate and the gate step is the one interrupted.
	bin := t.TempDir()
	// It hangs on every call, the --help probe included, so whichever gate child runs first must yield to SIGINT.
	gittest.Write(t, bin, "gate", "#!/bin/sh\ntouch '"+started+"'\nexec sleep 600\n")
	if err := os.Chmod(filepath.Join(bin, "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, dir, "slow.txt", "x\n")
	gitOut(t, dir, "add", "slow.txt")
	gitOut(t, dir, "commit", "-q", "-m", "slow gate")

	cmd := exec.CommandContext(t.Context(), os.Args[0])
	cmd.Env = append(os.Environ(),
		"RGIT_TEST_LAND_SIGINT_DIR="+dir,
		"XDG_CACHE_HOME="+t.TempDir(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-waited:
			t.Fatalf("land exited before the gate started: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("gate never started; stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-waited:
	case <-time.After(2 * time.Minute):
		_ = cmd.Process.Kill()
		t.Fatalf("land still running after SIGINT; stderr=%q", stderr.String())
	}
	code := 0
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("wait: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
		}
	}
	if code != int(exitcode.Interrupted) {
		t.Errorf("exit = %d; want %d; stdout=%q stderr=%q", code, exitcode.Interrupted, stdout.String(), stderr.String())
	}
	got := strings.TrimSpace(stderr.String())
	if got != "rgit land: interrupted (gate)" {
		t.Errorf("stderr = %q; want %q", got, "rgit land: interrupted (gate)")
	}
}

func TestLandCancelledContextStopsChildrenAndPolling(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d := defaultLandDeps(ctx, &strings.Builder{}, &strings.Builder{})
	if _, err := d.git.run("", "--version"); err == nil {
		t.Error("git ran under a cancelled context")
	}
	if _, err := d.gate(t.TempDir()); err == nil {
		t.Error("gate ran under a cancelled context")
	}
	if _, err := runGH(ctx, "", "--version"); err == nil {
		t.Error("gh ran under a cancelled context")
	}
}

// TestLandBranchPushCleanMainBehindOrigin pins that a clean main that fell behind origin is
// brought up to it before the branch is rebased, so the push is not rejected as an origin move.
func TestLandBranchPushCleanMainBehindOrigin(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	_, _ = featWorktree(t, dir)
	other := gittest.Clone(t.Context(), t, bare)
	gittest.Write(t, other, "moved.txt", "moved\n")
	gitOut(t, other, "add", "moved.txt")
	gitOut(t, other, "commit", "-q", "-m", "moved")
	gitOut(t, other, "push", "-q", "origin", "HEAD")

	d, _, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat", "--push")
	if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--pretty=%s")); got != "feat" {
		t.Errorf("origin tip = %q; want feat on top of the competing commit", got)
	}
}

// TestLandUnqueuedPRExitsNotEnqueued pins that a PR neither queued nor set to auto-merge exits 4
// under --sha (the --branch --push route is TestLandBranchJSONKeepsTheGateLogWhenNotEnqueued).
func TestLandUnqueuedPRExitsNotEnqueued(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	fakeGitHubOrigin(t, dir, bare)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, stdout, stderr := landDepsOut(t)
	d.gh = &fakeGH{
		rules:  []string{"pull_request"},
		url:    "https://github.com/acme/demo/pull/4",
		number: 4,
		prs:    []prInfo{{State: "OPEN", URL: "https://github.com/acme/demo/pull/4"}},
	}
	if code := runLandWith(t.Context(), dir, []string{"--sha", "HEAD"}, d); code != exitcode.LandNotEnqueued {
		t.Fatalf("code = %v stdout=%q stderr=%q; want %v", code, stdout.String(), stderr.String(), exitcode.LandNotEnqueued)
	}
}

// TestLandBranchJSONOnFailure pins that --branch --json leaves one object with the exit code and gate log on a red gate.
func TestLandBranchJSONOnFailure(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	_, _ = branchWorktree(t, dir, "feat", "f.txt", "f\n")
	d, stdout, _ := landDepsOut(t)
	d.gate = func(string) (string, error) { return "gate: failed: unit\n", errors.New("exit 1") }
	code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--json"}, d)
	var got landBranchJSON
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil {
		t.Fatalf("stdout = %q (%v)", stdout.String(), err)
	}
	if code != exitcode.LandGateRed || got.Code != int(code) || got.Branch != "feat" || got.Log == "" || got.Route != "local" {
		t.Errorf("code = %v object = %+v", code, got)
	}
}

// countFetch counts the fetches a land makes.
type countFetch struct {
	gitRunner
	n *int
}

func (c countFetch) run(dir string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "fetch" {
		*c.n++
	}
	return c.gitRunner.run(dir, args...)
}

// TestLandFetchesOncePerRepo pins that landOne reuses the fetch catchUp just made.
func TestLandFetchesOncePerRepo(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, _, _ := landDepsOut(t)
	fetches := 0
	d.git = countFetch{d.git, &fetches}
	runLandOK(t, d, dir)
	if fetches != 1 {
		t.Errorf("fetches = %d; want 1", fetches)
	}
}

func TestExecGitDisablesFsmonitor(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "base.txt", "base\n", "base")
	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(t.TempDir(), "fsmonitor.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\nprintf '\\0'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	gitOut(t, dir, "config", "core.fsmonitor", hook)
	if _, err := (execGit{}).run(dir, "status", "--porcelain=v1", "-uno"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("land's git runner ran the repo's core.fsmonitor program")
	}
	hasPrePushHook(t.Context(), dir)
	if _, err := os.Stat(marker); err == nil {
		t.Error("hasPrePushHook ran the repo's core.fsmonitor program")
	}
}

// failVerb makes one git verb fail, standing in for a status or listing query that cannot be read.
type failVerb struct {
	gitRunner
	verb string
}

func (f failVerb) run(dir string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == f.verb {
		return "boom", errors.New("exit 128")
	}
	return f.gitRunner.run(dir, args...)
}

func TestUntrackedNamesCapsTheList(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	for i := range 10 {
		gittest.Write(t, dir, fmt.Sprintf("u%02d.txt", i), "x\n")
	}
	got, err := untrackedNames(dir, testLandDeps(t))
	if err != nil || !strings.HasSuffix(got, ", and 2 more") || strings.Contains(got, "u09") {
		t.Errorf("untrackedNames = %q, %v; want 8 names and 'and 2 more'", got, err)
	}
}

// Unknown gate state is refused, never read as clean.
func TestGateHeadRefusesUnreadableState(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"status", "ls-files", "rev-parse"} {
		dir, _ := repoWithOrigin(t)
		d := testLandDeps(t)
		d.git = failVerb{gitRunner: d.git, verb: verb}
		gated := false
		d.gate = func(string) (string, error) { gated = true; return "", nil }
		line, _, ok := gateHead(dir, d)
		if ok || gated || !strings.Contains(line, "cannot read") && !strings.Contains(line, "cannot list") {
			t.Errorf("%s: ok=%v gated=%v line=%q", verb, ok, gated, line)
		}
	}
}

// --branch requires a clean baseline: an edit made after preparation is never gated and landed.
func TestGateLandBranchRefusesEditBeforeGate(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt, tip := featWorktree(t, dir)
	gittest.Write(t, wt, "base.txt", "edited after prep\n")
	d, _, stderr := landDepsOut(t)
	gated := false
	d.gate = func(string) (string, error) { gated = true; return "", nil }
	_, code := gateLandBranch(landBranchPrep{repo: dir, branch: "feat", def: "main", wt: wt, gated: strings.TrimSpace(tip)}, d)
	if code != exitcode.LandSkipped || gated || !strings.Contains(stderr.String(), "tracked files changed before the gate") {
		t.Errorf("code=%v gated=%v stderr=%q", code, gated, stderr.String())
	}
}

func TestDirtySkipLineNamesRealPaths(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.RepoWithFile(t.Context(), t, "a b.txt", "x\n", "base")
	gittest.Write(t, dir, "café.txt", "x\n")
	gittest.Write(t, dir, "old.txt", "x\n")
	gitOut(t, dir, "add", ".")
	gitOut(t, dir, "commit", "-q", "-m", "more")
	gittest.Write(t, dir, "a b.txt", "changed\n")
	gittest.Write(t, dir, "café.txt", "changed\n")
	gitOut(t, dir, "mv", "old.txt", "new.txt")
	want := dir + ": skipped (dirty tracked files: a b.txt, café.txt, new.txt)"
	if got := dirtySkipLine(dir, dirtyTracked(dir, testLandDeps(t))); got != want {
		t.Errorf("dirtySkipLine = %q; want %q", got, want)
	}
}

// TestLandFastForwardUsesUpstreamRemote pins that the post-merge fast-forward reads the remote the default branch tracks, not a hard-coded origin.
func TestLandFastForwardUsesUpstreamRemote(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gitOut(t, dir, "remote", "rename", "origin", "up")
	tip := pushToOrigin(t, bare, "merged.txt", "from-pr\n", "merged via pr")
	d, _, stderr := landDepsOut(t)
	fastForwardDefaultAfterMerge(dir, "main", d)
	if got := gittest.Head(t.Context(), t, dir); got != tip {
		t.Errorf("HEAD = %s, want %s; stderr=%q", got, tip, stderr.String())
	}
}

// TestLandKeepsIgnoredFile pins that neither merge overwrites an ignored file the incoming commits track.
func TestLandKeepsIgnoredFile(t *testing.T) {
	t.Parallel()
	holdsEnv := func(t *testing.T, dir string) {
		t.Helper()
		if b, err := os.ReadFile(filepath.Join(dir, ".env")); err != nil || string(b) != "mine\n" {
			t.Errorf(".env = %q, %v; want it untouched", b, err)
		}
	}
	setup := func(t *testing.T) (string, string) {
		t.Helper()
		dir, bare := repoWithOrigin(t)
		gittest.Write(t, dir, ".git/info/exclude", ".env\n")
		gittest.Write(t, dir, ".env", "mine\n")
		return dir, bare
	}
	t.Run("catch-up", func(t *testing.T) {
		t.Parallel()
		dir, bare := setup(t)
		pushToOrigin(t, bare, ".env", "theirs\n", "track env")
		d, _, stderr := landDepsOut(t)
		fastForwardDefaultAfterMerge(dir, "main", d)
		holdsEnv(t, dir)
		if !strings.Contains(stderr.String(), "left main") {
			t.Errorf("stderr = %q", stderr.String())
		}
	})
	t.Run("branch", func(t *testing.T) {
		t.Parallel()
		dir, _ := setup(t)
		wt, _ := featWorktree(t, dir)
		gittest.Write(t, wt, ".env", "theirs\n")
		gitOut(t, wt, "add", "-f", ".env")
		gitOut(t, wt, "commit", "-q", "-m", "track env")
		d, _, stderr := landDepsOut(t)
		if code := runLandWith(t.Context(), dir, []string{"--branch", "feat"}, d); code == exitcode.Success {
			t.Error("landed over an ignored file")
		}
		holdsEnv(t, dir)
		if !strings.Contains(stderr.String(), ".env") {
			t.Errorf("stderr = %q", stderr.String())
		}
	})
}

// TestCleanupLandBranchKeepsResetWarning pins that resetToRemote's warning reaches the caller's result on the --branch PR route.
func TestCleanupLandBranchKeepsResetWarning(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	d := testLandDeps(t)
	prep := landBranchPrep{repo: dir, def: "main", gated: strings.Repeat("a", 40), wt: dir}
	res := landResult{Kind: landPR, PRState: "queued", Route: "pr"}
	cleanupLandBranch(prep, &res, false, d)
	if len(res.Lines) != 1 || !strings.Contains(res.Lines[0], "HEAD moved since the PR was opened") {
		t.Errorf("lines = %q", res.Lines)
	}
}

// TestLandBranchResetUsesUpstreamRemote pins that the --branch PR route resets to the remote the default branch tracks, not origin.
func TestLandBranchResetUsesUpstreamRemote(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gitOut(t, dir, "remote", "rename", "origin", "up")
	head := gittest.Head(t.Context(), t, dir)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d := testLandDeps(t)
	prep := landBranchPrep{repo: dir, def: "main", gated: gittest.Head(t.Context(), t, dir), wt: dir}
	res := landResult{Kind: landPR, PRState: "queued", Route: "pr"}
	cleanupLandBranch(prep, &res, false, d)
	if got := gittest.Head(t.Context(), t, dir); got != head || len(res.Lines) != 0 {
		t.Errorf("HEAD = %s want %s; lines=%q", got, head, res.Lines)
	}
}

func TestGateResultFailedSkipsCancelledPeers(t *testing.T) {
	t.Parallel()
	var r gateResult
	if err := json.Unmarshal([]byte(`{"code":1,"gates":[{"name":"a","status":"failed","log":"/a.log"},{"name":"b","status":"cancelled"},{"name":"c","status":"skipped"},{"name":"d","status":"passed"}]}`), &r); err != nil {
		t.Fatal(err)
	}
	if names, log := r.failed(); len(names) != 1 || names[0] != "a" || log != "/a.log" {
		t.Errorf("failed = %v %q; want only a", names, log)
	}
}

// A gate that fails before any gate runs is named by its own error, not by an older red record.
func TestLandRedNamesConfigErrorFromResult(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, _, _ := landDepsOut(t)
	d.gate = func(string) (string, error) { return "", errors.New("exit 2") }
	d.gateResult = func(string) *gateResult { return &gateResult{Code: 2, Error: "bad .gate.toml: unknown key"} }
	line, _, ok := gateHead(dir, d)
	if ok || !strings.Contains(line, "gate failed: bad .gate.toml: unknown key") {
		t.Errorf("ok=%v line=%q", ok, line)
	}
}

func TestLastLogLinesBoundsHugeLog(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "big.log")
	body := "first-line\n" + strings.Repeat("x", 1<<20) + "\nlast-1\nlast-2\nlast-3\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := lastLogLines(p, 3)
	if len(got) != 3 || got[2] != "last-3" || got[0] != "last-1" {
		t.Errorf("tail = %q", got)
	}
}

func TestGateHeadRedShowsDiagnosticWhenLogUnwritable(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d := testLandDeps(t)
	d.cacheHome = func() string { return blocker }
	d.gate = func(string) (string, error) { return "unit exploded\n", errors.New("exit 1") }
	line, logPath, ok := gateHead(dir, d)
	if ok || logPath != "" || !strings.Contains(line, "log not written") || !strings.Contains(line, "unit exploded") {
		t.Errorf("ok=%v logPath=%q line=%q", ok, logPath, line)
	}
}

// TestLandNamesKeepSpacesAndAccents pins that file names in land's refusals come from -z output, not whitespace splits of git's quoted lines.
func TestLandNamesKeepSpacesAndAccents(t *testing.T) {
	t.Parallel()
	const name = "café notes.txt"
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, name, "x\n")
	line, _, ok := gateHead(dir, testLandDeps(t))
	if ok || !strings.Contains(line, "("+name+")") {
		t.Errorf("untracked: ok=%v line=%q", ok, line)
	}

	dir, _ = repoWithOrigin(t)
	_, _ = branchWorktree(t, dir, "feat", name, "branch\n")
	gittest.Write(t, dir, name, "mainline\n")
	gittest.Commit(t.Context(), t, dir, "mainline")
	d, _, stderr := landDepsOut(t)
	if code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d); code != 2 {
		t.Fatalf("code = %v stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "files "+name+")") {
		t.Errorf("conflict stderr = %q", stderr.String())
	}
}

// TestLandPushRefusedWhenGateEditsTree pins that a tracked file edited while the gate runs is never pushed over.
func TestLandPushRefusedWhenGateEditsTree(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	before := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main"))
	d, stdout, _ := landDepsOut(t)
	d.gate = func(dir string) (string, error) {
		gittest.Write(t, dir, "base.txt", "sibling edit during the gate\n")
		return "", nil
	}
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != exitcode.LandRed {
		t.Errorf("code = %v stdout=%q", code, stdout.String())
	}
	if after := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); after != before {
		t.Errorf("origin main moved to %s; want %s", after, before)
	}
}

// TestGateHeadReusesRecordedPass pins that a recorded pass of this exact HEAD skips the gate with one line, and any other HEAD gates.
func TestGateHeadReusesRecordedPass(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	head := gittest.Head(t.Context(), t, dir)
	d, stdout, _ := landDepsOut(t)
	gated := 0
	d.gate = func(string) (string, error) {
		gated++
		return "", nil
	}
	d.gateResult = func(string) *gateResult {
		return &gateResult{Gates: []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Log    string `json:"log"`
		}{{Name: "a", Status: "reused"}}}
	}
	if _, _, ok := gateHead(dir, d); !ok || !strings.Contains(stdout.String(), "reused the recorded pass of "+head[:7]) {
		t.Errorf("reused pass: ok=%v out=%q", ok, stdout.String())
	}
	d.gateResult = nil
	if _, _, ok := gateHead(dir, d); !ok || gated != 2 {
		t.Errorf("no result: ok=%v gated=%d", ok, gated)
	}
	gittest.Write(t, dir, "base.txt", "dirty\n")
	if _, _, ok := gateHead(dir, d); ok || gated != 2 {
		t.Errorf("dirty tree: ok=%v gated=%d", ok, gated)
	}
}

// pinnedPair makes app, whose ahead commit pins lib's ahead commit by git+ssh SHA, and lib.
func pinnedPair(t *testing.T) (app, lib string) {
	t.Helper()
	lib, _ = repoWithOrigin(t)
	gittest.Write(t, lib, "lib.txt", "x\n")
	gittest.Commit(t.Context(), t, lib, "lib change")
	sha := gittest.Head(t.Context(), t, lib)
	app, _ = repoWithOrigin(t)
	gittest.Write(t, app, "package.json", `{"dependencies":{"lib":"git+ssh://git@github.com/acme/lib.git#`+sha+`"}}`+"\n")
	gittest.Commit(t.Context(), t, app, "pin lib")
	return app, lib
}

// TestLandPushesPinnedRepoFirst pins that a repo whose package.json pins another run repo's unpushed commit lands after it.
func TestLandPushesPinnedRepoFirst(t *testing.T) {
	t.Parallel()
	app, lib := pinnedPair(t)
	d, stdout, _ := landDepsOut(t)
	if code := landRepos(t.Context(), []string{app, lib}, false, false, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	out := stdout.String()
	if li, ai := strings.Index(out, lib+": pushed"), strings.Index(out, app+": pushed"); li < 0 || ai < 0 || li > ai {
		t.Errorf("lib must be pushed before app: %q", out)
	}
}

// TestLandSkipsConsumerOfRedPinnedRepo pins that a consumer is not pushed when the repo it pins went red in the run.
func TestLandSkipsConsumerOfRedPinnedRepo(t *testing.T) {
	t.Parallel()
	app, lib := pinnedPair(t)
	d, stdout, _ := landDepsOut(t)
	d.gate = func(dir string) (string, error) {
		if dir == lib {
			return "gate: failed: unit -> /x.log\n", errors.New("exit 1")
		}
		return "", nil
	}
	if code := landRepos(t.Context(), []string{app, lib}, false, false, d); code != exitcode.LandRed {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), app+": skipped (pinned repo "+lib+" is red)") || strings.Contains(stdout.String(), app+": pushed") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

// TestLandDryRunPlansWithoutActing pins --dry-run: run order, route, gate status and ahead commits, with no gate, push or catch-up.
func TestLandDryRunPlansWithoutActing(t *testing.T) {
	t.Parallel()
	app, lib := pinnedPair(t)
	libTip := strings.TrimSpace(gitOut(t, lib, "rev-parse", "--short", "HEAD"))
	d, stdout, _ := landDepsOut(t)
	gated := false
	d.gate = func(string) (string, error) {
		gated = true
		return "", nil
	}
	d.wouldReuse = func(dir, _ string) bool { return dir == lib }
	runLandOK(t, d, "", "--dry-run", "--repos", app, lib)
	out := stdout.String()
	wantLib := "1. " + lib + ": would push (gate: would reuse pass; 1 ahead)\n   " + libTip + " lib change\n"
	if !strings.HasPrefix(out, wantLib) || !strings.Contains(out, "2. "+app+": would push (gate: would run; 1 ahead)") {
		t.Errorf("stdout = %q", out)
	}
	if gated {
		t.Error("dry run gated")
	}
	if ahead := strings.TrimSpace(gitOut(t, lib, "rev-list", "--count", "@{u}..HEAD")); ahead != "1" {
		t.Errorf("lib ahead = %s after dry run; want 1", ahead)
	}

	stdout.Reset()
	if code := runLandWith(t.Context(), "", []string{"--dry-run", "--json", "--repos", app}, d); code != exitcode.Success {
		t.Fatalf("json code = %v", code)
	}
	var got struct {
		Repos []landDryRunRepo `json:"repos"`
	}
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil || len(got.Repos) != 1 || got.Repos[0].Route != "push" || got.Repos[0].Gate != "would run" || len(got.Repos[0].Ahead) != 1 {
		t.Errorf("json = %q (%v)", stdout.String(), err)
	}
	if code := runLandWith(t.Context(), "", []string{"--dry-run", "--install", "--repos", app}, d); code != exitcode.InvalidUsage {
		t.Errorf("--dry-run --install = %v; want usage error", code)
	}
}

func TestLandDryRunJSONAheadEmptyAtUpstream(t *testing.T) {
	t.Parallel()
	even, _ := repoWithOrigin(t)
	d, stdout, _ := landDepsOut(t)
	runLandOK(t, d, "", "--dry-run", "--json", "--repos", even)
	if !regexp.MustCompile(`"ahead":\s*\[\]`).MatchString(stdout.String()) {
		t.Errorf("json = %q; want \"ahead\":[]", stdout.String())
	}
}

func TestLandNoGateBehindSkipsInsteadOfRebasing(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "theirs.txt", "theirs\n", "theirs")
	gittest.Write(t, dir, "ours.txt", "ours\n")
	gittest.Commit(t.Context(), t, dir, "ours")
	originBefore := gittest.Head(t.Context(), t, bare)
	headBefore := gittest.Head(t.Context(), t, dir)

	d, stdout, _ := landDepsOut(t)
	d.noGate = true
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != exitcode.LandSkipped || !strings.Contains(stdout.String(), "skipped (behind 1; --no-gate") {
		t.Fatalf("code = %v stdout=%q; want 14 with the no-gate skip", code, stdout.String())
	}
	if got := gittest.Head(t.Context(), t, bare); got != originBefore {
		t.Errorf("origin moved to %s", got)
	}
	if got := gittest.Head(t.Context(), t, dir); got != headBefore {
		t.Errorf("HEAD rebased to %s", got)
	}
}

func TestLandBehindWithConflictingRebaseIsAborted(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "base.txt", "theirs\n", "theirs")
	gittest.Write(t, dir, "base.txt", "ours\n")
	gittest.Commit(t.Context(), t, dir, "ours")
	originBefore := gittest.Head(t.Context(), t, bare)

	d, stdout, _ := landDepsOut(t)
	if code := landRepos(t.Context(), []string{dir}, false, false, d); code != exitcode.LandSkipped || !strings.Contains(stdout.String(), ": skipped (behind 1, rebase not clean)") {
		t.Fatalf("code = %v stdout=%q; want 14 with the rebase skip", code, stdout.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "rebase-merge")); err == nil {
		t.Error("checkout left mid-rebase")
	}
	if got := gittest.Head(t.Context(), t, bare); got != originBefore {
		t.Error("skipped land pushed")
	}
}

func TestInstallPushedReposSkipsWhenHeadIsNotPushed(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	marker := filepath.Join(t.TempDir(), "installed")
	makefile := ".PHONY: install\ninstall:\n\t@touch " + marker + "\n"
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(makefile), 0o600); err != nil {
		t.Fatal(err)
	}
	d, stdout, _ := landDepsOut(t)
	res := landResult{Repo: dir, Kind: landPushed, SHA: strings.Repeat("0", 40)}
	if !installPushedRepos(t.Context(), []landResult{res}, d) {
		t.Error("install of an unpushed HEAD did not report failure")
	}
	if !strings.Contains(stdout.String(), ": skipped install (HEAD ") {
		t.Errorf("stdout = %q; want the skipped-install line", stdout.String())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("make install ran for a HEAD that was never pushed")
	}
}

func TestFastForwardDefaultAfterMergeLeavesOtherBranch(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "merged.txt", "from-pr\n", "merged via pr")
	gitOut(t, dir, "checkout", "-q", "-b", "feat")
	before := gittest.Head(t.Context(), t, dir)

	d, _, stderr := landDepsOut(t)
	fastForwardDefaultAfterMerge(dir, "main", d)
	if got := gittest.Head(t.Context(), t, dir); got != before {
		t.Errorf("feat moved %s -> %s", before, got)
	}
	if !strings.Contains(stderr.String(), "(on feat, not main)") {
		t.Errorf("stderr = %q; want the on-feat refusal", stderr.String())
	}
}

func TestCherryUpstreamRefusesUnpushedCommits(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	d := testLandDeps(t)
	gitOut(t, dir, "branch", "same")
	if !cherryUpstream(dir, "main", "same", d) {
		t.Error("branch at origin/main: want every commit upstream")
	}
	gitOut(t, dir, "checkout", "-q", "-b", "feat")
	gittest.Write(t, dir, "feat.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "feat only")
	if cherryUpstream(dir, "main", "feat", d) {
		t.Error("branch with a commit absent from origin/main reported upstream; branch -D would drop it")
	}
}

// TestLandSerializesPerRepo pins that two lands of one repo do not gate at once: the second waits, then finds nothing ahead.
func TestLandSerializesPerRepo(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "new.txt", "new\n")
	gitOut(t, dir, "add", "new.txt")
	gitOut(t, dir, "commit", "-q", "-m", "new")
	var gates, inFlight, maxInFlight atomic.Int32
	waiting := &firstWrite{ch: make(chan struct{})}
	gate := func(string) (string, error) {
		gates.Add(1)
		n := inFlight.Add(1)
		for m := maxInFlight.Load(); n > m && !maxInFlight.CompareAndSwap(m, n); m = maxInFlight.Load() {
		}
		// Hold the gate until the other lander reports it is waiting on the land lock.
		<-waiting.ch
		inFlight.Add(-1)
		return "", nil
	}
	var wg sync.WaitGroup
	results := make([]landResult, 2)
	for i := range results {
		d := testLandDeps(t)
		d.gate = gate
		d.lockNotice, d.lockAfter = waiting, time.Millisecond
		wg.Go(func() { results[i] = landOne(dir, d) })
	}
	wg.Wait()
	if gates.Load() != 1 || maxInFlight.Load() != 1 {
		t.Errorf("gates = %d, max in flight = %d; want 1, 1 (%+v)", gates.Load(), maxInFlight.Load(), results)
	}
}

// firstWrite closes ch on its first Write, so a test can key on a notice instead of a sleep.
type firstWrite struct {
	once sync.Once
	ch   chan struct{}
}

func (w *firstWrite) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.ch) })
	return len(p), nil
}

// lockProbe records the watched git verbs that ran while no rgit commit held the checkout's commit
// lock: a sibling rgit commit could have landed inside such a call.
type lockProbe struct {
	inner gitRunner
	watch map[string]bool
	mu    sync.Mutex
	free  []string
}

func (p *lockProbe) run(dir string, args ...string) (string, error) {
	if p.watch[args[0]] {
		gitDir, err := gitx.New(dir).AbsoluteGitDir(context.Background())
		if err != nil {
			return "", err
		}
		f, err := os.OpenFile(filepath.Join(gitDir, "rgit-commit.lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return "", err
		}
		err = gitx.LockFile(f)
		_ = f.Close()
		if !gitx.LockBusy(err) {
			p.mu.Lock()
			p.free = append(p.free, strings.Join(args, " "))
			p.mu.Unlock()
		}
	}
	return p.inner.run(dir, args...)
}

func (p *lockProbe) assertAlwaysLocked(t *testing.T) {
	t.Helper()
	if len(p.free) > 0 {
		t.Errorf("git ran without the commit lock: %q", p.free)
	}
}

func TestLandBehindRebaseAndAbortHoldTheCommitLock(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "base.txt", "theirs\n", "theirs")
	gittest.Write(t, dir, "base.txt", "ours\n")
	gittest.Commit(t.Context(), t, dir, "ours")
	d := testLandDeps(t)
	probe := &lockProbe{inner: d.git, watch: map[string]bool{"pull": true, "rebase": true}}
	d.git = probe
	if res := landOne(dir, d); res.Kind != landSkipped {
		t.Fatalf("kind = %v lines=%v", res.Kind, res.Lines)
	}
	probe.assertAlwaysLocked(t)
}

func TestLandBranchRebaseAndAbortHoldTheWorktreeCommitLock(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	_, _ = branchWorktree(t, dir, "feat", "base.txt", "branch\n")
	gittest.Write(t, dir, "base.txt", "mainline\n")
	gittest.Commit(t.Context(), t, dir, "mainline")
	d := testLandDeps(t)
	d.stdout, d.stderr = &strings.Builder{}, &strings.Builder{}
	probe := &lockProbe{inner: d.git, watch: map[string]bool{"rebase": true}}
	d.git = probe
	if code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d); code != exitcode.LandConflict {
		t.Fatalf("code = %v; want conflict", code)
	}
	probe.assertAlwaysLocked(t)
}

func TestResetToRemoteHoldsTheCommitLock(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, f := prRouteDeps(t, dir, bare)
	f.number = 4
	probe := &lockProbe{inner: d.git, watch: map[string]bool{"reset": true}}
	d.git = probe
	if res := landOne(dir, d); res.Kind != landPR {
		t.Fatalf("kind = %v lines=%v", res.Kind, res.Lines)
	}
	probe.assertAlwaysLocked(t)
}

// TestLandBranchMergeFailureIsNotLanded pins that a failed merge --ff-only (an untracked main file the
// branch adds) exits non-zero, keeps main, the branch and its worktree, and prints one "error:" prefix.
func TestLandBranchMergeFailureIsNotLanded(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--branch", "feat"}, {"--branch", "feat", "--push"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			dir, _ := repoWithOrigin(t)
			wt, _ := branchWorktree(t, dir, "feat", "feat.txt", "branch\n")
			gittest.Write(t, dir, "feat.txt", "untracked on main\n")
			before := gittest.Head(t.Context(), t, dir)

			d, stdout, stderr := landDepsOut(t)
			code := runLandWith(t.Context(), dir, args, d)
			if code == exitcode.Success {
				t.Fatalf("code = %v stdout=%q stderr=%q; want a failure", code, stdout.String(), stderr.String())
			}
			if strings.Contains(stderr.String(), "error: error:") {
				t.Errorf("stderr = %q; want one error prefix", stderr.String())
			}
			if got := gittest.Head(t.Context(), t, dir); got != before {
				t.Errorf("main moved to %s", got)
			}
			if _, err := d.git.run(dir, "show-ref", "--verify", "--quiet", "refs/heads/feat"); err != nil {
				t.Error("branch feat deleted")
			}
			if _, err := os.Stat(wt); err != nil {
				t.Errorf("worktree removed: %v", err)
			}
		})
	}
}

// TestLandBranchJSONKeepsTheGateLogWhenNotEnqueued pins that --json still names the gate log and route when
// the PR stays un-enqueued (exit 4), since the gate already ran, and that local main is not reset.
func TestLandBranchJSONKeepsTheGateLogWhenNotEnqueued(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	fakeGitHubOrigin(t, dir, bare)
	_, _ = featWorktree(t, dir)
	d, stdout, stderr := landDepsOut(t)
	d.gh = &fakeGH{
		rules:  []string{"pull_request"},
		url:    "https://github.com/acme/demo/pull/4",
		number: 4,
		prs:    []prInfo{{State: "OPEN", URL: "https://github.com/acme/demo/pull/4"}},
	}
	if code := runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push", "--json"}, d); code != exitcode.LandNotEnqueued {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	var got landBranchJSON
	if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil || got.Log == "" || got.Route == "" {
		t.Errorf("stdout = %q (%v); want the gate log and a route", stdout.String(), err)
	}
	if tip := strings.TrimSpace(gitOut(t, dir, "log", "-1", "--pretty=%s")); tip != "feat" {
		t.Errorf("local main reset to %q although the PR is not enqueued", tip)
	}
}

// editAfterStop edits a tracked file once git pull --rebase has stopped, the
// way a sibling session could while the stopped rebase waits for its abort.
type editAfterStop struct {
	gitRunner
	t    *testing.T
	file string
}

func (e editAfterStop) run(dir string, args ...string) (string, error) {
	out, err := e.gitRunner.run(dir, args...)
	if err != nil && len(args) > 0 && args[0] == "pull" {
		gittest.Write(e.t, dir, e.file, "sibling edit\n")
	}
	return out, err
}

// TestPullRebaseAbortKeepsSiblingTrackedEdit pins that aborting a failed
// pull --rebase never discards a tracked edit made while it sat stopped.
func TestPullRebaseAbortKeepsSiblingTrackedEdit(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "other.txt", "other\n")
	gittest.Commit(t.Context(), t, dir, "other")
	gitOut(t, dir, "push", "origin", "HEAD")

	pushToOrigin(t, bare, "base.txt", "remote\n", "remote")

	gittest.Write(t, dir, "base.txt", "local\n")
	gittest.Commit(t.Context(), t, dir, "local")

	d := testLandDeps(t)
	d.git = editAfterStop{gitRunner: d.git, t: t, file: "other.txt"}
	if pullRebase(dir, d) {
		t.Fatal("pullRebase succeeded; want a conflicting rebase")
	}
	got, err := os.ReadFile(filepath.Join(dir, "other.txt"))
	if err != nil || string(got) != "sibling edit\n" {
		t.Errorf("other.txt = %q (%v); want the sibling edit kept", got, err)
	}
}

func TestPushRetryingDropRetriesOnlyADroppedConnection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		first string
		calls int
	}{
		{"dropped after a long hook", "send-pack: unexpected disconnect while reading sideband packet\nfatal: the remote end hung up unexpectedly", 2},
		{"rejected", "! [rejected] main -> main (fetch first)", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := 0
			d := testLandDeps(t)
			d.git = &fakeGitRunner{respond: func(string, []string) (string, error) {
				n++
				if n == 1 {
					return tc.first, errors.New("exit 1")
				}
				return "", nil
			}}
			_, err := pushRetryingDrop(d, "/r", "push")
			if n != tc.calls || (tc.calls == 2) != (err == nil) {
				t.Errorf("calls = %d err = %v; want %d calls", n, err, tc.calls)
			}
		})
	}
}

func TestLandDrainSkipsReposNotStarted(t *testing.T) {
	t.Parallel()
	first, _ := repoWithOrigin(t)
	second, secondBare := repoWithOrigin(t)
	for _, dir := range []string{first, second} {
		gittest.Write(t, dir, "ahead.txt", "x\n")
		gittest.Commit(t.Context(), t, dir, "ahead")
	}
	before := gittest.Head(t.Context(), t, secondBare)

	d, stdout, _ := landDepsOut(t)
	d.draining = new(atomic.Bool)
	gated := 0
	d.gate = func(string) (string, error) {
		gated++
		d.draining.Store(true)
		return "", nil
	}
	landRepos(t.Context(), []string{first, second}, false, false, d)
	out := stdout.String()
	if gated != 1 || !strings.Contains(out, ": pushed ") || !strings.Contains(out, ": skipped (draining)") {
		t.Fatalf("gated=%d stdout=%q", gated, out)
	}
	if after := gittest.Head(t.Context(), t, secondBare); after != before && strings.Contains(out, second+": skipped") {
		t.Errorf("skipped repo's origin moved to %s", after)
	}
}

func TestPruneGateLogs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for name, age := range map[string]time.Duration{"old.log": 15 * 24 * time.Hour, "new.log": 24 * time.Hour, "old.txt": 15 * 24 * time.Hour} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	pruneGateLogs(dir, now)
	for name, want := range map[string]bool{"old.log": false, "new.log": true, "old.txt": true} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s exists = %v; want %v", name, err == nil, want)
		}
	}
}

func TestGateResultReused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		json string
		want bool
	}{
		"all reused":   {`{"code":0,"gates":[{"name":"a","status":"reused"}]}`, true},
		"one ran":      {`{"code":0,"gates":[{"name":"a","status":"reused"},{"name":"b","status":"passed"}]}`, false},
		"nothing":      {`{"code":0}`, false},
		"failed reuse": {`{"code":1,"gates":[{"name":"a","status":"reused"}]}`, false},
	} {
		var r gateResult
		if err := json.Unmarshal([]byte(tc.json), &r); err != nil {
			t.Fatal(err)
		}
		if got := r.reused(); got != tc.want {
			t.Errorf("%s: reused = %v; want %v", name, got, tc.want)
		}
	}
}

// An interrupt during a later repo must still print the repos already pushed:
// the pushed line is what the caller records and watches CI from.
func TestLandRepos_InterruptKeepsPushedLines(t *testing.T) {
	t.Parallel()
	a, _ := repoWithOrigin(t)
	b, _ := repoWithOrigin(t)
	for _, r := range []string{a, b} {
		gittest.Write(t, r, "ahead.txt", "x\n")
		gittest.Commit(t.Context(), t, r, "ahead")
	}
	ctx, cancel := context.WithCancel(t.Context())
	var stdout, stderr strings.Builder
	d := defaultLandDeps(ctx, &stdout, &stderr)
	cache := t.TempDir()
	d.cacheHome = func() string { return cache }
	d.jobs = 1
	d.gh = &fakeGH{}
	d.clock = &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	n := 0
	d.gate = func(string) (string, error) {
		n++
		if n == 2 {
			cancel()
			return "", context.Canceled
		}
		return "", nil
	}
	code := landSignalExit(landRepos(ctx, []string{a, b}, false, false, d), d)
	if code != exitcode.Interrupted {
		t.Fatalf("code = %v; want Interrupted", code)
	}
	if !strings.Contains(stdout.String(), "pushed ") {
		t.Errorf("stdout = %q; want the first repo's pushed line", stdout.String())
	}
}

// Land's own git calls (fetch, pull, push, the hook probe) must not prompt for
// credentials when stdin is not a terminal.
func TestExecGit_DisablesCredentialPrompt(t *testing.T) {
	t.Setenv("GIT_TERMINAL_PROMPT", "")
	if err := os.Unsetenv("GIT_TERMINAL_PROMPT"); err != nil {
		t.Fatal(err)
	}
	log, bin := gittest.TerminalPromptLog(t)
	t.Setenv("PATH", bin)
	dir, _ := repoWithOrigin(t)
	if _, err := (execGit{}).run(dir, "fetch", "-q", "origin"); err != nil {
		t.Fatal(err)
	}
	hasPrePushHook(t.Context(), dir)
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(raw))
	// repoWithOrigin's own setup calls run before the shim could be told apart,
	// so only the last two (fetch and the hook probe) are land's.
	if len(lines) < 2 {
		t.Fatalf("shim saw %v", lines)
	}
	for _, v := range lines[len(lines)-2:] {
		if v != "0" {
			t.Errorf("land's git saw GIT_TERMINAL_PROMPT=%q; want 0 (all: %v)", v, lines)
		}
	}
}

// A dry run must report the untracked-files refusal a real land would hit.
func TestLandDryRunReportsUntrackedFiles(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	gittest.Write(t, dir, "untracked.txt", "u\n")
	d, stdout, _ := landDepsOut(t)
	runLandWith(t.Context(), "", []string{"--dry-run", "--repos", dir}, d)
	if out := stdout.String(); !strings.Contains(out, "skipped (untracked files (untracked.txt)") {
		t.Errorf("stdout = %q; want the untracked-files skip", out)
	}
}

// On the reused-pass route gateHead returns before its own moved-check, so
// landOne's re-check is the only guard against pushing a HEAD that changed
// after the recorded pass was read.
func TestLandOneRefusesHeadMovedAfterReusedPass(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d := testLandDeps(t)
	d.gate = func(string) (string, error) {
		gittest.Write(t, dir, "sibling.txt", "s\n")
		gittest.Commit(t.Context(), t, dir, "sibling")
		return "", nil
	}
	res := landOne(dir, d)
	if res.Kind != landRed || !strings.Contains(strings.Join(res.Lines, "\n"), "HEAD moved during the gate") {
		t.Errorf("kind = %v lines = %v; want red HEAD moved", res.Kind, res.Lines)
	}
	if left := strings.TrimSpace(gitOut(t, dir, "rev-list", "--count", "@{u}..HEAD")); left != "2" {
		t.Errorf("%s commits unpushed; want both still ahead", left)
	}
}

// landExit's order is red, not enqueued, install failed, skipped; a flag pair
// pins each adjacent step.
func TestLandExitPrecedence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                     string
		red, installFailed, blocked, notEnqueued bool
		want                                     exitcode.Code
	}{
		{"red beats not enqueued", true, false, false, true, exitcode.LandRed},
		{"not enqueued beats install failed", false, true, false, true, exitcode.LandNotEnqueued},
		{"install failed beats skipped", false, true, true, false, exitcode.LandInstallFailed},
	} {
		if got := landExit(tc.red, tc.installFailed, tc.blocked, tc.notEnqueued); got != tc.want {
			t.Errorf("%s: landExit = %v; want %v", tc.name, got, tc.want)
		}
	}
}

// A dry run must report the behind-with---no-gate refusal a real land would hit.
func TestLandDryRunReportsBehindWithNoGate(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "theirs.txt", "theirs\n", "theirs")
	gitOut(t, dir, "fetch", "-q")
	gittest.Write(t, dir, "ours.txt", "ours\n")
	gittest.Commit(t.Context(), t, dir, "ours")
	d, stdout, _ := landDepsOut(t)
	d.noGate = true
	runLandWith(t.Context(), "", []string{"--dry-run", "--no-gate", "--repos", dir}, d)
	if out := stdout.String(); !strings.Contains(out, "skipped (behind 1; --no-gate") {
		t.Errorf("stdout = %q; want the behind skip", out)
	}
}

// A repo behind upstream is rebased and gated by the real land, so the dry run
// must not promise to reuse the recorded pass of the pre-rebase commit.
func TestLandDryRunBehindPlansRebaseAndGate(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	pushToOrigin(t, bare, "theirs.txt", "theirs\n", "theirs")
	gitOut(t, dir, "fetch", "-q")
	gittest.Write(t, dir, "ours.txt", "ours\n")
	gittest.Commit(t.Context(), t, dir, "ours")
	d, stdout, _ := landDepsOut(t)
	d.wouldReuse = func(string, string) bool { return true }
	runLandWith(t.Context(), "", []string{"--dry-run", "--repos", dir}, d)
	if out := stdout.String(); !strings.Contains(out, "would run (after rebasing onto 1 upstream commits)") || strings.Contains(out, "reuse") {
		t.Errorf("stdout = %q; want a gate that runs after the rebase", out)
	}
}

func TestLandBranchPRBodyListsBranchCommit(t *testing.T) {
	t.Parallel()
	for _, dirty := range []bool{false, true} {
		t.Run(fmt.Sprintf("dirty=%t", dirty), func(t *testing.T) {
			t.Parallel()
			dir, bare := repoWithOrigin(t)
			wt := filepath.Join(t.TempDir(), "wt")
			gitOut(t, dir, "worktree", "add", "-b", "feat", wt)
			gittest.Write(t, wt, "feat.txt", "feat\n")
			gitOut(t, wt, "add", "feat.txt")
			gitOut(t, wt, "commit", "-q", "-m", "feat: the branch commit")
			if dirty {
				gittest.Write(t, dir, "base.txt", "base\ndirty\n")
			}
			d, f := prRouteDeps(t, dir, bare)
			f.number = 4
			var stdout, stderr strings.Builder
			d.stdout, d.stderr = &stdout, &stderr
			runLandWith(t.Context(), dir, []string{"--branch", "feat", "--push"}, d)
			if len(f.bodies) != 1 || f.bodies[0] != "- feat: the branch commit" {
				t.Errorf("PR bodies = %q stderr=%q", f.bodies, stderr.String())
			}
		})
	}
}

func TestLandWorktreeBlockerNamedStash(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt := ignoredWorktree(t, dir)
	gitOut(t, dir, "merge", "-q", "--ff-only", "feat")
	d := testLandDeps(t)
	def := strings.TrimSpace(gitOut(t, dir, "rev-parse", "--abbrev-ref", "HEAD"))
	prep := landBranchPrep{repo: dir, branch: "feat", def: def, wt: wt}
	for _, msg := range []string{"WIP on feat: abc1234 subject", "On feat: named"} {
		commit := strings.TrimSpace(gitOut(t, dir, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", msg))
		gitOut(t, dir, "update-ref", "--create-reflog", "-m", msg, "refs/stash", commit)
		if got := landWorktreeBlocker(prep, d); !strings.Contains(got, "stash for feat") {
			t.Errorf("%q: blocker = %q", msg, got)
		}
		gitOut(t, dir, "update-ref", "-d", "refs/stash")
	}
}

func TestLandRejectsWait(t *testing.T) {
	t.Parallel()
	d, _, stderr := landDepsOut(t)
	if code := runLandWith(t.Context(), t.TempDir(), []string{"--wait"}, d); code != exitcode.InvalidUsage {
		t.Errorf("--wait = %v; want InvalidUsage", code)
	}
	if !strings.Contains(stderr.String(), `unrecognized argument "--wait"`) {
		t.Errorf("stderr = %q", stderr.String())
	}
}

// A branch already descended from main must not be rebased: a plain rebase flattens its merge
// commits and replays the conflict one of them had resolved.
func TestLandBranchKeepsResolvedMergeOfDescendant(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	wt := filepath.Join(t.TempDir(), "wt")
	gitOut(t, dir, "worktree", "add", "-b", "feat", wt)
	gittest.Write(t, wt, "base.txt", "feat\n")
	gitOut(t, wt, "commit", "-q", "-am", "feat")
	gitOut(t, wt, "branch", "side", "main")
	gitOut(t, wt, "checkout", "-q", "side")
	gittest.Write(t, wt, "base.txt", "side\n")
	gitOut(t, wt, "commit", "-q", "-am", "side")
	gitOut(t, wt, "checkout", "-q", "feat")
	if _, err := gittest.GitErr(t.Context(), t, wt, "merge", "--no-ff", "-q", "side"); err == nil {
		t.Fatal("setup merge did not conflict")
	}
	gittest.Write(t, wt, "base.txt", "resolved\n")
	gitOut(t, wt, "commit", "-q", "-a", "-m", "merge side")

	d, _, _ := landDepsOut(t)
	runLandOK(t, d, dir, "--branch", "feat")
	got, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	if err != nil || string(got) != "resolved\n" {
		t.Errorf("base.txt = %q (%v); want the merge's resolution", got, err)
	}
}

// TestLandStreamEmitsRepoLinesThenFinalObject pins --stream: one repo line per repo in run order, then the unchanged object.
func TestLandStreamEmitsRepoLinesThenFinalObject(t *testing.T) {
	t.Parallel()
	a, _ := repoWithOrigin(t)
	b, _ := repoWithOrigin(t)
	d, stdout, _ := landDepsOut(t)
	if code := runLandWith(t.Context(), "", []string{"--json", "--stream", "--no-gate", a, b}, d); code != exitcode.Success && code != exitcode.LandSkipped {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	// Neither repo is ahead, so neither starts a step.
	if len(lines) != 4 || lines[0] != `{"starts":true}` {
		t.Fatalf("lines = %q; want the header, 2 repo lines and the final object", lines)
	}
	lines = lines[1:]
	var final landJSON
	if err := json.Unmarshal([]byte(lines[2]), &final); err != nil || len(final.Repos) != 2 {
		t.Fatalf("final = %q err=%v", lines[2], err)
	}
	for i, path := range []string{final.Repos[0].Path, final.Repos[1].Path} {
		var got landStreamLine
		if err := json.Unmarshal([]byte(lines[i]), &got); err != nil || got.Repo != final.Repos[i] || got.Repo.Path != path {
			t.Errorf("line %d = %q err=%v; want %+v", i, lines[i], err, final.Repos[i])
		}
	}
	var stderr strings.Builder
	d.stderr = &stderr
	if code := runLandWith(t.Context(), "", []string{"--stream", a}, d); code != exitcode.InvalidUsage {
		t.Errorf("--stream without --json: code = %v", code)
	}
}

// TestLandStreamStartLines pins the lines that move a repo out of the queue: before its gate and before its push.
func TestLandStreamStartLines(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		args  []string
		red   bool
		steps []string
	}{
		{"gated", nil, false, []string{"gate", "push"}},
		{"no gate", []string{"--no-gate"}, false, []string{"push"}},
		{"red gate", nil, true, []string{"gate"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := repoWithOrigin(t)
			gittest.Write(t, dir, "base.txt", "more\n")
			gitOut(t, dir, "commit", "-q", "-am", "more")
			d, stdout, _ := landDepsOut(t)
			d.gate = func(string) (string, error) {
				if tc.red {
					return "boom\n", errors.New("exit 1")
				}
				return "", nil
			}
			runLandWith(t.Context(), "", append(append([]string{"--json", "--stream"}, tc.args...), dir), d)
			lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
			if len(lines) != len(tc.steps)+3 {
				t.Fatalf("lines = %q; want header, %v, result, final", lines, tc.steps)
			}
			var res landStreamLine
			if err := json.Unmarshal([]byte(lines[len(lines)-2]), &res); err != nil || res.Repo.Path == "" {
				t.Fatalf("result line = %q err=%v", lines[len(lines)-2], err)
			}
			for i, step := range tc.steps {
				if want := `{"start":{"path":"` + res.Repo.Path + `","step":"` + step + `"}}`; lines[i+1] != want {
					t.Errorf("line %d = %s; want %s", i+1, lines[i+1], want)
				}
			}
		})
	}
}

func releaseDeps(t *testing.T) (landDeps, *strings.Builder, *strings.Builder) {
	t.Helper()
	return landDepsOut(t)
}

func TestReleaseBumpsPackageJSONAndPyproject(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "package.json", "{\n  \"name\": \"x\",\n  \"version\": \"1.2.3\"\n}\n")
	gittest.Write(t, dir, "pyproject.toml", "[project]\nname = \"x\"\nversion = \"1.2.3\"\n[tool.other]\nversion = \"9\"\n")
	gittest.Write(t, dir, "build/config.yml", "version: \"3\"\ninfo:\n  # c\n  version: \"1.2.3\" # app\n  name: x\nother:\n  version: 9\n")
	gittest.Write(t, dir, "apps/x/build/config.yml", "info:\n  version: 1.2.3\n")
	gittest.Write(t, dir, "build/noinfo/build/config.yml", "version: 1.2.3\n")
	gittest.Write(t, dir, "cmd/x.go", "package main\nvar Version = \"1.2.3\"\n")
	gittest.Write(t, dir, "vendor/dep/v.go", "package dep\nvar Version = \"9.9.9\"\n")
	gittest.Write(t, dir, "testdata/pkg/v.go", "package pkg\nvar Version = \"8.8.8\"\n")
	gittest.Write(t, dir, "third_party/lib/v.go", "package lib\nvar Version = \"7.7.7\"\n")
	gittest.Write(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- thing\n")
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo rel-bin\n")
	gittest.Commit(t.Context(), t, dir, "add manifests")
	gitOut(t, dir, "push", "origin", "HEAD")

	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0"}, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	read := func(f string) string {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("package.json"); !strings.Contains(got, `"version": "1.3.0"`) {
		t.Errorf("package.json = %q", got)
	}
	if got := read("pyproject.toml"); !strings.Contains(got, "version = \"1.3.0\"") || !strings.Contains(got, "version = \"9\"") {
		t.Errorf("pyproject.toml = %q", got)
	}
	if got := read("CHANGELOG.md"); !strings.Contains(got, "## [Unreleased]\n\n## [1.3.0] - 2026-11-18\n") {
		t.Errorf("CHANGELOG.md = %q", got)
	}
	if got := read("build/config.yml"); got != "version: \"3\"\ninfo:\n  # c\n  version: \"1.3.0\" # app\n  name: x\nother:\n  version: 9\n" {
		t.Errorf("build/config.yml = %q", got)
	}
	if got := read("apps/x/build/config.yml"); got != "info:\n  version: 1.3.0\n" {
		t.Errorf("apps/x/build/config.yml = %q", got)
	}
	if got := read("build/noinfo/build/config.yml"); got != "version: 1.2.3\n" {
		t.Errorf("noinfo = %q", got)
	}
	if got := read("cmd/x.go"); !strings.Contains(got, `var Version = "1.3.0"`) {
		t.Errorf("cmd/x.go = %q", got)
	}
	if got := read("vendor/dep/v.go"); !strings.Contains(got, `var Version = "9.9.9"`) {
		t.Errorf("vendor/dep/v.go = %q", got)
	}
	if got := read("testdata/pkg/v.go"); !strings.Contains(got, `var Version = "8.8.8"`) {
		t.Errorf("testdata/pkg/v.go = %q", got)
	}
	if got := read("third_party/lib/v.go"); !strings.Contains(got, `var Version = "7.7.7"`) {
		t.Errorf("third_party/lib/v.go = %q", got)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--format=%s", "main")); got != "chore(release): v1.3.0" {
		t.Errorf("remote subject = %q", got)
	}
	head := gittest.Head(t.Context(), t, dir)
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v1.3.0^{commit}")); got != head {
		t.Errorf("remote tag at %s; want %s", got, head)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "cat-file", "-t", "v1.3.0")); got != "tag" {
		t.Errorf("tag type = %q; want annotated", got)
	}
	for _, want := range []string{"bumped package.json version", "bumped pyproject.toml version", "bumped build/config.yml info.version", "bumped apps/x/build/config.yml info.version", "bumped cmd/x.go var Version", ": tagged v1.3.0 at ", ": installed rel-bin"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout missing %q: %q", want, stdout)
		}
	}
}

func TestReleaseRetriesAfterRedGateWithoutDuplicateCommit(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "package.json", "{\n  \"name\": \"x\",\n  \"version\": \"0.2.0\"\n}\n")
	gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@echo rel-bin\n")
	gittest.Commit(t.Context(), t, dir, "manifest")
	gitOut(t, dir, "push", "origin", "HEAD")

	d, stdout, stderr := releaseDeps(t)
	d.gate = func(string) (string, error) { return "gate: failed: unit\n", errors.New("exit 1") }
	if code := runReleaseWith(t.Context(), dir, []string{"v0.3.0"}, d); code != exitcode.LandRed {
		t.Fatalf("first code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	first := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	if got := strings.TrimSpace(gitOut(t, dir, "log", "-1", "--format=%s")); got != "chore(release): v0.3.0" {
		t.Fatalf("first subject = %q", got)
	}

	d2, stdout2, stderr2 := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v0.3.0"}, d2); code != exitcode.Success {
		t.Fatalf("retry code = %v stdout=%q stderr=%q", code, stdout2, stderr2)
	}
	second := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	if first != second {
		t.Errorf("retry made a second commit: %s then %s\n%s", first, second, gitOut(t, dir, "log", "--oneline", "-5"))
	}
	if got := strings.TrimSpace(gitOut(t, dir, "log", "--grep=chore(release): v0.3.0", "--format=%H")); got != first {
		t.Errorf("release commits = %q", got)
	}
	if strings.Contains(stdout2.String(), "no version site found") {
		t.Errorf("retry tagged-only: %q", stdout2)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "v0.3.0^{commit}")); got != first {
		t.Errorf("tag at %s; want %s", got, first)
	}
}

func TestReleaseRefusesMultipleGoVersion(t *testing.T) {
	t.Parallel()
	dir, _ := repoWithOrigin(t)
	gittest.Write(t, dir, "a.go", "package a\nvar Version = \"1.0.0\"\n")
	gittest.Write(t, dir, "b.go", "package b\nvar Version = \"1.0.0\"\n")
	gittest.Write(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- thing\n")
	gittest.Commit(t.Context(), t, dir, "two Version vars")
	gitOut(t, dir, "push", "origin", "HEAD")
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v1.1.0"}, d); code != exitcode.GitFailure {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr.String(), "multiple Go var Version files") {
		t.Errorf("stderr = %q", stderr)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "log", "-1", "--format=%s")); got == "chore(release): v1.1.0" {
		t.Errorf("refused release still committed")
	}
}

func TestReleaseRefusesExistingTag(t *testing.T) {
	t.Parallel()
	for _, where := range []string{"local", "remote"} {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			dir, bare := repoWithOrigin(t)
			if where == "local" {
				gitOut(t, dir, "tag", "v2.0.0")
			} else {
				gitOut(t, dir, "push", "origin", "HEAD:refs/tags/v2.0.0")
			}
			d, stdout, stderr := releaseDeps(t)
			if code := runReleaseWith(t.Context(), dir, []string{"v2.0.0"}, d); code != exitcode.LandSkipped {
				t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
			}
			if !strings.Contains(stderr.String(), "refused: tag v2.0.0 exists") {
				t.Errorf("stderr = %q", stderr)
			}
			if got := strings.TrimSpace(gitOut(t, bare, "log", "-1", "--format=%s", "main")); got == "chore(release): v2.0.0" {
				t.Errorf("a refused release pushed a release commit")
			}
		})
	}
}

func seedReleasable(t *testing.T, dir string) {
	t.Helper()
	gittest.Write(t, dir, "package.json", "{\n  \"name\": \"x\",\n  \"version\": \"1.2.3\"\n}\n")
	gittest.Write(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- thing\n")
	gittest.Commit(t.Context(), t, dir, "manifests")
	gitOut(t, dir, "push", "origin", "HEAD")
}

func TestReleaseRefusesDirtyWrongBranchBehindAndNoUpstream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, dir, bare string)
		reason string
	}{
		{
			name: "dirty",
			setup: func(t *testing.T, dir, _ string) {
				gittest.Write(t, dir, "base.txt", "dirty\n")
			},
			reason: "dirty tracked files: base.txt",
		},
		{
			name: "wrong-branch",
			setup: func(t *testing.T, dir, _ string) {
				gitOut(t, dir, "checkout", "-q", "-b", "feat")
			},
			reason: "on feat, not main",
		},
		{
			name: "behind",
			setup: func(t *testing.T, dir, bare string) {
				pushToOrigin(t, bare, "ahead.txt", "theirs\n", "upstream ahead")
			},
			reason: "main is behind its upstream by 1",
		},
		{
			name: "no-upstream",
			setup: func(t *testing.T, dir, _ string) {
				gitOut(t, dir, "branch", "--unset-upstream")
			},
			reason: "no upstream",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, bare := repoWithOrigin(t)
			seedReleasable(t, dir)
			tc.setup(t, dir, bare)
			head := gittest.Head(t.Context(), t, dir)
			index := strings.TrimSpace(gitOut(t, dir, "write-tree"))
			tags := gitOut(t, dir, "tag", "-l")
			d, stdout, stderr := releaseDeps(t)
			if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0"}, d); code != exitcode.LandSkipped {
				t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
			}
			if !strings.Contains(stderr.String(), "refused:") || !strings.Contains(stderr.String(), tc.reason) {
				t.Errorf("stderr = %q; want refused %q", stderr, tc.reason)
			}
			if got := gittest.Head(t.Context(), t, dir); got != head {
				t.Errorf("HEAD moved %s -> %s", head, got)
			}
			if got := strings.TrimSpace(gitOut(t, dir, "write-tree")); got != index {
				t.Errorf("index tree moved %s -> %s", index, got)
			}
			if got := gitOut(t, dir, "tag", "-l"); got != tags {
				t.Errorf("tags = %q; want %q", got, tags)
			}
		})
	}
}

func TestReleaseRedGateAndPRRouteDoNotTag(t *testing.T) {
	t.Parallel()
	t.Run("red-gate", func(t *testing.T) {
		t.Parallel()
		dir, bare := repoWithOrigin(t)
		seedReleasable(t, dir)
		origin := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main"))
		d, stdout, stderr := releaseDeps(t)
		d.gate = func(string) (string, error) {
			return "", errors.New("gate red")
		}
		if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0"}, d); code != exitcode.LandRed {
			t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
		}
		if got := strings.TrimSpace(gitOut(t, bare, "rev-parse", "main")); got != origin {
			t.Errorf("origin moved %s -> %s", origin, got)
		}
		if got := strings.TrimSpace(gitOut(t, dir, "tag", "-l", "v1.3.0")); got != "" {
			t.Errorf("local tag %q; want none", got)
		}
		if got := strings.TrimSpace(gitOut(t, bare, "tag", "-l", "v1.3.0")); got != "" {
			t.Errorf("remote tag %q; want none", got)
		}
	})
	t.Run("pr-route", func(t *testing.T) {
		t.Parallel()
		dir, bare := repoWithOrigin(t)
		seedReleasable(t, dir)
		d, _ := prRouteDeps(t, dir, bare)
		d.git = lsRemoteTagsOnBare{d.git, bare}
		var stdout, stderr strings.Builder
		d.stdout, d.stderr = &stdout, &stderr
		if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0"}, d); code != exitcode.LandSkipped {
			t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "not pushed directly") {
			t.Errorf("stderr = %q", stderr.String())
		}
		if got := strings.TrimSpace(gitOut(t, dir, "tag", "-l", "v1.3.0")); got != "" {
			t.Errorf("local tag %q; want none", got)
		}
		if got := strings.TrimSpace(gitOut(t, bare, "tag", "-l", "v1.3.0")); got != "" {
			t.Errorf("remote tag %q; want none", got)
		}
	})
}

// lsRemoteTagsOnBare answers tag lookups from the fixture remote: origin's fetch URL is GitHub in the PR route.
type lsRemoteTagsOnBare struct {
	gitRunner
	bare string
}

func (l lsRemoteTagsOnBare) run(dir string, args ...string) (string, error) {
	if len(args) >= 3 && args[0] == "ls-remote" && args[1] == "--tags" {
		next := append([]string{"ls-remote", "--tags", l.bare}, args[3:]...)
		return l.gitRunner.run(dir, next...)
	}
	return l.gitRunner.run(dir, args...)
}

type failTagPush struct{ gitRunner }

func (f failTagPush) run(dir string, args ...string) (string, error) {
	if len(args) >= 3 && args[0] == "push" && strings.HasPrefix(args[2], "refs/tags/") {
		return "error: failed to push tag", errors.New("exit status 1")
	}
	return f.gitRunner.run(dir, args...)
}

func TestReleaseTagPushAndInstallFailures(t *testing.T) {
	t.Parallel()
	t.Run("tag-push", func(t *testing.T) {
		t.Parallel()
		dir, _ := repoWithOrigin(t)
		seedReleasable(t, dir)
		d, stdout, stderr := releaseDeps(t)
		d.git = failTagPush{d.git}
		if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0"}, d); code != exitcode.LandRed {
			t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
		}
		if got := strings.TrimSpace(gitOut(t, dir, "tag", "-l", "v1.3.0")); got == "" {
			t.Error("local tag missing after failed tag push")
		}
	})
	t.Run("install", func(t *testing.T) {
		t.Parallel()
		dir, bare := repoWithOrigin(t)
		seedReleasable(t, dir)
		gittest.Write(t, dir, "Makefile", ".PHONY: install\ninstall:\n\t@false\n")
		gittest.Commit(t.Context(), t, dir, "makefile")
		gitOut(t, dir, "push", "origin", "HEAD")
		d, stdout, stderr := releaseDeps(t)
		if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0"}, d); code != exitcode.LandInstallFailed {
			t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
		}
		if got := strings.TrimSpace(gitOut(t, bare, "tag", "-l", "v1.3.0")); got == "" {
			t.Error("remote tag missing after install failure")
		}
	})
}

func TestReleaseSecurityRow(t *testing.T) {
	t.Parallel()
	const start = "| Version | Supported |\n| --- | --- |\n| 1.2.x (current) | Yes |\n| 1.1.x | No |\n"
	for _, tc := range []struct {
		name, major, ver, want, not string
	}{
		{"new series", "1", "1.3.0", "| 1.3.x (current) | Yes |\n| 1.2.x | Yes |", "1.2.x (current)"},
		{"same series", "1", "1.2.4", "| 1.2.x (current) | Yes |", "| 1.3.x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := gittest.RepoWithFile(t.Context(), t, "SECURITY.md", start, "security")
			d := testLandDeps(t)
			if _, _, err := bumpVersionSites(t.Context(), dir, d, tc.major, tc.ver); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "SECURITY.md"))
			if err != nil {
				t.Fatal(err)
			}
			body := string(got)
			if !strings.Contains(body, tc.want) {
				t.Errorf("SECURITY.md = %q; want %q", body, tc.want)
			}
			if tc.not != "" && strings.Contains(body, tc.not) {
				t.Errorf("SECURITY.md = %q; must not contain %q", body, tc.not)
			}
			if strings.Count(body, "(current)") != 1 {
				t.Errorf("SECURITY.md = %q; want one (current) row", body)
			}
		})
	}
}

func TestReleaseGoModuleMajor(t *testing.T) {
	t.Parallel()
	const (
		mod     = "module example.com/mod/v2\n\ngo 1.22\n"
		src     = "package mod\n\nimport \"example.com/mod/v2\"\n"
		oldPath = "example.com/mod/v2"
		newPath = "example.com/mod/v3"
	)
	for _, tc := range []struct {
		name, major, ver string
		rewrite          bool
	}{
		{"higher", "3", "3.0.0", true},
		{"same", "2", "2.5.0", false},
		{"lower", "1", "1.9.0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := gittest.RepoWithFile(t.Context(), t, "go.mod", mod, "mod")
			gittest.Write(t, dir, "mod.go", src)
			gittest.Commit(t.Context(), t, dir, "src")
			d := testLandDeps(t)
			if _, _, err := bumpVersionSites(t.Context(), dir, d, tc.major, tc.ver); err != nil {
				t.Fatal(err)
			}
			read := func(f string) string {
				b, err := os.ReadFile(filepath.Join(dir, f))
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			gotMod, gotSrc := read("go.mod"), read("mod.go")
			if tc.rewrite {
				if !strings.Contains(gotMod, newPath) || strings.Contains(gotMod, oldPath) {
					t.Errorf("go.mod = %q", gotMod)
				}
				if !strings.Contains(gotSrc, newPath) || strings.Contains(gotSrc, oldPath) {
					t.Errorf("mod.go = %q", gotSrc)
				}
			} else if gotMod != mod || gotSrc != src {
				t.Errorf("go.mod = %q mod.go = %q; want unchanged", gotMod, gotSrc)
			}
		})
	}
}

func TestReleaseGoModuleMajorSkipsExcludedPaths(t *testing.T) {
	t.Parallel()
	const (
		mod     = "module example.com/mod/v2\n\ngo 1.22\n"
		src     = "package mod\n\nimport \"example.com/mod/v2\"\n"
		oldPath = "example.com/mod/v2"
		newPath = "example.com/mod/v3"
	)
	dir, _ := gittest.RepoWithFile(t.Context(), t, "go.mod", mod, "mod")
	gittest.Write(t, dir, "mod.go", src)
	gittest.Write(t, dir, "vendor/mod.go", src)
	gittest.Write(t, dir, "testdata/mod.go", src)
	gittest.Write(t, dir, "third_party/mod.go", src)
	gittest.Commit(t.Context(), t, dir, "src")
	d := testLandDeps(t)
	if _, _, err := bumpVersionSites(t.Context(), dir, d, "3", "3.0.0"); err != nil {
		t.Fatal(err)
	}
	read := func(f string) string {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	gotMod, gotSrc := read("go.mod"), read("mod.go")
	if !strings.Contains(gotMod, newPath) || strings.Contains(gotMod, oldPath) {
		t.Errorf("go.mod = %q", gotMod)
	}
	if !strings.Contains(gotSrc, newPath) || strings.Contains(gotSrc, oldPath) {
		t.Errorf("mod.go = %q", gotSrc)
	}
	for _, f := range []string{"vendor/mod.go", "testdata/mod.go", "third_party/mod.go"} {
		if got := read(f); got != src {
			t.Errorf("%s = %q; want excluded path left as %q", f, got, src)
		}
	}
}

func TestReleaseCargoRelock(t *testing.T) {
	dir, _ := gittest.RepoWithFile(t.Context(), t, "Cargo.toml", "[package]\nname = \"demo\"\nversion = \"1.2.3\"\n", "cargo")
	gittest.Write(t, dir, "Cargo.lock", "# lock\n")
	gittest.Commit(t.Context(), t, dir, "lock")
	logf := filepath.Join(t.TempDir(), "cargo.log")
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + strconv.Quote(logf) + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	d, _, stderr := releaseDeps(t)
	changed, _, err := bumpVersionSites(t.Context(), dir, d, "1", "1.3.0")
	if err != nil {
		t.Fatalf("err = %v; relock failure must not abort", err)
	}
	if !strings.Contains(strings.Join(changed, ","), "Cargo.toml version") {
		t.Errorf("changed = %v", changed)
	}
	got, err := os.ReadFile(filepath.Join(dir, "Cargo.toml"))
	if err != nil || !strings.Contains(string(got), `version = "1.3.0"`) {
		t.Errorf("Cargo.toml = %q err=%v", got, err)
	}
	args, err := os.ReadFile(logf)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(args))
	if !strings.Contains(line, "-p demo") || !strings.Contains(line, "--offline") {
		t.Errorf("cargo args = %q", line)
	}
	if !strings.Contains(stderr.String(), "the gate must fix Cargo.lock") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestReleaseUVLockFailure(t *testing.T) {
	dir, bare := repoWithOrigin(t)
	seedReleasable(t, dir)
	gittest.Write(t, dir, "pyproject.toml", "[project]\nname = \"x\"\nversion = \"1.2.3\"\n")
	gittest.Write(t, dir, "uv.lock", "# lock\n")
	gittest.Commit(t.Context(), t, dir, "uv")
	gitOut(t, dir, "push", "origin", "HEAD")
	head := gittest.Head(t.Context(), t, dir)
	logf := filepath.Join(t.TempDir(), "uv.log")
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + strconv.Quote(logf) + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), dir, []string{"v1.3.0"}, d); code != exitcode.GitFailure {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	args, err := os.ReadFile(logf)
	if err != nil || !strings.Contains(string(args), "lock") {
		t.Errorf("uv args = %q err=%v", args, err)
	}
	if got := gittest.Head(t.Context(), t, dir); got != head {
		t.Errorf("HEAD moved %s -> %s", head, got)
	}
	if got := strings.TrimSpace(gitOut(t, dir, "tag", "-l", "v1.3.0")); got != "" {
		t.Errorf("local tag %q", got)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "tag", "-l", "v1.3.0")); got != "" {
		t.Errorf("remote tag %q", got)
	}
}

func TestReleaseRefusesWhenNothingToBump(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	d, stdout, stderr := releaseDeps(t)
	if code := runReleaseWith(t.Context(), "", []string{"--repo", dir, "v2.1.0"}, d); code != exitcode.LandSkipped {
		t.Fatalf("code = %v stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr.String(), "no version site bumped and no CHANGELOG.md") {
		t.Errorf("stderr = %q", stderr)
	}
	if got := strings.TrimSpace(gitOut(t, bare, "tag", "-l", "v2.1.0")); got != "" {
		t.Errorf("a refused release tagged %q", got)
	}
}

// TestLandRunsIndependentReposTogether pins that two unrelated repos gate at the same time, an
// umbrella gates only after both finish, and --stream stays one whole JSON object per repo.
func TestLandRunsIndependentReposTogether(t *testing.T) {
	t.Parallel()
	a, _ := repoWithOrigin(t)
	b, _ := repoWithOrigin(t)
	umb, _ := repoWithOrigin(t)
	gittest.Write(t, umb, ".gitmodules", "")
	gittest.Commit(t.Context(), t, umb, "umbrella")
	for _, r := range []string{a, b} {
		gittest.Write(t, r, "ahead.txt", "x\n")
		gittest.Commit(t.Context(), t, r, "ahead")
	}
	var mu sync.Mutex
	inGate, finished := 0, 0
	bothIn := make(chan struct{})
	umbSawFinished := -1
	d, stdout, _ := landDepsOut(t)
	d.jobs = 2
	d.stream = true
	d.asJSON = true
	d.gate = func(dir string) (string, error) {
		mu.Lock()
		if dir == umb {
			umbSawFinished = finished
			mu.Unlock()
			return "", nil
		}
		inGate++
		if inGate == 2 {
			close(bothIn)
		}
		mu.Unlock()
		select {
		case <-bothIn:
		case <-time.After(10 * time.Second):
			return "", errors.New("the other repo never entered its gate: repos landed one at a time")
		}
		mu.Lock()
		finished++
		mu.Unlock()
		return "", nil
	}
	if code := landRepos(t.Context(), []string{umb, a, b}, true, false, d); code != exitcode.Success {
		t.Fatalf("code = %v stdout=%q", code, stdout.String())
	}
	if umbSawFinished != 2 {
		t.Errorf("umbrella gated after %d of 2 repos finished", umbSawFinished)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	streamed := 0
	for _, line := range lines {
		var l landStreamLine
		if json.Unmarshal([]byte(line), &l) == nil && l.Repo.Path != "" {
			streamed++
		}
	}
	if streamed != 3 {
		t.Errorf("%d whole stream lines of %d; stdout=%q", streamed, len(lines), stdout.String())
	}
}

// A submodule pin that only a tag holds is published; git's =check would refuse it.
func TestLandSubmodulePinOnTagOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		tag       bool
		localTag  bool
		wantKind  landKind
		wantInMsg string
	}{
		{"tag-only pin pushes", true, false, landPushed, ""},
		{"unpublished pin is refused by name", false, false, landRed, "submodule sub at "},
		{"local-only tag is refused", false, true, landRed, "submodule sub at "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sub, subBare := repoWithOrigin(t)
			_ = sub
			umb, umbBare := repoWithOrigin(t)
			gitOut(t, umb, "-c", "protocol.file.allow=always", "submodule", "add", subBare, "sub")
			gittest.Commit(t.Context(), t, umb, "add sub")
			gitOut(t, umb, "push", "origin", "HEAD")
			// The submodule clone has no identity of its own, and CI has no global one.
			gitOut(t, umb+"/sub", "config", "user.name", "rgit test")
			gitOut(t, umb+"/sub", "config", "user.email", "rgit@example.invalid")
			gittest.Write(t, umb+"/sub", "pin.txt", "x\n")
			gittest.Commit(t.Context(), t, umb+"/sub", "pin")
			if tc.tag {
				gitOut(t, umb+"/sub", "push", "origin", "HEAD:refs/tags/v1")
			}
			if tc.localTag {
				gitOut(t, umb+"/sub", "tag", "v1")
			}
			gitOut(t, umb, "add", "sub")
			gittest.Commit(t.Context(), t, umb, "bump sub")
			head := gittest.Head(t.Context(), t, umb)

			res := landOne(umb, testLandDeps(t))
			if res.Kind != tc.wantKind {
				t.Fatalf("kind = %v lines=%v", res.Kind, res.Lines)
			}
			got := strings.TrimSpace(gitOut(t, umbBare, "rev-parse", "main"))
			if tc.wantKind == landPushed && got != head {
				t.Errorf("origin main = %s, want %s", got, head)
			}
			if tc.wantInMsg != "" && !strings.Contains(strings.Join(res.Lines, "\n"), tc.wantInMsg) {
				t.Errorf("lines = %v, want %q", res.Lines, tc.wantInMsg)
			}
		})
	}
}

// --catch-up moves a squash-merged clone level and reports it, and leaves a local commit that is not upstream alone.
func TestLandCatchUpOnly(t *testing.T) {
	t.Parallel()
	run := func(dir string) (landCatchUpRepo, int) {
		d, stdout, _ := landDepsOut(t)
		code := runLandWith(t.Context(), "", []string{"--catch-up", "--json", "--repos", dir}, d)
		var got struct {
			Repos []landCatchUpRepo `json:"repos"`
		}
		if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil || len(got.Repos) != 1 {
			t.Fatalf("stdout = %q: %v", stdout.String(), err)
		}
		return got.Repos[0], int(code)
	}
	dir, bare := repoWithOrigin(t)
	gittest.Write(t, dir, "feat.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "feat: thing")
	tip := pushToOrigin(t, bare, "feat.txt", "x\n", "feat: thing (#54)")
	if r, code := run(dir); code != 0 || !r.Moved || r.Head != tip || gittest.Head(t.Context(), t, dir) != tip {
		t.Errorf("squash-merged: %+v code %d", r, code)
	}
	dir, bare = repoWithOrigin(t)
	pushToOrigin(t, bare, "Makefile", installMakefile, "feat: other (#55)")
	gittest.Write(t, dir, "local.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "local work")
	before := gittest.Head(t.Context(), t, dir)
	if r, code := run(dir); code != 0 || r.Moved || r.Head != before {
		t.Errorf("unapplied local commit: %+v code %d", r, code)
	}
	dir, bare = repoWithOrigin(t)
	gittest.Write(t, dir, "Makefile", installMakefile)
	gittest.Commit(t.Context(), t, dir, "feat: install")
	pushToOrigin(t, bare, "Makefile", installMakefile, "feat: install (#56)")
	d, stdout, _ := landDepsOut(t)
	if code := runLandWith(t.Context(), "", []string{"--catch-up", "--install", "--json", "--repos", dir}, d); code != 0 {
		t.Errorf("--install: code %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "installed.marker")); err != nil || !strings.Contains(stdout.String(), `"moved":true`) {
		t.Errorf("--install: marker %v, stdout %q", err, stdout.String())
	}
}
