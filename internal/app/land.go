package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"time"
	"unicode"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

const landUsageLine = "usage: rgit land [--repos DIR...] [--sha SHA] [--no-gate] [--dry-run] [--json [--stream]] [--jobs N] [--install] | rgit land --catch-up [--repos DIR...] [--json] [--install] | rgit land --branch BR... [--repos DIR] [--push] [--keep-worktree] [--json] [--install]"

var landHelp = landUsageLine + `

Gate, then push each repo's ahead commits the way its GitHub branch rules require: a
direct push when the default branch is open, or a timestamped land/ branch,
PR, and merge (or merge-queue) request when it is not. One summary line per
repo; exit 1 if any repo is red, 4 if a PR is neither queued nor set to auto-merge,
5 if an install or catch-up install failed, 14 if a repo was skipped because it
needs action (dirty tracked files, wrong branch, behind origin, no upstream, not
a repo, or not started after SIGUSR1; see docs/CODES.md). Each repo's full gate (gate in the repo
directory) runs on HEAD first; a red gate pushes nothing for that repo, and
its line names the failing gates and the log path. If HEAD or the tree
changes during the gate, nothing is pushed.

The push goes where a bare git push would (branch.DEF.pushRemote, then
remote.pushDefault, then the upstream remote). A default branch with no upstream
and a single remote that lacks it is published there with its upstream set.
--branch run from a linked worktree lands in the main checkout.

Repos land concurrently, --jobs N at a time (default: a quarter of the CPUs, at least 2).
A repo waits for the repos it pins, and an umbrella for every repo before it.

SIGUSR1 drains: the repo in flight finishes and each later one is skipped
("skipped (draining)"); SIGINT and SIGTERM stop the step in flight.

--catch-up runs only the catch-up below, per repo: no gate, push or PR, and no install
unless --install is given. It takes only --repos, --json and --install, exits 0 when there
is nothing to do and 5 when an install failed, and with --json prints
{"repos":[{"repo":DIR,"moved":BOOL,"head":SHA}]}; "moved" says whether HEAD moved.

--dry-run prints, in run order, each repo's route (push, PR or queue), gate status
("would run", "would reuse pass" or skipped) and ahead commits, then exits 0
without catch-up, gating or pushing. It takes only --repos, --no-gate and --json.
A repo that pins another run repo's unpushed commit by git+ssh SHA (package.json,
go.mod) runs after it, and is skipped if that repo went red.

After a successful --branch land, BR's worktree is removed and BR deleted; a
worktree holding only ignored files (node_modules, tmp/) goes too, unless it has
tracked or untracked changes, a stash for BR, or a process with its cwd in it
(the message names which). --keep-worktree leaves both in place.

--sha SHA lands that ahead commit (an ancestor of HEAD) instead of HEAD:
the same direct, PR or queue route, no rebase, dirty tree allowed, local
default branch left alone. Only HEAD on a clean tree can be gated from the
checkout, so any other --sha is refused unless --no-gate is given.

--branch BR lands local branch BR onto the default branch in one repo
(--repos DIR, or the current directory). Repeat --branch to land several:
each is rebased in the order given onto the one before, the gate runs once
on the combined result, and only then does the default branch move, so a
rebase conflict (the branch is named) or a red gate (it names the last
branch, which holds them all) merges nothing. Not with --push. By default it rebases onto the
local default branch, runs the gate, and fast-forwards it even from a
checkout whose uncommitted changes touch none of BR's files, then stops:
no push, land/ branch, PR, or watch. Last stdout line: <repo> <branch>
<sha> <gate log> local. --push pushes through the repo's branch rules
instead; its last line ends <direct|PR|queue>. --push without --branch
is a usage error. Exit 1 on a red push or a moved origin, 2 on rebase
conflict, 3 on a red gate, 4 if a merge-queue PR does not enqueue, 5 if
--install fails, 13 if the checkout's dirty files overlap BR's, 14 if the
branch's worktree is dirty or the gate edited tracked files.

Before anything else, a clean default branch that is behind its remote and not
ahead is fast-forwarded and installed: "DIR: caught up to SHA", with
" (merged PR #N)" when a new commit subject carries #N.

--install runs make install from each directly pushed, clean HEAD after
every repo in the run has been pushed. A merged or queued PR is not
installed.

A push rejected because origin moved is never rebased and retried: land
exits 1 with "origin moved; nothing pushed, re-run" on stderr ("origin moved
during the gate" with --branch), so only verified commits are pushed.

Control returns after the push or the merge/queue request. PRs not yet
merged are not watched by land: it prints the PR line and returns.

Flags:
` + landFlagTable() + `
Full reference: docs/USAGE.md
`

// landFlag is one land flag: the parser's value flags, the help Flags: table and the completion
// constant's drift test all come from landFlags.
type landFlag struct {
	name  string
	arg   string // the value's placeholder; empty for a bare flag
	need  string // what the missing-value error asks for; set only for flags landFlagValue consumes
	usage string
}

var landFlags = []landFlag{
	{"--repos", "DIR...", "", "repositories to land (default: the current directory)"},
	{"--sha", "SHA", "a commit", "land this ahead commit instead of HEAD (not with --branch)"},
	{"--no-gate", "", "", "skip the gate; for callers that already gated the commit"},
	{"--catch-up", "", "", "only fast-forward a clean default branch to origin (dropping applied local commits); no gate, push or PR; install only with --install"},
	{"--dry-run", "", "", "print each repo's order, route, gate status and ahead commits; change nothing"},
	{"--branch", "BR", "a name", "land local branch BR onto the local default branch (no push); repeat for one gate over several"},
	{"--push", "", "", "with --branch: also push through the repo's branch rules"},
	{"--keep-worktree", "", "", "with --branch: leave BR's worktree and branch in place after the land"},
	{"--json", "", "", "one JSON object on stdout"},
	{"--stream", "", "", "with --json: first {\"starts\":true}, then {\"start\":{path,step}} as a repo gates or pushes and {\"repo\":{...}} as it is decided"},
	{"--jobs", "N", "a count", "repos landed at once (default: a quarter of the CPUs, at least 2)"},
	{"--install", "", "", "after a direct push, make install from that HEAD"},
}

func landFlagTable() string {
	var b strings.Builder
	for _, f := range landFlags {
		fmt.Fprintf(&b, "  %-15s %s\n", strings.TrimSpace(f.name+" "+f.arg), f.usage)
	}
	b.WriteString("  -h, --help      show this help and exit\n")
	return b.String()
}

type landClock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now().UTC() }

// gitHub talks to GitHub through gh. Tests swap in a fake; nothing in this
// package dials api.github.com itself.
type gitHub interface {
	branchRuleTypes(slug, branch string) ([]string, error)
	squashMergeAllowed(slug string) (bool, error)
	mergeCommitAllowed(slug string) (bool, error)
	createPR(dir, slug, head, body string) (url string, err error)
	mergePR(dir, slug, head string, auto bool, strategy string) error
	prNumber(dir, slug, head string) (int, error)
	pullRequest(owner, repo string, number int) (prInfo, error)
}

type prInfo struct {
	State        string
	Merged       bool
	Closed       bool
	HasAutoMerge bool
	HasQueue     bool
	MergeSHA     string
	URL          string
}

type gitRunner interface {
	run(dir string, args ...string) (string, error)
}

// execGit runs git under ctx; a nil ctx never cancels.
type execGit struct {
	ctx  context.Context //nolint:containedctx // per-run dependency bound to the run's signal context
	step *string
}

func (g execGit) run(dir string, args ...string) (string, error) {
	setLandStep(g.step, "git")
	ctx := g.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := gitx.Command(ctx, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		// Failure text keeps stderr for the user; parsed success values never see a warning.
		return stdout.String() + stderr.String(), err
	}
	return stdout.String(), nil
}

// landStepMu guards every step pointer: concurrent repos write it while a signal reads it.
var landStepMu sync.Mutex

func setLandStep(step *string, name string) {
	if step != nil {
		landStepMu.Lock()
		*step = name
		landStepMu.Unlock()
	}
}

// lockedWriter serialises writes so concurrent repos never interleave inside a line.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func hasPrePushHook(ctx context.Context, dir string) bool {
	path, err := gitx.New(dir).GitPath(ctx, "hooks/pre-push")
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// A stuck child must not hold rgit-land.lock for the whole fleet. These are generous, since a gate on
// a loaded machine takes minutes; variables so a test can shorten them.
var (
	gateTimeout = 30 * time.Minute
	// gateWaitTimeout bounds time spent queued behind another gate in the same repo; that wait is
	// not charged to gateTimeout. A stuck foreign gate still cannot hold rgit-land.lock forever.
	gateWaitTimeout = 45 * time.Minute
	childTimeout    = 5 * time.Minute
	// childWaitDelay bounds the wait for a killed child's pipes, which a grandchild can keep open.
	childWaitDelay = 5 * time.Second
)

// landLimitError says which wall-clock limit ended a child, where exec reports only "signal: killed".
type landLimitError struct {
	name  string
	limit time.Duration
}

func (e *landLimitError) Error() string {
	limit := e.limit.String()
	if strings.HasSuffix(limit, "m0s") {
		limit = strings.TrimSuffix(limit, "0s")
	}
	return e.name + " exceeded the " + limit + " land limit; killed"
}

// boundedCommand is exec.CommandContext with a wall-clock limit; call cancel when the command is done.
// limited takes the command's output and error and, when the limit ended it, names the limit in both,
// since callers report one or the other.
func boundedCommand(ctx context.Context, limit time.Duration, name string, args ...string) (cmd *exec.Cmd, limited func([]byte, error) (string, error), cancel context.CancelFunc) {
	bounded, cancel := context.WithTimeout(ctx, limit)
	cmd = exec.CommandContext(bounded, name, args...) //nolint:gosec // argv is constructed by rgit, never a shell string
	cmd.WaitDelay = childWaitDelay
	limited = func(out []byte, err error) (string, error) {
		if err == nil || ctx.Err() != nil || !errors.Is(bounded.Err(), context.DeadlineExceeded) {
			return string(out), err
		}
		hit := &landLimitError{name: name, limit: limit}
		return string(out) + "\n" + hit.Error() + "\n", hit
	}
	return cmd, limited, cancel
}

// gateDeadline is the land limit for a gate child: gateTimeout for the run, gateWaitTimeout while
// stderr says it is queued behind another gate. arm after the waited line starts a fresh run limit.
type gateDeadline struct {
	cancel context.CancelFunc
	mu     sync.Mutex
	timer  *time.Timer
	kind   string
	limit  time.Duration
	hit    bool
}

func newGateDeadline(cancel context.CancelFunc) *gateDeadline {
	d := &gateDeadline{cancel: cancel}
	d.arm("gate", gateTimeout)
	return d
}

func (d *gateDeadline) arm(kind string, limit time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
	}
	d.kind, d.limit = kind, limit
	d.timer = time.AfterFunc(limit, func() {
		d.mu.Lock()
		d.hit = true
		d.mu.Unlock()
		d.cancel()
	})
}

func (d *gateDeadline) finish(parent context.Context, out []byte, err error) (string, error) {
	d.mu.Lock()
	if d.timer != nil {
		d.timer.Stop()
	}
	hit, kind, limit := d.hit, d.kind, d.limit
	d.mu.Unlock()
	if err == nil || parent.Err() != nil || !hit {
		return string(out), err
	}
	hitErr := &landLimitError{name: kind, limit: limit}
	return string(out) + "\n" + hitErr.Error() + "\n", hitErr
}

// scanGateWait reads r to EOF: r is the read end of an io.Pipe the gate's
// stderr writes into, so stopping early would block the gate itself.
func scanGateWait(r io.Reader, d *gateDeadline) {
	br := bufio.NewReader(r)
	for {
		raw, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// A line longer than the buffer is not one of gate's wait lines.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			if err != nil {
				return
			}
			continue
		}
		line := strings.TrimRight(string(raw), "\r\n")
		if strings.HasPrefix(line, "gate: waiting for another gate") {
			d.arm("gate wait", gateWaitTimeout)
		} else if strings.HasPrefix(line, "gate: waited ") && strings.Contains(line, " for another gate") {
			d.arm("gate", gateTimeout)
		}
		if err != nil {
			return
		}
	}
}

type ghCLI struct {
	runFn func(dir string, args ...string) (string, error)
}

func newGHCLI(ctx context.Context, step *string) *ghCLI {
	return &ghCLI{runFn: func(dir string, args ...string) (string, error) {
		setLandStep(step, "gh")
		return runGH(ctx, dir, args...)
	}}
}

func runGH(ctx context.Context, dir string, args ...string) (string, error) {
	cmd, limited, cancel := boundedCommand(ctx, childTimeout, "gh", args...)
	defer cancel()
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = nil
	return limited(cmd.CombinedOutput())
}

func (g *ghCLI) branchRuleTypes(slug, branch string) ([]string, error) {
	out, err := g.runFn("", []string{"api", "repos/" + slug + "/rules/branches/" + branch, "-q", ".[].type"}...)
	if err != nil {
		// Private repos on a free plan answer 403 for every rules call: there are no rules to find.
		if strings.Contains(out, "Upgrade to GitHub Pro") {
			return nil, nil
		}
		return nil, err
	}
	return parseRuleTypes(out), nil
}

func (g *ghCLI) squashMergeAllowed(slug string) (bool, error) {
	out, err := g.runFn("", []string{"repo", "view", slug, "--json", "squashMergeAllowed", "-q", ".squashMergeAllowed"}...)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "true", nil
}

func (g *ghCLI) mergeCommitAllowed(slug string) (bool, error) {
	out, err := g.runFn("", []string{"repo", "view", slug, "--json", "mergeCommitAllowed", "-q", ".mergeCommitAllowed"}...)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "true", nil
}

// prRepoArgs names the PR's repository explicitly, so gh never infers one from the checkout's remotes.
func prRepoArgs(slug string) []string {
	if slug == "" {
		return nil
	}
	return []string{"-R", slug}
}

func (g *ghCLI) createPR(dir, slug, head, body string) (string, error) {
	args := append([]string{"pr", "create"}, append(prRepoArgs(slug), "--fill", "--head", head, "--body", body)...)
	for line := range strings.SplitSeq(body, "\n") {
		title, ok := strings.CutPrefix(line, "- chore(release): ")
		if ok && releaseTagSuffixRe.MatchString(title) {
			args = append(args, "--title", "chore(release): "+title)
			break
		}
	}
	out, err := g.runFn(dir, args...)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(out))
	}
	return lastNonEmptyLine(out), nil
}

func (g *ghCLI) mergePR(dir, slug, head string, auto bool, strategy string) error {
	args := append([]string{"pr", "merge", head}, prRepoArgs(slug)...)
	if auto {
		args = append(args, "--auto")
	}
	if strategy != "" {
		args = append(args, strategy)
	}
	out, err := g.runFn(dir, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", strings.TrimSpace(out), err)
	}
	return nil
}

func (g *ghCLI) prNumber(dir, slug, head string) (int, error) {
	out, err := g.runFn(dir, append(append([]string{"pr", "view", head}, prRepoArgs(slug)...), "--json", "number", "-q", ".number")...)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (g *ghCLI) pullRequest(owner, repo string, number int) (prInfo, error) {
	query := fmt.Sprintf(
		`{repository(owner:%q,name:%q){pullRequest(number:%d){state url autoMergeRequest{enabledAt} mergeQueueEntry{state} mergeCommit{oid}}}}`,
		owner, repo, number,
	)
	out, err := g.runFn("", "api", "graphql", "-f", "query="+query, "-q",
		`.data.repository.pullRequest | {state: .state, url: .url, auto: (.autoMergeRequest != null), queue: (.mergeQueueEntry != null), sha: .mergeCommit.oid}`)
	if err != nil {
		return prInfo{}, err
	}
	return parsePRQuery(out), nil
}

type landDeps struct {
	// ctx is cancelled by SIGINT/SIGTERM; the poll loops stop on it. Nil never cancels.
	ctx context.Context //nolint:containedctx // per-run dependency bag, bound to the run's signal context
	// step is the named land step running when a signal arrives (gate, git, gh).
	step *string
	// draining is set by SIGUSR1: the repo in flight finishes and the rest are skipped. Nil never drains.
	draining *atomic.Bool
	git      gitRunner
	gh       gitHub
	clock    landClock
	gate     func(dir string, pushFollows bool) (string, error)
	// gateResult is the --result file of the latest gate run in dir; nil when none was written.
	gateResult func(dir string) *gateResult
	// wouldReuse reports whether a bare gate run in dir would reuse a stored pass of head.
	wouldReuse func(dir, head string) bool
	cacheHome  func() string
	pid        int
	sha        string
	noGate     bool
	// keepWorktree is --keep-worktree: a successful --branch land removes neither BR's worktree nor BR.
	keepWorktree bool
	asJSON       bool
	// lockNotice and lockAfter are where the land-lock waiting notice goes and how long the wait runs before it; zero means stderr and 2 s.
	lockNotice io.Writer
	lockAfter  time.Duration
	// stream is --stream: landRepos also writes each repo's result as a {"repo":...} line as it is decided.
	stream bool
	// onStart writes a --stream start line for the repo at path; nil writes none. repo is the one
	// landOne is working on.
	onStart func(path, step string)
	repo    string
	// jobs is --jobs: how many independent repos land at once; 0 lands one at a time.
	jobs int
	// fetched is set when catchUp has just fetched origin for the repo landOne is about to read.
	fetched bool
	// known is set for the one repo a multi-repo land is working on; nil reads everything from git.
	known *landKnown
	// ab, when set, memoises aheadBehind so a dry run shares one rev-list --left-right --count with pinDeps.
	ab     *landAB
	stdout io.Writer
	stderr io.Writer
	// branchJSON receives --branch's result line when --json is set.
	branchJSON *landBranchJSON
}

// info is where progress lines go: stdout, except under --json where stdout holds one object.
func (d landDeps) info() io.Writer {
	if d.asJSON {
		return d.stderr
	}
	return d.stdout
}

// landStartLine is the --stream line written as a repo starts its gate or a push.
type landStartLine struct {
	Start landStart `json:"start"`
}

type landStart struct {
	Path string `json:"path"`
	Step string `json:"step"` // "gate" or "push"
}

// starting reports that the repo being landed is about to run step.
func (d landDeps) starting(step string) {
	if d.onStart != nil {
		d.onStart(d.repo, step)
	}
}

// landStreamLine is one --stream result line: the same object as an entry of landJSON.Repos.
type landStreamLine struct {
	Repo landJSONRepo `json:"repo"`
}

type landBranchJSON struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	SHA    string `json:"sha"`
	Log    string `json:"log"`
	Route  string `json:"route"`
	// Code is the exit code, so a failed land still leaves one object on stdout.
	Code int `json:"code"`
}

func defaultLandDeps(ctx context.Context, stdout, stderr io.Writer) landDeps {
	step := new(string)
	draining := new(atomic.Bool)
	notifyDrain(ctx, draining)
	results := &gateResults{}
	return landDeps{
		ctx:      ctx,
		step:     step,
		draining: draining,
		git:      execGit{ctx: ctx, step: step},
		gh:       newGHSettingsCache(newGHCLI(ctx, step), githubSettingsPath()),
		clock:    realClock{},
		gate: func(dir string, pushFollows bool) (string, error) {
			setLandStep(step, "gate")
			out, res, err := runGateCmd(ctx, dir, pushFollows)
			results.set(dir, res)
			return out, err
		},
		gateResult: results.get,
		wouldReuse: func(dir, head string) bool { return gateReuseListed(ctx, dir, head) },
		cacheHome:  cacheHome,
		// Each gate already runs its own steps in parallel, so a quarter of the CPUs keeps a full fleet from oversubscribing.
		jobs:   max(2, runtime.NumCPU()/4),
		pid:    os.Getpid(),
		stdout: stdout,
		stderr: stderr,
	}
}

func (d landDeps) cancelled() bool { return d.ctx != nil && d.ctx.Err() != nil }

func cacheHome() string {
	if v := os.Getenv("XDG_CACHE_HOME"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return privateCacheDir()
	}
	return filepath.Join(home, ".cache")
}

// privateCacheDir is cacheHome's fallback with no home: a fresh 0700 dir per process, because a
// fixed path under the shared temp dir could be pre-planted by another user to redirect writes.
// If even that fails, a path under the null device makes every cache write fail instead.
var privateCacheDir = sync.OnceValue(func() string {
	dir, err := os.MkdirTemp("", "rgit-cache-")
	if err != nil {
		return filepath.Join(os.DevNull, "rgit-cache")
	}
	return dir
})

// landValueFlags maps each flag landFlagValue consumes to what its missing-value error asks for.
var landValueFlags = func() map[string]string {
	m := map[string]string{}
	for _, f := range landFlags {
		if f.need != "" {
			m[f.name] = f.need
		}
	}
	return m
}()

func runLand(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	return runLandWith(ctx, dir, args, defaultLandDeps(ctx, stdout, stderr))
}

func runLandWith(ctx context.Context, dir string, args []string, d landDeps) exitcode.Code {
	p, code := parseLandArgs(dir, args, &d)
	if p.help || code != exitcode.Success {
		return code
	}
	d.asJSON = jsonFlag(ctx) || p.argJSON
	if d.stream && !d.asJSON {
		fmt.Fprintln(d.stderr, "rgit land: --stream needs --json")
		fmt.Fprintln(d.stderr, landUsageLine)
		return exitcode.InvalidUsage
	}
	if p.catchUpOnly {
		if p.dryRun || len(p.branches) > 0 || d.sha != "" || p.push || d.noGate || d.stream {
			fmt.Fprintln(d.stderr, "rgit land: --catch-up combines only with --repos, --json and --install")
			fmt.Fprintln(d.stderr, landUsageLine)
			return exitcode.InvalidUsage
		}
		return landCatchUp(ctx, p.repos, d.asJSON, p.install, d)
	}
	if p.dryRun {
		if len(p.branches) > 0 || d.sha != "" || p.push || p.install {
			fmt.Fprintln(d.stderr, "rgit land: --dry-run combines only with --repos, --no-gate and --json")
			fmt.Fprintln(d.stderr, landUsageLine)
			return exitcode.InvalidUsage
		}
		return landDryRun(p.repos, d.asJSON, d)
	}
	return landDispatch(ctx, p.repos, p.branches, p.push, p.install, d.asJSON, d)
}

type parsedLand struct {
	repos, branches       []string
	push, install, dryRun bool
	catchUpOnly           bool
	argJSON, help         bool
}

func parseLandArgs(dir string, args []string, d *landDeps) (parsedLand, exitcode.Code) {
	var p parsedLand
	reposFlag := false
	args = normalizeValueFlags(args, map[string]string{"--repo": "--repos"}, landValueFlags)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--help" || a == "-h":
			fmt.Fprint(d.stdout, landHelp)
			p.help = true
			return p, exitcode.Success
		case a == "--install":
			p.install = true
		case a == "--push":
			p.push = true
		case a == "--dry-run":
			p.dryRun = true
		case a == "--catch-up":
			p.catchUpOnly = true
		case a == "--no-gate":
			d.noGate = true
		case a == "--keep-worktree":
			d.keepWorktree = true
		case a == "--json":
			p.argJSON = true
		case a == "--stream":
			d.stream = true
		case a == "--repos":
			reposFlag = true
		case a == "--branch":
			names, next := takeNonFlagWords(args, i)
			if len(names) == 0 {
				fmt.Fprintf(d.stderr, "rgit land: %s needs %s\n", a, landValueFlags[a])
				fmt.Fprintln(d.stderr, landUsageLine)
				return p, exitcode.InvalidUsage
			}
			p.branches = append(p.branches, names...)
			i = next
		case landValueFlags[a] != "":
			val, next, ok := landFlagValue(args, i)
			if !ok {
				fmt.Fprintf(d.stderr, "rgit land: %s needs %s\n", a, landValueFlags[a])
				fmt.Fprintln(d.stderr, landUsageLine)
				return p, exitcode.InvalidUsage
			}
			i = next
			switch a {
			case "--sha":
				d.sha = val
			case "--jobs":
				n, ok := positiveCount(val)
				if !ok {
					fmt.Fprintln(d.stderr, "rgit land: --jobs needs a positive count")
					fmt.Fprintln(d.stderr, landUsageLine)
					return p, exitcode.InvalidUsage
				}
				d.jobs = n
			}
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(d.stderr, "rgit land: unrecognized argument %q\n", a)
			fmt.Fprintln(d.stderr, landUsageLine)
			return p, exitcode.InvalidUsage
		default:
			p.repos = append(p.repos, a)
		}
	}
	if reposFlag && len(p.repos) == 0 {
		fmt.Fprintln(d.stderr, "rgit land: --repos needs a directory")
		fmt.Fprintln(d.stderr, landUsageLine)
		return p, exitcode.InvalidUsage
	}
	if len(p.repos) == 0 {
		if dir != "" {
			p.repos = []string{dir}
		} else {
			p.repos = []string{"."}
		}
	} else if dir != "" {
		for i, r := range p.repos {
			p.repos[i] = underDir(dir, r)
		}
	}
	return p, exitcode.Success
}

func landDispatch(ctx context.Context, repos, branches []string, push, install, asJSON bool, d landDeps) exitcode.Code {
	if d.sha != "" && len(branches) > 0 {
		fmt.Fprintln(d.stderr, "rgit land: --sha does not combine with --branch")
		fmt.Fprintln(d.stderr, landUsageLine)
		return exitcode.InvalidUsage
	}
	if len(branches) > 0 {
		if len(branches) > 1 && push {
			fmt.Fprintln(d.stderr, "rgit land: --push lands one --branch")
			fmt.Fprintln(d.stderr, landUsageLine)
			return exitcode.InvalidUsage
		}
		if d.noGate {
			fmt.Fprintln(d.stderr, "rgit land: --no-gate does not combine with --branch")
			fmt.Fprintln(d.stderr, landUsageLine)
			return exitcode.InvalidUsage
		}
		if len(repos) > 1 {
			fmt.Fprintf(d.stderr, "rgit land: --branch lands one repo (saw %s)\n", strings.Join(repos, ", "))
			fmt.Fprintln(d.stderr, landUsageLine)
			return exitcode.InvalidUsage
		}
		run := func() exitcode.Code {
			if len(branches) == 1 {
				return landBranch(ctx, repos[0], branches[0], install, !push, d)
			}
			return landBranches(ctx, repos[0], branches, install, d)
		}
		if !asJSON {
			return landSignalExit(run(), d)
		}
		out := landBranchJSON{Repo: repos[0], Branch: branches[len(branches)-1]}
		d.branchJSON = &out
		code := landSignalExit(run(), d)
		if code != exitcode.Interrupted {
			out.Code = int(code)
			_ = json.NewEncoder(d.stdout).Encode(out)
		}
		return code
	}
	if d.keepWorktree {
		fmt.Fprintln(d.stderr, "rgit land: --keep-worktree needs --branch")
		fmt.Fprintln(d.stderr, landUsageLine)
		return exitcode.InvalidUsage
	}
	if push {
		fmt.Fprintln(d.stderr, "rgit land: --push needs --branch")
		fmt.Fprintln(d.stderr, landUsageLine)
		return exitcode.InvalidUsage
	}
	return landSignalExit(landRepos(ctx, repos, asJSON, install, d), d)
}

func landSignalExit(code exitcode.Code, d landDeps) exitcode.Code {
	if !d.cancelled() {
		return code
	}
	step := "land"
	landStepMu.Lock()
	if d.step != nil && *d.step != "" {
		step = *d.step
	}
	landStepMu.Unlock()
	fmt.Fprintf(d.stderr, "rgit land: interrupted (%s)\n", step)
	return exitcode.Interrupted
}

func positiveCount(val string) (int, bool) {
	n, err := strconv.Atoi(val)
	return n, err == nil && n >= 1
}

// normalizeValueFlags rewrites `--flag=value` into `--flag value` for the
// named value flags and renames aliases, so the parsers read one spelling.
func normalizeValueFlags(args []string, alias, value map[string]string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		name, val, hasVal := strings.Cut(a, "=")
		if to, ok := alias[name]; ok {
			name = to
		}
		if _, isValue := value[name]; hasVal && isValue {
			out = append(out, name, val)
			continue
		}
		if !hasVal {
			a = name
		}
		out = append(out, a)
	}
	return out
}

func landFlagValue(args []string, i int) (value string, next int, ok bool) {
	tail := args[i:]
	if len(tail) < 2 {
		return "", i, false
	}
	return tail[1], i + 1, true
}

func takeNonFlagWords(args []string, i int) (vals []string, next int) {
	next = i
	for next+1 < len(args) && !strings.HasPrefix(args[next+1], "-") {
		next++
		vals = append(vals, args[next])
	}
	return vals, next
}

func landRepos(ctx context.Context, repos []string, asJSON, install bool, d landDeps) exitcode.Code {
	ordered := orderRepos(repos)
	deps := map[string][]string{}
	if d.sha == "" {
		deps = pinDeps(ordered, d)
		ordered = orderByPins(ordered, deps)
	}
	run := newLandRun(ctx, ordered, deps, d)
	run.landAll()
	red, caughtUpFail, blocked, notEnqueued := run.red, run.caughtUpFail, run.blocked, run.notEnqueued
	results := run.results
	return finishLandRepos(ctx, results, asJSON, install, red, caughtUpFail, blocked, notEnqueued, d)
}

func finishLandRepos(ctx context.Context, results []landResult, asJSON, install, red, caughtUpFail, blocked, notEnqueued bool, d landDeps) exitcode.Code {
	if d.cancelled() {
		printLandResults(results, asJSON, d)
		return exitcode.Interrupted
	}

	printLandResults(results, asJSON, d)
	if d.cancelled() {
		return exitcode.Interrupted
	}

	instFail := false
	if install {
		instFail = installPushedRepos(ctx, results, d)
	}

	return landExit(red, instFail || caughtUpFail, blocked, notEnqueued)
}

// printLandResults writes every gathered result, so a repo already pushed is
// recorded even when a signal ends the run.
func printLandResults(results []landResult, asJSON bool, d landDeps) {
	if asJSON {
		enc := json.NewEncoder(d.stdout)
		_ = enc.Encode(landJSON{Repos: jsonResults(results)})
		// Stdout holds the one object; the result lines go where --branch's do, for nomad-hud's watch.
		for _, res := range results {
			for _, line := range res.Lines {
				fmt.Fprintln(d.stderr, line)
			}
		}
	} else {
		for _, res := range results {
			out := d.stdout
			if res.Moved {
				out = d.stderr
			}
			for _, line := range res.Lines {
				fmt.Fprintln(out, line)
			}
		}
	}
}

func landExit(red, installFailed, blocked, notEnqueued bool) exitcode.Code {
	switch {
	case red:
		return exitcode.LandRed
	case notEnqueued:
		return exitcode.LandNotEnqueued
	case installFailed:
		return exitcode.LandInstallFailed
	case blocked:
		return exitcode.LandSkipped
	}
	return exitcode.Success
}

// skipNeedsAction is true for a skip the user must fix (dirty tree, wrong branch, behind origin,
// no upstream, not a repo); "not ahead" and "already upstream" mean there was nothing to land.
func skipNeedsAction(res landResult) bool {
	if res.Kind != landSkipped {
		return false
	}
	reason := skipReason(res.Lines)
	return reason != "not ahead" && reason != "already upstream"
}

var prNumberInSubject = regexp.MustCompile(`#(\d+)`)

// catchUp fast-forwards a clean default branch to a remote that gained commits since the last land (a rebase-merged PR has no #N),
// then installs, so a PR that an earlier land opened and bosun saw merge is picked up before new work.
// It reports whether the install failed and whether it fetched origin.
func catchUp(ctx context.Context, r string, d landDeps) (installFailed, fetched bool) {
	repo, moved, fetched := catchUpMove(ctx, r, d)
	if !moved {
		return false, fetched
	}
	return installOne(ctx, repo, d), true
}

// catchUpMove is catchUp without the install: it reports the repo's top level, whether HEAD moved and whether it fetched origin.
func catchUpMove(ctx context.Context, r string, d landDeps) (repo string, moved, fetched bool) {
	repo, err := toplevel(r, d)
	if err != nil {
		return "", false, false
	}
	def, ok := defaultBranchChecked(repo, d)
	if cur, err := currentBranch(repo, d); !ok || err != nil || cur != def || len(dirtyTracked(repo, d)) > 0 {
		return repo, false, false
	}
	remote := upstreamRemote(repo, def, d)
	if _, err := d.git.run(repo, "fetch", "-q", remote); err != nil {
		return repo, false, false
	}
	upstream := remote + "/" + def
	n, err := d.git.run(repo, "rev-list", "--count", upstream+"..HEAD")
	if err != nil {
		return repo, false, true
	}
	ahead := strings.TrimSpace(n) != "0"
	subjects, err := d.git.run(repo, "log", "--format=%s", "HEAD.."+upstream)
	if err != nil {
		return repo, false, true
	}
	if strings.TrimSpace(subjects) == "" {
		return repo, false, true
	}
	// A commit made between the checks above and the reset would be rewound off the branch.
	lock, err := gitx.New(repo).LockCommits(ctx)
	if err != nil {
		return repo, false, true
	}
	unlock := sync.OnceFunc(lock)
	defer unlock()
	before := headSHA(repo, d)
	if ahead && !dropAppliedLocalCommits(repo, upstream, d) {
		return repo, false, true
	}
	pr := ""
	for line := range strings.SplitSeq(subjects, "\n") {
		if m := prNumberInSubject.FindStringSubmatch(line); m != nil {
			pr = m[1]
			break
		}
	}
	fastForwardDefaultAfterMerge(repo, def, d)
	after := headSHA(repo, d)
	unlock()
	if after == before {
		return repo, false, true
	}
	short := gitLine(repo, d, "rev-parse", "--short", "HEAD")
	merged := ""
	if pr != "" {
		merged = " (merged PR #" + pr + ")"
	}
	fmt.Fprintf(d.info(), "%s: caught up to %s%s\n", repo, short, merged)
	return repo, true, true
}

// dropAppliedLocalCommits moves HEAD onto upstream when every local-only commit is already there
// (a squash or rebase merge left the pre-merge commits on local main): the trees are identical, or
// git cherry marks each commit as applied upstream. A commit whose change is not upstream keeps HEAD
// where it is. It reports whether HEAD is now an ancestor of upstream.
func dropAppliedLocalCommits(repo, upstream string, d landDeps) bool {
	if _, err := d.git.run(repo, "diff", "--quiet", "HEAD", upstream); err == nil {
		// Same tree, so the worktree already matches; --keep refuses rather than touch local changes.
		_, err := d.git.run(repo, "reset", "--keep", upstream)
		return err == nil
	}
	cherry, err := d.git.run(repo, "cherry", upstream, "HEAD")
	if err != nil || strings.Contains(cherry, "+ ") {
		return false
	}
	if _, err := d.git.run(repo, "rebase", upstream); err != nil {
		_, _ = d.git.run(repo, "rebase", "--abort")
		return false
	}
	return true
}

func installPushedRepos(ctx context.Context, results []landResult, d landDeps) bool {
	failed := false
	for _, res := range results {
		if res.Kind != landPushed {
			continue
		}
		if head := headSHA(res.Repo, d); head != res.SHA {
			fmt.Fprintf(d.info(), "%s: skipped install (HEAD %s is not the pushed %s)\n", res.Repo, head, res.SHA)
			failed = true
			continue
		}
		if installOne(ctx, res.Repo, d) {
			failed = true
		}
	}
	return failed
}

func makefileName(dir string) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	for _, name := range []string{"GNUmakefile", "Makefile", "makefile"} {
		if _, err := root.Stat(name); err == nil {
			return name
		}
	}
	return ""
}

func makeHasInstall(ctx context.Context, dir string) bool {
	cmd, _, cancel := boundedCommand(ctx, childTimeout, "make", "-q", "install")
	defer cancel()
	cmd.Dir = dir
	cmd.Env = topLevelMakeEnv()
	cmd.Stdin = nil
	if err := cmd.Run(); err == nil {
		return true
	}
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 {
		return true
	}
	return false
}

// topLevelMakeEnv drops a calling make's state: another repo's install is not
// its sub-make, and an inherited MAKELEVEL makes it print "Entering directory".
func topLevelMakeEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "MAKELEVEL" || name == "MAKEFLAGS" || name == "MFLAGS"
	})
}

func runMakeInstall(ctx context.Context, dir string) (string, error) {
	cmd, limited, cancel := boundedCommand(ctx, childTimeout, "make", "install")
	defer cancel()
	cmd.Dir = dir
	cmd.Env = topLevelMakeEnv()
	cmd.Stdin = nil
	return limited(cmd.CombinedOutput())
}

func installOne(ctx context.Context, repo string, d landDeps) bool {
	if names := dirtyTracked(repo, d); len(names) > 0 {
		fmt.Fprintln(d.info(), dirtySkipLine(repo, names))
		return false
	}
	if makefileName(repo) == "" {
		fmt.Fprintln(d.info(), repo+": skipped (no Makefile)")
		return false
	}
	if !makeHasInstall(ctx, repo) {
		fmt.Fprintln(d.info(), repo+": skipped (no install target)")
		return false
	}
	out, err := runMakeInstall(ctx, repo)
	if err != nil {
		lines := tail(out, 40)
		if len(lines) == 0 {
			fmt.Fprintln(d.info(), repo+": "+err.Error())
		} else {
			for _, line := range lines {
				fmt.Fprintln(d.info(), line)
			}
		}
		return true
	}
	describe := lastNonEmptyLine(out)
	if describe == "" {
		describe = "make install"
	}
	fmt.Fprintln(d.info(), repo+": installed "+describe)
	return false
}

type landKind int

const (
	landSkipped landKind = iota
	landPushed
	landPR
	landRed
)

type landResult struct {
	Repo     string
	Kind     landKind
	Lines    []string
	URL      string
	PRState  string
	PRNumber int
	Slug     string
	Default  string
	Route    string
	Queue    bool
	Log      string // gate log of a red gate
	Moved    bool   // push rejected because origin moved (no-rebase route)
	// NotEnqueued is a PR that is neither queued nor set to auto-merge, or whose state is unknown.
	NotEnqueued bool
	SHA         string // pushed commit
}

type landJSON struct {
	Repos []landJSONRepo `json:"repos"`
}

type landJSONRepo struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	URL    string `json:"url,omitempty"`
	State  string `json:"state,omitempty"`
	Detail string `json:"detail,omitempty"`
	SHA    string `json:"sha,omitempty"`
	Log    string `json:"log,omitempty"`
}

func jsonResults(results []landResult) []landJSONRepo {
	out := make([]landJSONRepo, 0, len(results))
	for _, res := range results {
		jr := landJSONRepo{Path: res.Repo, URL: res.URL, State: res.PRState}
		switch res.Kind {
		case landPushed:
			jr.Status = "pushed"
			jr.SHA = res.SHA
		case landSkipped:
			jr.Status = "skipped"
			jr.Detail = skipReason(res.Lines)
		case landRed:
			jr.Status = "red"
			jr.Detail = strings.Join(res.Lines, "\n")
			jr.Log = res.Log
		case landPR:
			jr.Status = "pr"
		}
		out = append(out, jr)
	}
	return out
}

// skipReason is the parenthesised reason of a `DIR: skipped (reason)` line.
func skipReason(lines []string) string {
	for _, l := range lines {
		if _, rest, ok := strings.Cut(l, ": skipped ("); ok {
			return strings.TrimSuffix(rest, ")")
		}
	}
	return ""
}

func isUmbrella(r string) bool {
	_, err := os.Stat(filepath.Join(r, ".gitmodules")) //nolint:gosec,nolintlint // r is a land repo path; gosec's G703 taint pass flags this only on some runs
	return err == nil
}

func orderRepos(repos []string) []string {
	var ordered, umbrellas []string
	for _, r := range repos {
		if isUmbrella(r) {
			umbrellas = append(umbrellas, r)
		} else {
			ordered = append(ordered, r)
		}
	}
	return append(ordered, umbrellas...)
}

func (d landDeps) lockLand(ctx context.Context, repo string) (func(), error) {
	notice, after := d.lockNotice, d.lockAfter
	if notice == nil {
		notice = os.Stderr
	}
	if after == 0 {
		after = 2 * time.Second
	}
	return gitx.New(repo).LockLandWithNotice(ctx, notice, after)
}

func landOne(r string, d landDeps) landResult {
	repo, err := toplevel(r, d)
	if err != nil {
		return landResult{Repo: r, Kind: landSkipped, Lines: []string{r + ": skipped (not a git repo)"}}
	}
	// Another land of this repo would gate and push the same commits; wait for it, then see what it left.
	unlock, err := d.lockLand(d.ctx, repo)
	if err != nil {
		return landResult{Repo: repo, Kind: landSkipped, Lines: []string{repo + ": skipped (cannot take the land lock: " + err.Error() + ")"}}
	}
	defer unlock()
	res := landResult{Repo: repo}
	d.repo = repo

	def, ok := defaultBranchChecked(repo, d)
	if !ok {
		res.Kind = landSkipped
		res.Lines = []string{repo + ": skipped (cannot determine default branch)"}
		return res
	}
	res.Default = def
	if d.sha != "" {
		return landSha(repo, def, d)
	}
	why, behind, first := landPreconditions(repo, def, d, false)
	if why != "" {
		res.Kind = landSkipped
		res.Lines = []string{repo + ": skipped (" + why + ")"}
		if strings.HasPrefix(why, "dirty tracked files") {
			res.Lines = []string{dirtySkipLine(repo, dirtyTracked(repo, d))}
		}
		return res
	}
	if first != "" {
		return landFirstPush(repo, def, first, "", d)
	}
	if behind > 0 {
		if !pullRebase(repo, d) {
			res.Kind = landSkipped
			res.Lines = []string{fmt.Sprintf("%s: skipped (behind %d, rebase not clean)", repo, behind)}
			return res
		}
		ahead, _, err := aheadBehind(repo, d)
		if err != nil {
			res.Kind = landRed
			res.Lines = []string{summaryRed(repo, err.Error())}
			return res
		}
		if ahead == 0 {
			res.Kind = landSkipped
			res.Lines = []string{summarySkippedAlreadyUpstream(repo)}
			return res
		}
	}

	// gateHeadSHA ends on the HEAD and tree check against gated, so nothing runs between that check and the push.
	gated, line, log, ok := gateHeadSHA(repo, d)
	if !ok {
		res.Kind = landRed
		res.Lines = []string{line}
		res.Log = log
		return res
	}
	// Push and branch the gated commit, not whatever HEAD became after the gate.
	res = landByRules(repo, def, d, landPushOpts{remote: pushRemote(repo, def, d), pushRef: gated, pushTo: def, prRef: gated, logRange: "@{u}.." + gated})
	if res.Kind == landPR && !flagNotEnqueued(&res) {
		resetToRemote(repo, pushRemote(repo, def, d)+"/"+def, gated, d, &res)
	}
	return res
}

// landPreconditions names why a land of repo would skip it before any catch-up, gate or push, or returns "" with how far it is behind its upstream.
// The real land and --dry-run both call it, so they refuse the same repos.
func landPreconditions(repo, def string, d landDeps, dryRun bool) (why string, behind int, first string) {
	if len(dirtyTracked(repo, d)) > 0 {
		return "dirty tracked files", 0, ""
	}
	cur, err := currentBranch(repo, d)
	if err != nil {
		return "cannot determine current branch", 0, ""
	}
	if cur != def {
		return fmt.Sprintf("on %s, not %s", cur, def), 0, ""
	}
	if !dryRun && (!d.fetched || upstreamRemote(repo, def, d) != "origin") {
		_, _ = d.git.run(repo, "fetch", "-q")
	}
	ahead, behind, err := aheadBehind(repo, d)
	if err != nil {
		first, why = firstPushRemote(repo, def, d)
		return why, 0, first
	}
	if ahead == 0 {
		return "not ahead", 0, ""
	}
	if behind > 0 && d.noGate {
		return fmt.Sprintf("behind %d; --no-gate lands only the commit the caller gated", behind), 0, ""
	}
	return "", behind, ""
}

// firstPushRemote names the remote a default branch with no upstream is first published to, or why it is skipped:
// only a branch the remote does not have yet is published, since an existing one may hold other history.
func firstPushRemote(repo, def string, d landDeps) (remote, why string) {
	if gitLine(repo, d, "config", "--get", "branch."+def+".remote") != "" {
		return "", "no upstream"
	}
	remote = defaultRemote(repo, d)
	if remote == "" {
		return "", "no upstream"
	}
	out, err := d.git.run(repo, "ls-remote", remote, "refs/heads/"+def)
	if err != nil {
		return "", "no upstream"
	}
	if strings.TrimSpace(out) != "" {
		return "", fmt.Sprintf("no upstream; %s has %s: run git branch --set-upstream-to=%s/%s", remote, def, remote, def)
	}
	// A rule against creating the branch would otherwise surface as a raw rejected push, after the gate.
	slug := slugFromOrigin(gitLine(repo, d, "remote", "get-url", "--push", remote))
	if slug == "" {
		slug = slugFromOrigin(gitLine(repo, d, "config", "--get", "remote."+remote+".url"))
	}
	if slug != "" && slices.Contains(lookupRules(slug, def, d), "creation") {
		return "", fmt.Sprintf("no upstream; a ruleset on %s blocks creating %s", slug, def)
	}
	return remote, ""
}

// shaNotHead is why --sha cannot be gated: the gate runs on the checkout, which is HEAD.
const shaNotHead = "--sha can be gated only as HEAD; nothing pushed (--no-gate if already gated)"

// landFirstPush gates HEAD and publishes it as the remote's new default branch, then sets the upstream.
// With --sha it publishes sha instead: ungated under --no-gate, else only when sha is the gated HEAD.
func landFirstPush(repo, def, remote, sha string, d landDeps) landResult {
	res := landResult{Repo: repo, Default: def, Kind: landRed}
	if sha != "" && !d.noGate && headSHA(repo, d) != sha {
		res.Lines = []string{summaryRed(repo, shaNotHead)}
		return res
	}
	gated := sha
	if sha == "" || !d.noGate {
		var line, log string
		var ok bool
		if gated, line, log, ok = gateHeadSHA(repo, d); !ok {
			res.Lines = []string{line}
			res.Log = log
			return res
		}
		if sha != "" && gated != sha {
			res.Lines = []string{summaryRed(repo, shaNotHead)}
			return res
		}
	}
	// Every pin is new to a remote with no branch, so the range starts at the empty tree.
	flag, refusal := pushSubmodulePin(repo, gitLine(repo, d, "hash-object", "-t", "tree", os.DevNull)+".."+gated, d)
	if refusal != "" {
		res.Lines = []string{summaryRed(repo, refusal)}
		return res
	}
	// The gated commit is pushed by SHA, which -u cannot track, so the upstream is set afterwards.
	if out, err := pushRetryingDrop(d, repo, "push", flag, remote, gated+":refs/heads/"+def); err != nil && !remoteHolds(repo, d, remote, gated, def) {
		res.Lines = []string{summaryRed(repo, out)}
		if pushRejectedProtected(out) {
			// No PR route exists yet: a PR needs the base branch this push would create.
			res.Lines = []string{repo + ": red (a branch rule on " + remote + " refused creating " + def + "; create it with the rule bypassed, then land)"}
		}
		return res
	}
	res.Kind = landPushed
	res.Route = "direct"
	res.SHA = gated
	res.Lines = []string{summaryPushed(repo, gated) + " (first push, upstream set)"}
	if out, err := d.git.run(repo, "branch", "--set-upstream-to="+remote+"/"+def, def); err != nil {
		res.Lines = []string{summaryPushed(repo, gated) + " (first push)", repo + ": warning: upstream not set (" + gitErrDetail(out, err) + ")"}
	}
	return res
}

// pullRebase rebases onto the upstream and aborts a rebase that fails, under the commit lock: an rgit
// commit landing mid-rebase would fail the rebase's ref update, and the abort would reset it away.
func pullRebase(repo string, d landDeps) bool {
	unlock, err := gitx.New(repo).LockCommits(d.ctx)
	if err != nil {
		return false
	}
	defer unlock()
	if _, err := d.git.run(repo, "pull", "-q", "--rebase"); err != nil {
		abortRebase(repo, d)
		return false
	}
	return true
}

// abortRebase aborts a stopped rebase, then rewrites any tracked file whose
// worktree copy differed from the index just before: a rebase leaves clean
// merges staged and conflicts unmerged, so an unstaged modification is an
// edit made by someone else, which the abort's hard reset would discard.
func abortRebase(dir string, d landDeps) {
	out, _ := d.git.run(dir, "diff", "--name-only", "-z", "--diff-filter=M")
	unmerged, _ := d.git.run(dir, "diff", "--name-only", "-z", "--diff-filter=U")
	conflicted := map[string]bool{}
	for _, name := range gitx.SplitNUL([]byte(unmerged)) {
		conflicted[name] = true
	}
	kept := map[string][]byte{}
	for _, name := range gitx.SplitNUL([]byte(out)) {
		if conflicted[name] {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil { //nolint:gosec // git-listed path inside the repo being landed
			kept[name] = b
		}
	}
	_, _ = d.git.run(dir, "rebase", "--abort")
	for name, b := range kept {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil {
			_ = os.WriteFile(filepath.Join(dir, name), b, fi.Mode().Perm())
		}
	}
}

// resetToRemote moves the checkout off commits that now live in a PR, only while HEAD is still the
// commit that was branched: a commit made meanwhile is left on the branch with a warning.
func resetToRemote(repo, target, branched string, d landDeps, res *landResult) {
	unlock, err := gitx.New(repo).LockCommits(d.ctx)
	if err != nil {
		res.Lines = append(res.Lines, fmt.Sprintf("%s: warning: local %s not reset (%v)", repo, branchOrHEAD(repo, d), err))
		return
	}
	defer unlock()
	if head := headSHA(repo, d); head != branched {
		res.Lines = append(res.Lines, repo+": warning: HEAD moved since the PR was opened; local branch not reset")
		return
	}
	if out, err := d.git.run(repo, "reset", "-q", "--keep", target); err != nil {
		res.Lines = append(res.Lines, fmt.Sprintf("%s: warning: local %s not reset (%s); its commits are in the PR, run git reset --keep %s once the tree is clean",
			repo, branchOrHEAD(repo, d), strings.TrimSpace(out), target))
	}
}

// landSha lands one already-committed ahead commit by the repo's branch rules. The working tree and
// the local default branch stay as they are, so a dirty checkout or newer unpushed commits do not block it.
func landSha(repo, def string, d landDeps) landResult {
	res := landResult{Repo: repo, Default: def, Kind: landSkipped}
	sha, err := d.git.run(repo, "rev-parse", "--verify", "-q", d.sha+"^{commit}")
	sha = strings.TrimSpace(sha)
	if err != nil || sha == "" {
		res.Lines = []string{fmt.Sprintf("%s: skipped (no commit %s)", repo, d.sha)}
		return res
	}
	cur, err := currentBranch(repo, d)
	if err != nil {
		res.Lines = []string{repo + ": skipped (cannot determine current branch)"}
		return res
	}
	if cur != def {
		res.Lines = []string{fmt.Sprintf("%s: skipped (on %s, not %s)", repo, cur, def)}
		return res
	}
	_, _ = d.git.run(repo, "fetch", "-q")
	if _, err := d.git.run(repo, "merge-base", "--is-ancestor", sha, "HEAD"); err != nil {
		res.Lines = []string{fmt.Sprintf("%s: skipped (%s is not on %s)", repo, d.sha, def)}
		return res
	}
	if _, err := d.git.run(repo, "rev-parse", "--verify", "-q", "@{u}"); err != nil {
		first, why := firstPushRemote(repo, def, d)
		if first == "" {
			res.Lines = []string{repo + ": skipped (" + why + ")"}
			return res
		}
		return landFirstPush(repo, def, first, sha, d)
	}
	if _, err := d.git.run(repo, "merge-base", "--is-ancestor", sha, "@{u}"); err == nil {
		res.Lines = []string{summarySkippedAlreadyUpstream(repo)}
		return res
	}
	if !d.noGate {
		if names := dirtyTracked(repo, d); len(names) > 0 {
			res.Lines = []string{dirtySkipLine(repo, names)}
			return res
		}
		if head := headSHA(repo, d); head != sha {
			res.Kind = landRed
			res.Lines = []string{summaryRed(repo, shaNotHead)}
			return res
		}
		if line, log, ok := gateHead(repo, d); !ok {
			res.Kind = landRed
			res.Lines = []string{line}
			res.Log = log
			return res
		}
	}
	res = landByRules(repo, def, d, landPushOpts{remote: pushRemote(repo, def, d), pushRef: sha, pushTo: def, prRef: sha, logRange: "@{u}.." + sha})
	if res.Kind == landPR {
		flagNotEnqueued(&res)
	}
	return res
}

// flagNotEnqueued marks a PR that is neither queued nor set to auto-merge, or whose state is
// unknown, and puts the note first in its lines.
func flagNotEnqueued(res *landResult) bool {
	var note string
	switch res.PRState {
	case prStateUnknown:
		note = res.Repo + ": note: PR state unknown (lookup failed)"
	case "":
		note = res.Repo + ": note: PR open but neither queued nor set to auto-merge"
	default:
		return false
	}
	res.NotEnqueued = true
	res.Lines = append([]string{note}, res.Lines...)
	return true
}

// maxNames caps how many paths one refusal line names.
const maxNames = 8

func capNames(names []string) string {
	if len(names) > maxNames {
		names = append(names[:maxNames:maxNames], fmt.Sprintf("and %d more", len(names)-maxNames))
	}
	return strings.Join(names, ", ")
}

// lsFilesOthers lists untracked files under repo's ignore rules, or with ignored set the ignored ones
// (narrowed by pathspec); the one place land builds this listing.
func lsFilesOthers(repo string, d landDeps, ignored bool, pathspec ...string) ([]string, error) {
	args := []string{"ls-files", "-z", "--others"}
	if ignored {
		args = append(args, "--ignored")
	}
	args = append(args, "--exclude-standard")
	if len(pathspec) > 0 {
		args = append(args, "--")
		args = append(args, pathspec...)
	}
	out, err := d.git.run(repo, args...)
	if err != nil {
		return nil, err
	}
	return gitx.SplitNUL([]byte(out)), nil
}

// untrackedNames lists the untracked, non-ignored files gateHead refuses to gate over.
func untrackedNames(repo string, d landDeps) (string, error) {
	names, err := lsFilesOthers(repo, d, false)
	return capNames(names), err
}

// gateBaseline is the state a gate must start from and end at: HEAD and the tracked status, with no
// untracked file the gate could pass over.
type gateBaseline struct {
	head, status, untracked string
}

// snapshotGateState reads the baseline; an unreadable piece is an error, never "clean".
func snapshotGateState(repo string, d landDeps) (gateBaseline, error) {
	head, err := d.git.run(repo, "rev-parse", "HEAD")
	if err != nil {
		return gateBaseline{}, fmt.Errorf("cannot read HEAD: %s", strings.TrimSpace(head))
	}
	st, err := d.git.run(repo, "status", "--porcelain=v1", "-z", "-uno")
	if err != nil {
		return gateBaseline{}, fmt.Errorf("cannot read status: %s", strings.TrimSpace(st))
	}
	untracked, err := untrackedNames(repo, d)
	if err != nil {
		return gateBaseline{}, fmt.Errorf("cannot list untracked files: %w", err)
	}
	return gateBaseline{head: head, status: st, untracked: untracked}, nil
}

// refusal is why a gate must not start from this baseline; empty when it may.
func (b gateBaseline) refusal() string {
	// The gate runs in this checkout, so an untracked file could make it pass for a commit that lacks it.
	if b.untracked != "" {
		return "untracked files (" + b.untracked + "); add or ignore them first"
	}
	// An edit that landed after the dirty check would be gated with the tree and then ride along unpushed.
	if strings.TrimSpace(b.status) != "" {
		return "tracked files changed before the gate (" + dirtyNames(b.status) + ")"
	}
	return ""
}

// gateHead runs the repo's full gate on its HEAD before anything is pushed. It returns the
// summary line when the gate is red or HEAD or the tree moved during it.
func gateHead(repo string, d landDeps) (line, logPath string, ok bool) {
	_, line, logPath, ok = gateHeadSHA(repo, d)
	return line, logPath, ok
}

// gateHeadSHA is gateHead for a caller that pushes the gated commit by SHA: the commit comes from
// the gate's own baseline, so a pass can only ever be for it.
func gateHeadSHA(repo string, d landDeps) (gated, line, logPath string, ok bool) {
	if d.noGate {
		if gated = headSHA(repo, d); gated == "" {
			return "", summaryRed(repo, "cannot resolve HEAD to gate; nothing pushed"), "", false
		}
		return gated, "", "", true
	}
	base, err := snapshotGateState(repo, d)
	if err != nil {
		return "", repo + ": error: " + err.Error() + "; nothing pushed", "", false
	}
	if why := base.refusal(); why != "" {
		return "", repo + ": error: " + why + "; nothing pushed", "", false
	}
	headBefore, statusBefore := base.head, base.status
	gated = strings.TrimSpace(headBefore)
	d.starting("gate")
	out, gateErr := d.gate(repo, true)
	logdir := filepath.Join(d.cacheHome(), "land")
	sum := sha256.Sum256([]byte(repo))
	logPath = filepath.Join(logdir, filepath.Base(repo)+"-"+hex.EncodeToString(sum[:4])+"-"+strconv.Itoa(d.pid)+".log")
	logBody := out
	if gateErr != nil && out == "" {
		logBody = gateErr.Error() + "\n"
	}
	logErr := os.MkdirAll(logdir, 0o750)
	if logErr == nil {
		pruneGateLogs(logdir, d.clock.Now())
		logErr = os.WriteFile(logPath, []byte(logBody), 0o600)
	}
	if gateErr != nil {
		var names string
		names, logPath = redGateNames(repo, out, logPath, gateErr, d)
		if logErr != nil && !fileExists(logPath) {
			diag := strings.Join(tail(logBody, 20), "\n")
			return "", repo + ": red (gate failed: " + names + "; log not written: " + logErr.Error() + ")\n" + diag, "", false
		}
		return "", repo + ": red (gate failed: " + names + "; log " + logPath + ")", logPath, false
	}
	if d.gateResult != nil {
		if res := d.gateResult(repo); res != nil && res.reused() {
			fmt.Fprintf(d.info(), "%s: gate: reused the recorded pass of %s\n", repo, strings.TrimSpace(headBefore)[:min(7, len(strings.TrimSpace(headBefore)))])
		}
	}
	if msg := gateMoved(repo, headBefore, statusBefore, d); msg != "" {
		return "", msg, "", false
	}
	return gated, "", "", true
}

// redGateNames names the failed gates and the log to show from this run's own result; a run that failed
// before any gate ran is named by gate's own error.
func redGateNames(repo, out, logPath string, gateErr error, d landDeps) (names, log string) {
	log = logPath
	if hit, ok := errors.AsType[*landLimitError](gateErr); ok {
		return hit.Error(), log
	}
	var res *gateResult
	if d.gateResult != nil {
		res = d.gateResult(repo)
	}
	if res != nil {
		ns, l := res.failed()
		names = strings.Join(ns, ",")
		if l != "" {
			log = l
		}
		if names == "" && res.Error != "" {
			names = res.Error
		}
	}
	if names == "" {
		names = failedGateNames(out)
	}
	if names == "?" {
		if names = redDetail(out); names == "" {
			names = gateErr.Error()
		}
	}
	return names, log
}

// gateMoved is the refusal line when HEAD, the tracked tree or the untracked files differ from what was gated, or cannot be read.
func gateMoved(repo, headBefore, statusBefore string, d landDeps) string {
	now, err := snapshotGateState(repo, d)
	if err != nil {
		return repo + ": error: " + err.Error() + " after the gate; nothing pushed"
	}
	if strings.TrimSpace(now.head) != strings.TrimSpace(headBefore) {
		return repo + ": error: HEAD moved during the gate; nothing pushed, re-run"
	}
	if now.status != statusBefore {
		return repo + ": error: gate modified tracked files (" + dirtyNames(now.status) + "); nothing pushed, commit or revert them"
	}
	// The baseline refused any untracked file, so one now appeared while the gate ran and may have passed it.
	if now.untracked != "" {
		return repo + ": error: untracked files appeared during the gate (" + now.untracked + "); nothing pushed, add or ignore them"
	}
	return ""
}

type landPushOpts struct {
	// remote is where the branch rules are read and the push goes; origin when empty.
	remote   string
	pushDir  string
	pushRef  string
	pushTo   string
	prRef    string
	logRange string
	// afterGate words the origin-moved error for a push that follows a gate.
	afterGate bool
	// slug is the GitHub slug of the push's remote, so a refusal can drop its cached settings.
	slug string
}

func landByRules(repo, def string, d landDeps, opts landPushOpts) landResult {
	res := landResult{Repo: repo, Default: def}
	pushDir := opts.pushDir
	if pushDir == "" {
		pushDir = repo
	}
	prRef := opts.prRef
	if prRef == "" {
		prRef = "HEAD"
	}
	logRange := opts.logRange
	if logRange == "" {
		logRange = "@{u}..HEAD"
	}

	remote := opts.remote
	if remote == "" {
		remote = "origin"
	}
	// The push URL is where the push goes, so rules and PRs follow it when it names a GitHub repo.
	slug := slugFromOrigin(gitLine(repo, d, "remote", "get-url", "--push", remote))
	if slug == "" {
		slug = slugFromOrigin(gitLine(repo, d, "config", "--get", "remote."+remote+".url"))
	}
	res.Slug = slug
	opts.slug = slug
	var rules []string
	if slug != "" {
		rules = lookupRules(slug, def, d)
	}
	needPR, mergeQueue := rulesNeedPR(rules)
	res.Queue = mergeQueue
	if !needPR {
		if direct, done := pushDirect(repo, pushDir, remote, d, opts, res); done {
			return direct
		}
	}

	br := "land/" + d.clock.Now().UTC().Format("20060102-150405")
	subj := gitLine(repo, d, "log", "--format=- %s", logRange)
	if _, err := d.git.run(repo, "branch", br, prRef); err != nil {
		res.Kind = landRed
		res.Lines = []string{summaryRed(repo, err.Error())}
		return res
	}
	// The remote copy carries the PR; the local ref and its remote-tracking
	// ref only fed the push.
	defer func() {
		_, _ = d.git.run(repo, "branch", "-D", br)
		_, _ = d.git.run(repo, "update-ref", "-d", "refs/remotes/"+remote+"/"+br)
	}()
	flag, refusal := pushSubmodulePin(repo, logRange, d)
	if refusal != "" {
		res.Kind = landRed
		res.Lines = []string{summaryRed(repo, refusal)}
		return res
	}
	pushOut, err := pushRetryingDrop(d, repo, "push", flag, remote, br)
	if err != nil {
		dropSettingsOnHint(d.gh, slug, pushOut)
		res.Kind = landRed
		res.Lines = []string{summaryRed(repo, pushOut)}
		return res
	}
	url, err := d.gh.createPR(repo, slug, br, subj)
	if err != nil {
		dropSettingsOnHint(d.gh, slug, err.Error())
		res.Kind = landRed
		res.Lines = []string{summaryRed(repo, err.Error())}
		return res
	}
	res.URL = url
	strategy := ""
	if !mergeQueue {
		strategy = mergeStrategy(slug, d)
	}
	// Plain merge first: with no required checks GitHub treats the PR as
	// mergeable now, so --auto only warns and queues nothing. A plain merge
	// that succeeds has merged, queued or (merge queue, checks pending) enabled
	// auto-merge already, so --auto is only the fallback for pending checks.
	if err := d.gh.mergePR(repo, slug, br, false, strategy); err != nil {
		dropSettingsOnHint(d.gh, slug, err.Error())
		// strategy is empty for a merge queue, so the queued request names no merge method.
		if err := d.gh.mergePR(repo, slug, br, true, strategy); err != nil {
			dropSettingsOnHint(d.gh, slug, err.Error())
		}
	}
	num, _ := d.gh.prNumber(repo, slug, br)
	res.PRNumber = num
	queued := ""
	if owner, name, ok := splitSlug(slug); ok && num > 0 {
		info, err := d.gh.pullRequest(owner, name, num)
		if err != nil {
			queued = prStateUnknown
		} else {
			queued = judgePRState(info)
			if res.URL == "" {
				res.URL = info.URL
			}
		}
	}
	res.PRState = queued
	if mergeQueue {
		res.Route = "queue"
	} else {
		res.Route = "PR"
	}
	res.Kind = landPR
	res.Lines = append(res.Lines, summaryPR(repo, res.URL, queued))
	return res
}

type landBranchPrep struct {
	repo, branch, def, wt string
	dirty, noPush         bool
	// wtCreated is true when land made wt itself; a worktree that was already there with ignored files is removed only when landWorktreeBlocker finds nothing.
	wtCreated bool
	// gated is the worktree HEAD the gate ran on.
	gated string
	// gatedDef is the default-branch tip when that gate started.
	gatedDef string
	opts     landPushOpts
	// known carries the remotes read while preparing into the cleanup; nil reads them from git.
	known *landKnown
}

func landBranch(ctx context.Context, repoArg, branch string, install, noPush bool, d landDeps) exitcode.Code {
	unlock, err := d.lockLand(ctx, repoArg)
	if err != nil {
		fmt.Fprintf(d.stderr, "error: cannot take the land lock for %s: %v\n", repoArg, err)
		return exitcode.GitFailure
	}
	defer unlock()
	prep, code := prepareLandBranch(repoArg, branch, "", noPush, d)
	if code != exitcode.Success {
		return code
	}
	prep.gated = headSHA(prep.wt, d)
	if prep.gated == "" {
		fmt.Fprintf(d.stderr, "error: cannot resolve HEAD of %s to gate; nothing landed\n", prep.wt)
		dropCreatedLandWorktree(prep, d)
		return exitcode.GitFailure
	}
	prep.gatedDef = gitLine(prep.repo, d, "rev-parse", "refs/heads/"+prep.def)
	logPath, code := gateLandBranch(prep, d)
	if code != exitcode.Success {
		if d.branchJSON != nil {
			d.branchJSON.Log = logPath
			if noPush {
				d.branchJSON.Route = "local"
			}
		}
		dropCreatedLandWorktree(prep, d)
		return code
	}
	code = finishLandBranch(ctx, prep, logPath, install, noPush, d)
	if code != exitcode.Success {
		dropCreatedLandWorktree(prep, d)
	}
	return code
}

// landBranchRepo is where a --branch land happens: the main checkout, also when run from a linked worktree,
// as the worker that made the branch does. It is "" with the refusal printed when the main one is bare.
func landBranchRepo(repo string, d landDeps) string {
	if !isLinkedWorktree(repo, d) {
		return repo
	}
	main, _, bare := mainCheckout(repo, d)
	if bare || main == "" {
		fmt.Fprintf(d.stderr, "error: %s is a worktree of a bare repository; land --branch needs a main checkout to fast-forward\n", repo)
		return ""
	}
	return main
}

// prepareLandBranch rebases branch onto base, or onto the default branch when base is empty and the land is local.
// addLandWorktree checks branch out under the git dir, not TMPDIR: a repo's reflink seeding and a full build
// need its own filesystem, not tmpfs. git worktree add accepts the empty directory MkdirTemp leaves.
func addLandWorktree(repo, branch string, d landDeps) (string, exitcode.Code) {
	common, err := d.git.run(repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		fmt.Fprintf(d.stderr, "error: %s\n", strings.TrimSpace(common))
		return "", exitcode.GitFailure
	}
	tmp, err := os.MkdirTemp(strings.TrimSpace(common), "land-branch.")
	if err != nil {
		fmt.Fprintf(d.stderr, "error: %v\n", err)
		return "", exitcode.GitFailure
	}
	if out, err := d.git.run(repo, "worktree", "add", tmp, branch); err != nil {
		_ = os.RemoveAll(tmp)
		fmt.Fprintf(d.stderr, "error: %s\n", strings.TrimSpace(out))
		return "", exitcode.GitFailure
	}
	return tmp, 0
}

func prepareLandBranch(repoArg, branch, chainBase string, noPush bool, d landDeps) (landBranchPrep, exitcode.Code) {
	repo, err := toplevel(repoArg, d)
	if err != nil {
		fmt.Fprintf(d.stderr, "error: %s is not a git repo\n", repoArg)
		return landBranchPrep{}, exitcode.GitFailure
	}
	if repo = landBranchRepo(repo, d); repo == "" {
		return landBranchPrep{}, exitcode.InvalidUsage
	}
	if d.branchJSON != nil {
		d.branchJSON.Repo = repo
	}
	def, ok := defaultBranchChecked(repo, d)
	if !ok {
		fmt.Fprintf(d.stderr, "error: cannot determine default branch for %s\n", repo)
		return landBranchPrep{}, exitcode.GitFailure
	}
	if branch == def {
		fmt.Fprintf(d.stderr, "error: %s is the default branch; run rgit land\n", branch)
		return landBranchPrep{}, exitcode.InvalidUsage
	}
	dirty := len(dirtyTracked(repo, d)) > 0
	cur, err := currentBranch(repo, d)
	if err != nil {
		fmt.Fprintf(d.stderr, "error: cannot determine current branch for %s\n", repo)
		return landBranchPrep{}, exitcode.GitFailure
	}
	if !dirty || noPush {
		if cur != def {
			fmt.Fprintf(d.stderr, "error: %s is on %s, not %s\n", repo, cur, def)
			return landBranchPrep{}, exitcode.InvalidUsage
		}
	}
	if _, err := d.git.run(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		fmt.Fprintf(d.stderr, "error: branch %s does not exist\n", branch)
		return landBranchPrep{}, exitcode.InvalidUsage
	}
	wt, found := findBranchWorktree(repo, branch, d)
	if !found {
		tmp, code := addLandWorktree(repo, branch, d)
		if code != 0 {
			return landBranchPrep{}, code
		}
		wt = tmp
	}
	d.known = &landKnown{arg: repo, repo: repo, def: def, remote: upstreamRemote(repo, def, d)}
	prep := landBranchPrep{repo: repo, branch: branch, def: def, wt: wt, dirty: dirty, noPush: noPush, wtCreated: !found, known: d.known}
	base := def
	if chainBase != "" {
		base = chainBase
	}
	remote := ""
	if !noPush {
		remote = pushRemote(repo, def, d)
		_, _ = d.git.run(repo, "fetch", "-q", remote)
	}
	if !noPush && !dirty {
		// A clean main that fell behind its remote would make the push look like a remote move forever.
		_, _ = ffOnly(repo, remote, def, d)
	}
	if dirty && !noPush {
		base = remote + "/" + def
		prep.opts = landPushOpts{
			remote:   remote,
			pushDir:  wt,
			pushTo:   def,
			prRef:    branch,
			logRange: remote + "/" + def + ".." + branch,
		}
	}
	if !dirty && !noPush {
		// Gate and push from the one worktree so a pre-push hook's gate sees the root already gated.
		prep.opts = landPushOpts{remote: remote, pushDir: wt, pushTo: def}
	}
	prep.opts.afterGate = true
	if names := dirtyTracked(wt, d); len(names) > 0 {
		fmt.Fprintf(d.stderr, "error: worktree %s has uncommitted changes (%s); %s not rebased\n", wt, strings.Join(names, ", "), branch)
		dropCreatedLandWorktree(prep, d)
		return landBranchPrep{}, exitcode.LandSkipped
	}
	unlock, err := gitx.New(wt).LockCommits(d.ctx)
	if err != nil {
		fmt.Fprintf(d.stderr, "error: %v\n", err)
		dropCreatedLandWorktree(prep, d)
		return landBranchPrep{}, exitcode.GitFailure
	}
	defer unlock()
	if err := rebaseLandBranch(wt, base, d); err != nil {
		files, _ := d.git.run(wt, "diff", "--name-only", "-z", "--diff-filter=U")
		abortRebase(wt, d)
		names := gitx.SplitNUL([]byte(files))
		dropCreatedLandWorktree(prep, d)
		if len(names) == 0 {
			fmt.Fprintf(d.stderr, "error: rebase failed: %v\n", err)
			return landBranchPrep{}, exitcode.GitFailure
		}
		fmt.Fprintf(d.stderr, "conflict: hand to solver (worktree %s, files %s)\n", wt, strings.Join(names, ", "))
		return landBranchPrep{}, exitcode.LandConflict
	}
	return prep, exitcode.Success
}

// rebaseLandBranch puts the branch on base. A branch already descended from base needs no rebase (a plain one
// would flatten its merge commits and redo conflicts they resolved); a branch holding merges is rebased with
// --rebase-merges so those resolutions survive.
func rebaseLandBranch(wt, base string, d landDeps) error {
	if _, err := d.git.run(wt, "merge-base", "--is-ancestor", base, "HEAD"); err == nil {
		return nil
	}
	args := []string{"rebase"}
	if n, err := d.git.run(wt, "rev-list", "--merges", "--count", base+"..HEAD"); err == nil && strings.TrimSpace(n) != "0" {
		args = append(args, "--rebase-merges")
	}
	out, err := d.git.run(wt, append(args, base)...)
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
	}
	return nil
}

// landBranches lands branches locally in order behind one gate. Each is rebased onto the one before, so the
// last holds them all; the default branch moves only when that gate is green.
func landBranches(ctx context.Context, repoArg string, branches []string, install bool, d landDeps) exitcode.Code {
	seen := map[string]bool{}
	for _, b := range branches {
		if seen[b] {
			fmt.Fprintf(d.stderr, "rgit land: --branch %s given twice\n", b)
			return exitcode.InvalidUsage
		}
		seen[b] = true
	}
	unlock, err := d.lockLand(ctx, repoArg)
	if err != nil {
		fmt.Fprintf(d.stderr, "error: cannot take the land lock for %s: %v\n", repoArg, err)
		return exitcode.GitFailure
	}
	defer unlock()
	tips := make(map[string]string, len(branches))
	for _, b := range branches {
		out, err := d.git.run(repoArg, "rev-parse", "--verify", "refs/heads/"+b)
		if err != nil {
			fmt.Fprintf(d.stderr, "error: cannot resolve branch %s: %s\n", b, strings.TrimSpace(out))
			return exitcode.GitFailure
		}
		tips[b] = strings.TrimSpace(out)
	}
	var preps []landBranchPrep
	rebased := make(map[string]string, len(branches))
	merged := false
	defer func() {
		if merged {
			return
		}
		for _, prep := range preps {
			unlock, err := gitx.New(prep.wt).LockCommits(context.WithoutCancel(ctx))
			if err != nil {
				fmt.Fprintf(d.stderr, "error: cannot restore %s: %v\n", prep.branch, err)
				continue
			}
			branch, branchErr := currentBranch(prep.wt, d)
			if branchErr != nil || branch != prep.branch || rebased[prep.branch] == "" ||
				headSHA(prep.wt, d) != rebased[prep.branch] || len(dirtyTracked(prep.wt, d)) > 0 {
				fmt.Fprintf(d.stderr, "error: %s changed during land; cannot restore its original tip\n", prep.branch)
			} else if out, err := d.git.run(prep.wt, "reset", "--keep", tips[prep.branch]); err != nil {
				fmt.Fprintf(d.stderr, "error: cannot restore %s: %s\n", prep.branch, strings.TrimSpace(out))
			}
			unlock()
		}
		dropCreatedLandWorktrees(preps, d)
	}()
	chain := ""
	for _, b := range branches {
		prep, code := prepareLandBranch(repoArg, b, chain, true, d)
		if code != exitcode.Success {
			fmt.Fprintf(d.stderr, "rgit land: %s did not land (rebase onto %s); nothing merged\n", b, baseName(chain, "the default branch"))
			return code
		}
		preps = append(preps, prep)
		rebased[b] = headSHA(prep.wt, d)
		chain = b
	}
	last := preps[len(preps)-1]
	last.gated = headSHA(last.wt, d)
	if last.gated == "" {
		fmt.Fprintf(d.stderr, "error: cannot resolve HEAD of %s to gate; nothing landed\n", last.wt)
		return exitcode.GitFailure
	}
	last.gatedDef = gitLine(last.repo, d, "rev-parse", "refs/heads/"+last.def)
	logPath, code := gateLandBranch(last, d)
	if code != exitcode.Success {
		if d.branchJSON != nil {
			d.branchJSON.Log = logPath
			d.branchJSON.Route = "local"
		}
		fmt.Fprintf(d.stderr, "rgit land: gate ran against %s (%s combined); nothing merged\n", last.branch, strings.Join(branches, ", "))
		return code
	}
	if code := ffLandBranch(last, true, d); code != exitcode.Success {
		return code
	}
	merged = true
	for _, prep := range preps {
		prep.gated = last.gated
		sha := gitLine(prep.repo, d, "rev-parse", prep.branch)
		cleanupLandBranch(prep, &landResult{Kind: landPushed, Route: "direct"}, true, d)
		printLandBranchLine(prep, sha, logPath, "local", d)
	}
	if install && installOne(ctx, last.repo, d) {
		return exitcode.LandInstallFailed
	}
	return exitcode.Success
}

func baseName(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

const gateLogMaxAge = 14 * 24 * time.Hour

// pruneGateLogs removes gate logs in dir that are older than gateLogMaxAge.
func pruneGateLogs(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".log") && now.Sub(info.ModTime()) > gateLogMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func gateLandBranch(prep landBranchPrep, d landDeps) (string, exitcode.Code) {
	// The gate runs in BR's worktree, so an untracked file could make it pass for a commit that lacks it.
	base, err := snapshotGateState(prep.wt, d)
	if err != nil {
		fmt.Fprintln(d.stderr, prep.wt+": error: "+err.Error()+"; nothing landed")
		return "", exitcode.GitFailure
	}
	if why := base.refusal(); why != "" {
		fmt.Fprintln(d.stderr, prep.wt+": error: "+why+"; nothing landed")
		return "", exitcode.LandSkipped
	}
	logdir := filepath.Join(d.cacheHome(), "land-branch")
	if err := os.MkdirAll(logdir, 0o750); err != nil {
		fmt.Fprintf(d.stderr, "error: %v\n", err)
		return "", exitcode.GitFailure
	}
	pruneGateLogs(logdir, d.clock.Now())
	safe := strings.ReplaceAll(prep.branch, "/", "_")
	logPath := filepath.Join(logdir, filepath.Base(prep.repo)+"-"+safe+"-"+strconv.Itoa(d.pid)+".log")
	// Linked worktrees omit gitignored env files the main checkout uses for the build.
	links := linkIgnoredEnvFiles(prep.repo, prep.wt, d)
	defer unlinkLandEnvLinks(links)
	pushFollows := !prep.noPush
	headBefore, statusBefore := base.head, base.status
	if prep.gated != "" && strings.TrimSpace(headBefore) != strings.TrimSpace(prep.gated) {
		fmt.Fprintf(d.stderr, "%s: error: %s moved before the gate; nothing landed, re-run\n", prep.wt, prep.branch)
		return "", exitcode.LandSkipped
	}
	moved := func() exitcode.Code {
		if msg := gateMoved(prep.wt, headBefore, statusBefore, d); msg != "" {
			fmt.Fprintln(d.stderr, msg)
			return exitcode.LandSkipped
		}
		return exitcode.Success
	}
	out, gateErr := d.gate(prep.wt, pushFollows)
	if gateErr != nil && out == "" {
		out = gateErr.Error() + "\n"
	}
	if werr := os.WriteFile(logPath, []byte(out), 0o600); werr != nil {
		fmt.Fprintf(d.stderr, "error: %v\n", werr)
		return "", exitcode.GitFailure
	}
	if d.cancelled() {
		return logPath, exitcode.Interrupted
	}
	if gateErr == nil {
		return logPath, moved()
	}
	fmt.Fprintln(d.stderr, logPath)
	for _, line := range tail(out, 40) {
		fmt.Fprintln(d.stderr, line)
	}
	return logPath, exitcode.LandGateRed
}

func isIgnoredEnvName(base string) bool {
	if base == ".env" || base == ".env.local" {
		return true
	}
	return strings.HasPrefix(base, ".env.") && strings.HasSuffix(base, ".local") &&
		len(base) > len(".env.")+len(".local")
}

func linkIgnoredEnvFiles(repo, wt string, d landDeps) []string {
	if repo == "" || wt == "" || repo == wt {
		return nil
	}
	rels, err := lsFilesOthers(repo, d, true,
		".env", ".env.local", ".env.*.local",
		":(glob)**/.env", ":(glob)**/.env.local", ":(glob)**/.env.*.local")
	if err != nil {
		return nil
	}
	var made []string
	for _, rel := range rels {
		if !isIgnoredEnvName(filepath.Base(rel)) {
			continue
		}
		dst := filepath.Join(wt, filepath.FromSlash(rel))
		if _, err := os.Lstat(dst); err == nil || !os.IsNotExist(err) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			fmt.Fprintf(d.stderr, "warning: gate runs without %s: %v\n", rel, err)
			continue
		}
		if err := os.Symlink(filepath.Join(repo, filepath.FromSlash(rel)), dst); err != nil {
			fmt.Fprintf(d.stderr, "warning: gate runs without %s: %v\n", rel, err)
			continue
		}
		made = append(made, dst)
	}
	return made
}

func unlinkLandEnvLinks(links []string) {
	for _, p := range links {
		_ = os.Remove(p)
	}
}

// ffLandBranch fast-forwards the default branch to the landed branch. A pushed branch does it only after the push, so a red push leaves main re-runnable.
func ffLandBranch(prep landBranchPrep, noPush bool, d landDeps) exitcode.Code {
	if prep.dirty && !noPush {
		return exitcode.Success
	}
	if code := refuseDefaultMovedDuringGate(prep, d); code != exitcode.Success {
		return code
	}
	// Merge the gated commit, not the branch name, which a later commit may have moved.
	if out, err := d.git.run(prep.repo, "merge", "--ff-only", prep.gated); err != nil {
		if overlap := mergeOverlapFiles(prep.repo, prep.branch, d); noPush && prep.dirty && len(overlap) > 0 {
			fmt.Fprintf(d.stderr, "error: %s has uncommitted changes to %s; %s not landed\n",
				prep.repo, strings.Join(overlap, ", "), prep.branch)
			return exitcode.DirtyOverlap
		}
		fmt.Fprintf(d.stderr, "error: %s\n", strings.TrimPrefix(strings.TrimSpace(out), "error: "))
		return exitcode.GitFailure
	}
	head := headSHA(prep.repo, d)
	if head != prep.gated {
		fmt.Fprintf(d.stderr, "error: HEAD %s != %s %s\n", head, prep.branch, prep.gated)
		return exitcode.GitFailure
	}
	return exitcode.Success
}

// refuseDefaultMovedDuringGate stops a fast-forward that would combine the gated
// commit with default-branch commits the gate never saw.
func refuseDefaultMovedDuringGate(prep landBranchPrep, d landDeps) exitcode.Code {
	if prep.gatedDef == "" {
		return exitcode.Success
	}
	now := gitLine(prep.repo, d, "rev-parse", "refs/heads/"+prep.def)
	if now == prep.gatedDef {
		return exitcode.Success
	}
	oneline, _ := d.git.run(prep.repo, "log", "--oneline", prep.gatedDef+".."+now)
	oneline = strings.TrimSpace(oneline)
	fmt.Fprintf(d.stderr, "error: %s moved during the gate (%s); rerun rgit land so the combination is gated; do not merge an ungated combination; nothing merged\n", prep.def, oneline)
	return exitcode.LandDefaultMoved
}

func finishLandBranch(ctx context.Context, prep landBranchPrep, logPath string, install, noPush bool, d landDeps) exitcode.Code {
	if noPush {
		if code := ffLandBranch(prep, noPush, d); code != exitcode.Success {
			return code
		}
	}
	sha := gitLine(prep.repo, d, "rev-parse", prep.branch)
	if noPush {
		// Merged into the local default branch, so the branch and its worktree are done either way.
		cleanupLandBranch(prep, &landResult{Kind: landPushed, Route: "direct"}, true, d)
		printLandBranchLine(prep, sha, logPath, "local", d)
		if install && installOne(ctx, prep.repo, d) {
			return exitcode.LandInstallFailed
		}
		return exitcode.Success
	}
	prep.opts.pushRef = prep.gated
	prep.opts.prRef = prep.gated
	if prep.opts.logRange == "" {
		prep.opts.logRange = "@{u}.." + prep.gated
	}
	res := landByRules(prep.repo, prep.def, d, prep.opts)
	if res.Kind == landRed {
		out := d.info()
		if res.Moved {
			out = d.stderr
		}
		for _, line := range res.Lines {
			fmt.Fprintln(out, line)
		}
		recordLandBranchJSON(prep, "", logPath, res.Route, d)
		return exitcode.LandRed
	}
	if !noPush {
		if code := ffLandBranch(prep, noPush, d); code != exitcode.Success {
			return code
		}
	}
	if res.Route == "direct" && res.SHA != "" {
		sha = res.SHA
	}
	if res.Kind == landPR && flagNotEnqueued(&res) {
		fmt.Fprintln(d.stderr, res.Lines[0])
		recordLandBranchJSON(prep, sha, logPath, res.Route, d)
		return exitcode.LandNotEnqueued
	}
	cleanupLandBranch(prep, &res, false, d)
	printLandBranchResult(prep, res, sha, logPath, d)
	if install && res.Kind == landPushed {
		if installOne(ctx, prep.repo, d) {
			return exitcode.LandInstallFailed
		}
	}
	return exitcode.Success
}

// dropCreatedLandWorktree removes a worktree land made for this prep. The branch stays.
func dropCreatedLandWorktree(prep landBranchPrep, d landDeps) {
	if !prep.wtCreated || prep.wt == "" || prep.repo == "" {
		return
	}
	_, _ = d.git.run(prep.repo, "worktree", "remove", prep.wt)
}

func dropCreatedLandWorktrees(preps []landBranchPrep, d landDeps) {
	for _, prep := range preps {
		dropCreatedLandWorktree(prep, d)
	}
}

// cleanupLandBranch writes resetToRemote's warnings into res, which printLandBranchResult prints.
func cleanupLandBranch(prep landBranchPrep, res *landResult, local bool, d landDeps) {
	if prep.known != nil {
		d.known = prep.known
	}
	remote := pushRemote(prep.repo, prep.def, d)
	if prep.dirty && !local {
		_, _ = d.git.run(prep.repo, "fetch", "-q", remote)
	} else if !prep.dirty && res.Route != "direct" {
		resetToRemote(prep.repo, remote+"/"+prep.def, prep.gated, d, res)
	}
	if res.Kind == landPR && res.PRState != "merged" {
		return
	}
	if d.keepWorktree {
		return
	}
	remove := []string{"worktree", "remove", prep.wt}
	if !prep.wtCreated && hasIgnoredFiles(prep.wt, d) {
		if why := landWorktreeBlocker(prep, d); why != "" {
			fmt.Fprintf(d.stderr, "worktree %s has ignored files; keeping it: %s\n", prep.wt, why)
			return
		}
		remove = []string{"worktree", "remove", "--force", prep.wt}
	}
	if why := unlockAgentWorktree(prep, d); why != "" {
		fmt.Fprintf(d.stderr, "worktree %s is locked; keeping it: %s\n", prep.wt, why)
		return
	}
	if _, err := d.git.run(prep.repo, remove...); err != nil {
		fmt.Fprintf(d.stderr, "worktree remove refused; keeping %s\n", prep.wt)
		return
	}
	fmt.Fprintf(d.info(), "removed worktree %s\n", prep.wt)
	del := []string{"branch", "-d", prep.branch}
	if prep.dirty && !local {
		if !cherryUpstream(prep.repo, prep.def, prep.branch, d) {
			return
		}
		del[1] = "-D"
	}
	if _, err := d.git.run(prep.repo, del...); err != nil {
		return
	}
	fmt.Fprintf(d.info(), "deleted branch %s\n", prep.branch)
}

// unlockAgentWorktree unlocks prep.wt when it is locked by a Claude Code agent (or with no reason), so a plain worktree
// remove can succeed; land has already refused a worktree with uncommitted changes. It returns why the worktree must be kept, or "" when it is unlocked or was never locked.
func unlockAgentWorktree(prep landBranchPrep, d landDeps) string {
	gd, err := d.git.run(prep.wt, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(gd), "locked"))
	if err != nil {
		return ""
	}
	reason := strings.TrimSpace(string(raw))
	if reason != "" && !strings.HasPrefix(reason, "claude agent ") {
		return "lock reason: " + reason
	}
	if _, err := d.git.run(prep.repo, "worktree", "unlock", prep.wt); err != nil {
		return "unlock failed (lock reason: " + reason + ")"
	}
	return ""
}

// landWorktreeBlocker names why prep.wt cannot be force-removed: a branch not yet in the default branch, tracked or untracked
// changes, a stash made on the branch, or a process whose cwd is inside it. Empty means only ignored files would be lost.
func landWorktreeBlocker(prep landBranchPrep, d landDeps) string {
	remote := upstreamRemote(prep.repo, prep.def, d)
	_, errLocal := d.git.run(prep.repo, "merge-base", "--is-ancestor", prep.branch, prep.def)
	_, errRemote := d.git.run(prep.repo, "merge-base", "--is-ancestor", prep.branch, remote+"/"+prep.def)
	if errLocal != nil && errRemote != nil {
		return "branch " + prep.branch + " is not an ancestor of " + prep.def
	}
	if out, _ := d.git.run(prep.wt, "status", "--porcelain", "--untracked-files=normal"); strings.TrimSpace(out) != "" {
		return "uncommitted changes: " + strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSpace(out), "\n", ",")), " ")
	}
	if out, _ := d.git.run(prep.repo, "stash", "list"); out != "" {
		for l := range strings.SplitSeq(out, "\n") {
			if strings.Contains(l, " on "+prep.branch+":") || strings.Contains(l, ": On "+prep.branch+":") {
				return "stash for " + prep.branch + ": " + strings.SplitN(l, ":", 2)[0]
			}
		}
	}
	return cwdInside(prep.wt)
}

// cwdInside reports the first process (including this one) whose cwd is dir or below it, or "" when none.
func cwdInside(dir string) string {
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	links, _ := filepath.Glob("/proc/[0-9]*/cwd")
	for _, l := range links {
		cwd, err := os.Readlink(l)
		if err == nil && (cwd == dir || strings.HasPrefix(cwd, dir+string(filepath.Separator))) {
			pid := strings.Split(l, "/")[2]
			// the command names a stray (a leaked headless browser, a watcher) at a glance
			comm, _ := os.ReadFile(filepath.Join("/proc", pid, "comm")) //nolint:gosec // a pid from the /proc glob above
			return "process " + pid + " (" + strings.TrimSpace(string(comm)) + ") has its cwd in it"
		}
	}
	return ""
}

// hasIgnoredFiles reports ignored files in dir, which `git worktree remove` would delete as if clean.
func hasIgnoredFiles(dir string, d landDeps) bool {
	names, _ := lsFilesOthers(dir, d, true)
	return len(names) > 0
}

func printLandBranchResult(prep landBranchPrep, res landResult, sha, logPath string, d landDeps) {
	for _, line := range res.Lines {
		fmt.Fprintln(d.info(), line)
	}
	printLandBranchLine(prep, sha, logPath, res.Route, d)
}

// recordLandBranchJSON fills --json's object for a run that fails after its gate, so the caller can find the log.
func recordLandBranchJSON(prep landBranchPrep, sha, logPath, route string, d landDeps) {
	if d.branchJSON != nil {
		*d.branchJSON = landBranchJSON{Repo: prep.repo, Branch: prep.branch, SHA: sha, Log: logPath, Route: route}
	}
}

func printLandBranchLine(prep landBranchPrep, sha, logPath, route string, d landDeps) {
	if d.branchJSON != nil {
		recordLandBranchJSON(prep, sha, logPath, route, d)
		return
	}
	fmt.Fprintf(d.stdout, "%s %s %s %s %s\n", prep.repo, prep.branch, sha, logPath, route)
}

// isLinkedWorktree is true when repo's git dir differs from the common one,
// which only a linked worktree's does.
func isLinkedWorktree(repo string, d landDeps) bool {
	out, err := d.git.run(repo, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return false
	}
	dirs := strings.Split(strings.TrimSpace(out), "\n")
	return len(dirs) == 2 && filepath.Clean(dirs[0]) != filepath.Clean(dirs[1])
}

func defaultBranchChecked(repo string, d landDeps) (string, bool) {
	if k := d.known; k != nil && k.def != "" && repo == k.repo {
		return k.def, true
	}
	ref, err := d.git.run(repo, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err == nil {
		ref = strings.TrimSpace(ref)
		if ref != "" {
			return strings.TrimPrefix(ref, "refs/remotes/origin/"), true
		}
	}
	remote := defaultRemote(repo, d)
	switch {
	case remote != "":
		if ref := gitLine(repo, d, "symbolic-ref", "--quiet", "refs/remotes/"+remote+"/HEAD"); ref != "" {
			return strings.TrimPrefix(ref, "refs/remotes/"+remote+"/"), true
		}
		out, err := d.git.run(repo, "ls-remote", "--symref", remote, "HEAD")
		if err != nil {
			// Unreachable: the checked-out branch must not stand in for a default the remote may name otherwise.
			break
		}
		if ref, _, ok := strings.Cut(out, "\tHEAD"); ok && strings.HasPrefix(ref, "ref: refs/heads/") {
			br := strings.TrimPrefix(ref, "ref: refs/heads/")
			_, _ = d.git.run(repo, "remote", "set-head", remote, br)
			return br, true
		}
		// An empty remote names no default, so the main checkout's branch is the one to publish. A remote
		// with branches but a dangling HEAD says nothing about which of them is the default.
		if heads, err := d.git.run(repo, "ls-remote", "--heads", remote); err == nil && strings.TrimSpace(heads) == "" {
			if _, br, _ := mainCheckout(repo, d); br != "" {
				return br, true
			}
		}
	case gitLine(repo, d, "remote") == "":
		if _, br, _ := mainCheckout(repo, d); br != "" {
			return br, true
		}
	}
	guesses := []string{"main", "master"}
	if br := gitLine(repo, d, "config", "--get", "init.defaultBranch"); br != "" {
		guesses = append([]string{br}, guesses...)
	}
	for _, br := range guesses {
		if _, err := d.git.run(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+br); err == nil {
			return br, true
		}
	}
	return "", false
}

// defaultRemote is the remote dir talks to when nothing names one: its branch's, else origin, else its only remote.
func defaultRemote(dir string, d landDeps) string {
	if cur, err := currentBranch(dir, d); err == nil && cur != "HEAD" {
		if r := gitLine(dir, d, "config", "--get", "branch."+cur+".remote"); r != "" && r != "." {
			return r
		}
	}
	remotes := strings.Fields(gitLine(dir, d, "remote"))
	switch {
	case slices.Contains(remotes, "origin"):
		return "origin"
	case len(remotes) == 1:
		return remotes[0]
	}
	return ""
}

// mainCheckout is the repo's first worktree: its path, the branch it is on ("" when detached) and whether it is bare.
func mainCheckout(repo string, d landDeps) (path, branch string, bare bool) {
	out, _ := d.git.run(repo, "worktree", "list", "--porcelain")
	first, _, _ := strings.Cut(out, "\n\n")
	for line := range strings.SplitSeq(first, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "branch refs/heads/"):
			branch = strings.TrimPrefix(line, "branch refs/heads/")
		case line == "bare":
			bare = true
		}
	}
	return path, branch, bare
}

func findBranchWorktree(repo, branch string, d landDeps) (string, bool) {
	out, err := d.git.run(repo, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false
	}
	want := "refs/heads/" + branch
	wt := ""
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			wt = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "branch "):
			if strings.TrimPrefix(line, "branch ") == want {
				return wt, true
			}
		}
	}
	return "", false
}

func mergeOverlapFiles(repo, branch string, d landDeps) []string {
	out, err := d.git.run(repo, "diff", "--name-only", "-z", "HEAD", branch)
	if err != nil {
		return nil
	}
	changed := map[string]bool{}
	for _, p := range gitx.SplitNUL([]byte(out)) {
		changed[p] = true
	}
	_, names := statusDirty(repo, d)
	var hit []string
	for _, path := range names {
		if changed[path] {
			hit = append(hit, path)
		}
	}
	return hit
}

func cherryUpstream(repo, def, branch string, d landDeps) bool {
	out, err := d.git.run(repo, "cherry", upstreamRemote(repo, def, d)+"/"+def, branch)
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "+") {
			return false
		}
	}
	return true
}

func failedGateNames(log string) string {
	var names []string
	for _, m := range gateFailedRE.FindAllStringSubmatch(log, -1) {
		names = append(names, strings.TrimSpace(m[1]))
	}
	if len(names) == 0 {
		return "?"
	}
	return strings.Join(names, ",")
}

func tail(s string, n int) []string {
	lines := nonEmptyLines(s)
	if len(lines) > n {
		return lines[len(lines)-n:]
	}
	return lines
}

// landKnown holds what a repo's land reads from git up front and nothing in the land changes.
type landKnown struct {
	arg, repo string
	// def and remote are empty when no default branch is found.
	def, remote string
	// push is the push remote, filled on first use.
	push string
	// err is why arg has no toplevel.
	err error
}

func resolveKnown(r string, d landDeps) *landKnown {
	repo, err := toplevel(r, d)
	k := &landKnown{arg: r, repo: repo, err: err}
	if err != nil {
		return k
	}
	d.known = nil
	if def, ok := defaultBranchChecked(repo, d); ok {
		k.def = def
		k.remote = upstreamRemote(repo, def, d)
	}
	return k
}

func toplevel(r string, d landDeps) (string, error) {
	if k := d.known; k != nil && (r == k.arg || k.err == nil && r == k.repo) {
		return k.repo, k.err
	}
	out, err := d.git.run(r, "rev-parse", "--show-toplevel")
	return strings.TrimSpace(out), err
}

func currentBranch(repo string, d landDeps) (string, error) {
	out, err := d.git.run(repo, "rev-parse", "--abbrev-ref", "HEAD")
	return strings.TrimSpace(out), err
}

// branchOrHEAD names the branch in a warning line, where a failed lookup must not hide the warning.
func branchOrHEAD(repo string, d landDeps) string {
	if cur, err := currentBranch(repo, d); err == nil {
		return cur
	}
	return "HEAD"
}

type landAB struct {
	mu sync.Mutex
	m  map[string]struct {
		ahead, behind int
		err           error
	}
}

func aheadBehind(repo string, d landDeps) (ahead, behind int, err error) {
	if d.ab != nil {
		d.ab.mu.Lock()
		if e, ok := d.ab.m[repo]; ok {
			d.ab.mu.Unlock()
			return e.ahead, e.behind, e.err
		}
		d.ab.mu.Unlock()
	}
	out, err := d.git.run(repo, "rev-list", "--left-right", "--count", "HEAD...@{u}")
	if err != nil {
		ahead, behind = 0, 0
	} else {
		ahead, behind, err = gitx.ParseAheadBehind(strings.TrimSpace(out))
	}
	if d.ab != nil {
		d.ab.mu.Lock()
		if d.ab.m == nil {
			d.ab.m = map[string]struct {
				ahead, behind int
				err           error
			}{}
		}
		d.ab.m[repo] = struct {
			ahead, behind int
			err           error
		}{ahead, behind, err}
		d.ab.mu.Unlock()
	}
	return ahead, behind, err
}

func gitLine(repo string, d landDeps, args ...string) string {
	out, _ := d.git.run(repo, args...)
	return strings.TrimSpace(out)
}

func headSHA(repo string, d landDeps) string {
	return gitLine(repo, d, "rev-parse", "HEAD")
}

func statusDirty(repo string, d landDeps) (status string, names []string) {
	st, _ := d.git.run(repo, "status", "--porcelain=v1", "-z", "-uno")
	return st, gitx.StatusPaths(st)
}

func dirtyNames(status string) string {
	return strings.Join(gitx.StatusPaths(status), ", ")
}

// dirtySkipLine is the skip line for a dirty tracked tree; the reason stays first so skipReason still reads it.
func dirtySkipLine(repo string, names []string) string {
	return repo + ": skipped (dirty tracked files: " + capNames(names) + ")"
}

// dirtyTracked lists the dirty tracked paths; a status that cannot be read counts as dirty, never clean.
func dirtyTracked(repo string, d landDeps) []string {
	st, err := d.git.run(repo, "status", "--porcelain=v1", "-z", "-uno")
	if err != nil {
		return []string{"git status failed"}
	}
	return gitx.StatusPaths(st)
}

// pushDirect pushes exactly what was verified: a rejected push reports that
// origin moved rather than rebasing onto it and pushing an unverified commit.
// done is false only when a protected branch sends the caller to the PR route.
func pushDirect(repo, pushDir, remote string, d landDeps, opts landPushOpts, res landResult) (landResult, bool) {
	pushed := opts.pushRef
	flag, refusal := pushSubmodulePin(pushDir, remote+"/"+opts.pushTo+".."+pushed, d)
	if refusal != "" {
		res.Kind = landRed
		res.Lines = []string{summaryRed(repo, refusal)}
		return res, true
	}
	out, err := pushRetryingDrop(d, pushDir, "push", flag, remote, pushed+":refs/heads/"+opts.pushTo)
	if err != nil {
		dropSettingsOnHint(d.gh, opts.slug, out)
	}
	switch {
	case err == nil || remoteHolds(pushDir, d, remote, pushed, opts.pushTo):
		res.Kind = landPushed
		res.Route = "direct"
		res.SHA = pushed
		res.Lines = []string{summaryPushed(repo, pushed)}
	case pushRetryable(out):
		msg := repo + ": error: " + remote + " moved; nothing pushed, re-run"
		if opts.afterGate {
			msg = repo + ": error: " + remote + " moved during the gate; nothing pushed, re-run"
		}
		res.Kind = landRed
		res.Moved = true
		res.Lines = []string{msg}
	case !pushRejectedProtected(out):
		res.Kind = landRed
		res.Lines = []string{summaryRed(repo, out)}
	case opts.slug == "":
		// The PR route is gh's, so on another host it could only fail later and less clearly.
		res.Kind = landRed
		res.Lines = []string{repo + ": red (" + remoteHost(gitLine(repo, d, "remote", "get-url", "--push", remote)) + " requires a pull request; land opens PRs on github.com only)"}
	default:
		return res, false
	}
	return res, true
}

// remoteHolds reports whether origin's branch already equals the pushed
// commit: a push can fail updating only the local tracking ref (a concurrent
// fetch holding its lock) after the remote moved.
func remoteHolds(dir string, d landDeps, remote, pushed, to string) bool {
	if to == "" {
		return false
	}
	want, err := d.git.run(dir, "rev-parse", pushed+"^{commit}")
	if err != nil {
		return false
	}
	out, err := d.git.run(dir, "ls-remote", remote, "refs/heads/"+to)
	f := strings.Fields(out)
	return err == nil && len(f) > 0 && f[0] == strings.TrimSpace(want)
}

// pushRemote is the remote a bare `git push` of the default branch goes to, by git's own precedence,
// so the rules, the push and the ls-remote check all talk to that one remote.
func pushRemote(repo, def string, d landDeps) string {
	k := d.known
	if k == nil || repo != k.repo || def != k.def {
		return configuredPushRemote(repo, def, d)
	}
	if k.push == "" {
		k.push = configuredPushRemote(repo, def, d)
	}
	return k.push
}

func configuredPushRemote(repo, def string, d landDeps) string {
	for _, key := range []string{"branch." + def + ".pushRemote", "remote.pushDefault"} {
		if r := gitLine(repo, d, "config", "--get", key); r != "" {
			return r
		}
	}
	return upstreamRemote(repo, def, d)
}

// upstreamRemote is the remote the default branch tracks: where ahead and behind are counted.
func upstreamRemote(repo, def string, d landDeps) string {
	if k := d.known; k != nil && repo == k.repo && def == k.def && k.remote != "" {
		return k.remote
	}
	r := gitLine(repo, d, "config", "--get", "branch."+def+".remote")
	if r == "" || r == "." {
		return "origin"
	}
	return r
}

// pushDropped is a transport that died while the pre-push hook ran: git opens the connection
// before the hook, so a hook of many minutes outlives the ssh session and the push fails after it passed.
func pushDropped(out string) bool {
	return strings.Contains(out, "unexpected disconnect") ||
		strings.Contains(out, "hung up unexpectedly") ||
		strings.Contains(out, "Broken pipe") ||
		strings.Contains(out, "Connection reset") ||
		strings.Contains(out, "Connection closed")
}

// pushRetryingDrop pushes, and once more when the connection dropped: the hook's pass is then
// stamped, so the second push connects fresh and the hook returns at once.
func pushRetryingDrop(d landDeps, dir string, args ...string) (string, error) {
	d.starting("push")
	out, err := d.git.run(dir, args...)
	if err != nil && pushDropped(out) {
		return d.git.run(dir, args...)
	}
	return out, err
}

func pushRetryable(out string) bool {
	return strings.Contains(out, "fetch first") ||
		strings.Contains(out, "non-fast-forward") ||
		strings.Contains(out, "cannot lock ref") ||
		strings.Contains(out, "stale info")
}

// pushRejectedProtected also knows Azure DevOps's branch-policy code; GitLab and Gitea say "protected branch".
func pushRejectedProtected(out string) bool {
	return strings.Contains(out, "GH013") || strings.Contains(out, "protected branch") || strings.Contains(out, "TF402455")
}

// remoteHost is the host of a remote URL, or "the remote" for a local path.
func remoteHost(url string) string {
	if host, _ := hostAndPath(url); host != "" {
		return host
	}
	return "the remote"
}

func mergeStrategy(slug string, d landDeps) string {
	if ok, err := d.gh.squashMergeAllowed(slug); err == nil && ok {
		return "--squash"
	}
	if ok, err := d.gh.mergeCommitAllowed(slug); err == nil && ok {
		return "--merge"
	}
	return "--rebase"
}

// slugFromOrigin is the owner/repo of a github.com remote; any other host (or a local path) has no
// GitHub slug, so land neither asks gh about it nor reads another host's name as a GitHub repo.
func slugFromOrigin(origin string) string {
	host, path := hostAndPath(origin)
	if !strings.EqualFold(host, "github.com") {
		return ""
	}
	return path
}

// hostAndPath splits a URL or scp-like remote into its host and path; a local path has no host.
func hostAndPath(origin string) (host, path string) {
	slug := strings.TrimSuffix(strings.TrimSpace(origin), ".git")
	if _, rest, ok := strings.Cut(slug, "://"); ok {
		// host (with any userinfo and port) up to the first slash.
		authority, p, ok := strings.Cut(rest, "/")
		if !ok {
			return "", ""
		}
		host, path = authority, p
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
		host, _, _ = strings.Cut(host, ":")
	} else if _, rest, ok := strings.Cut(slug, "@"); ok {
		// scp-like git@host:owner/repo
		if host, path, ok = strings.Cut(rest, ":"); !ok {
			return "", ""
		}
	}
	return host, path
}

func splitSlug(slug string) (owner, name string, ok bool) {
	i := strings.IndexByte(slug, '/')
	if i <= 0 || i == len(slug)-1 {
		return "", "", false
	}
	return slug[:i], slug[i+1:], true
}

func parseRuleTypes(out string) []string {
	out = strings.TrimSpace(out)
	if out == "" {
		return nil
	}
	var types []string
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			types = append(types, line)
		}
	}
	return types
}

// lookupRules reads the default branch's rule types. A failed lookup (offline, unauthenticated)
// falls back to an expired cache entry, so a PR-only repo is not pushed to directly; with none
// it returns nil and says so.
func lookupRules(slug, def string, d landDeps) []string {
	rules, err := d.gh.branchRuleTypes(slug, def)
	if err == nil {
		return rules
	}
	if stale, ok := errors.AsType[*staleRulesError](err); ok {
		fmt.Fprintf(d.stderr, "%s: warning: branch-rules lookup failed (%v); using rules cached %s ago\n", slug, stale.Err, stale.Age.Round(time.Second))
		return rules
	}
	fmt.Fprintf(d.stderr, "%s: warning: branch-rules lookup failed (%v) and none cached; pushing direct\n", slug, err)
	return nil
}

func rulesNeedPR(types []string) (needPR, mergeQueue bool) {
	for _, t := range types {
		switch t {
		case "pull_request":
			needPR = true
		case "merge_queue":
			needPR = true
			mergeQueue = true
		}
	}
	return needPR, mergeQueue
}

// prStateUnknown is PRState when the PR lookup failed: neither queued nor
// unqueued is known, so it must not read as the latter.
const prStateUnknown = "unknown"

func judgePRState(info prInfo) string {
	if info.State == "MERGED" || info.Merged {
		return "merged"
	}
	if info.HasQueue {
		return "queued"
	}
	if info.HasAutoMerge {
		return "auto-merge"
	}
	return ""
}

func parsePRQuery(out string) prInfo {
	out = strings.TrimSpace(out)
	var raw struct {
		State string `json:"state"`
		URL   string `json:"url"`
		Auto  bool   `json:"auto"`
		Queue bool   `json:"queue"`
		SHA   string `json:"sha"`
	}
	if json.Unmarshal([]byte(out), &raw) == nil && raw.State != "" {
		return prInfo{
			State:        raw.State,
			Merged:       raw.State == "MERGED",
			Closed:       raw.State == "CLOSED",
			HasAutoMerge: raw.Auto,
			HasQueue:     raw.Queue,
			MergeSHA:     raw.SHA,
			URL:          raw.URL,
		}
	}
	return prInfo{}
}

func summaryPushed(repo, sha string) string { return repo + ": pushed " + sha }

func summarySkippedAlreadyUpstream(repo string) string {
	return repo + ": skipped (already upstream)"
}

func summaryPR(repo, url, state string) string {
	if state == "" {
		return repo + ": PR " + url
	}
	return repo + ": PR " + url + " (" + state + ")"
}

func summaryRed(repo, out string) string {
	return repo + ": red (" + redDetail(out) + ")"
}

const redDetailCap = 300

var (
	ansiCSI        = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	gateFailedRE   = regexp.MustCompile(`(?m)^gate: failed: (.+?) -> (\S+)\s*$`)
	gateFailRE     = regexp.MustCompile(`(?m)^gate: FAIL\b(.*)$`)
	lefthookFailRE = regexp.MustCompile(`^✗\s+(\S+)`)
)

func redDetail(out string) string {
	// Lefthook's closing box never names the failure; the ✗ row and gate verdict do.
	out = ansiCSI.ReplaceAllString(out, "")
	if cmds, logs := gateVerdicts(out); len(cmds) > 0 {
		parts := append([]string{}, cmds...)
		for _, p := range logs {
			parts = append(parts, lastLogLines(p, 3)...)
		}
		return capJoin(parts, redDetailCap)
	}
	lines := meaningfulLines(out)
	if names := lefthookFailed(lines); len(names) > 0 {
		parts := append([]string{}, names...)
		parts = append(parts, errorishLines(lines)...)
		return capJoin(parts, redDetailCap)
	}
	if len(lines) > 5 {
		lines = lines[len(lines)-5:]
	}
	return capJoin(lines, redDetailCap)
}

func gateVerdicts(out string) (cmds, logs []string) {
	for _, m := range gateFailedRE.FindAllStringSubmatch(out, -1) {
		cmds = append(cmds, strings.TrimSpace(m[1]))
		logs = append(logs, m[2])
	}
	for _, m := range gateFailRE.FindAllStringSubmatch(out, -1) {
		rest := strings.TrimSpace(m[1])
		if rest == "" {
			continue
		}
		cmds = append(cmds, stripTrailingTiming(rest))
	}
	return cmds, logs
}

func lastLogLines(path string, n int) []string {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	// A command log can be huge; its last lines fit in a bounded tail.
	const maxTail = 64 << 10
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	off := max(0, st.Size()-maxTail)
	b := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(b, off); err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	return tail(string(b), n)
}

func meaningfulLines(out string) []string {
	var lines []string
	for _, line := range nonEmptyLines(out) {
		line = strings.TrimSpace(line)
		if line == "" || isDecorationLine(line) {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

func isDecorationLine(line string) bool {
	if strings.HasPrefix(strings.ToLower(line), "summary:") {
		return true
	}
	stripped := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || (r >= 0x2500 && r <= 0x257F) {
			return -1
		}
		return r
	}, line)
	return stripped == ""
}

func lefthookFailed(lines []string) []string {
	var names []string
	for _, line := range lines {
		m := lefthookFailRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		names = append(names, m[1])
	}
	return names
}

func errorishLines(lines []string) []string {
	var out []string
	for _, line := range lines {
		if lefthookFailRE.MatchString(line) {
			continue
		}
		if isErrorish(line) {
			out = append(out, line)
		}
	}
	return out
}

func isErrorish(line string) bool {
	if strings.Contains(line, "×") {
		return true
	}
	lower := strings.ToLower(line)
	return strings.Contains(lower, "error") || strings.Contains(lower, "fail")
}

func stripTrailingTiming(s string) string {
	before, after, ok := strings.CutLast(s, " (")
	if ok && strings.HasSuffix(after, ")") {
		return strings.TrimSpace(before)
	}
	return s
}

func capJoin(parts []string, limit int) string {
	s := strings.Join(parts, " | ")
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}

func lastNonEmptyLine(s string) string {
	lines := nonEmptyLines(s)
	if len(lines) == 0 {
		return strings.TrimSpace(s)
	}
	return lines[len(lines)-1]
}

func nonEmptyLines(s string) []string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimRight(line, "\r")
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func fastForwardDefaultAfterMerge(repo, def string, d landDeps) {
	if repo == "" || def == "" {
		return
	}
	remote := pushRemote(repo, def, d)
	if out, err := d.git.run(repo, "fetch", "-q", remote); err != nil {
		fmt.Fprintf(d.stderr, "rgit land: %s: left %s (%s)\n", repo, def, gitErrDetail(out, err))
		return
	}
	cur, err := currentBranch(repo, d)
	if err != nil {
		fmt.Fprintf(d.stderr, "rgit land: %s: left %s (cannot determine current branch)\n", repo, def)
		return
	}
	if cur != def {
		fmt.Fprintf(d.stderr, "rgit land: %s: left %s (on %s, not %s)\n", repo, def, cur, def)
		return
	}
	if len(dirtyTracked(repo, d)) > 0 {
		fmt.Fprintf(d.stderr, "rgit land: %s: left %s (dirty tracked files)\n", repo, def)
		return
	}
	if out, err := ffOnly(repo, remote, def, d); err != nil {
		fmt.Fprintf(d.stderr, "rgit land: %s: left %s (%s)\n", repo, def, gitErrDetail(out, err))
	}
}

func ffOnly(repo, remote, def string, d landDeps) (string, error) {
	return d.git.run(repo, "merge", "--ff-only", remote+"/"+def)
}

func gitErrDetail(out string, err error) string {
	if s := strings.TrimSpace(out); s != "" {
		return lastNonEmptyLine(s)
	}
	if err != nil {
		return err.Error()
	}
	return "unknown error"
}

// unpublishedPin returns "path at sha" for the first submodule pin the range
// changes that no ref of the submodule's origin (tags included) contains, or ""
// when every pin is published. git's own --recurse-submodules=check looks at
// remote-tracking branches only, so it refuses a pin that exists only on a tag.
// A submodule that is not checked out, or whose commit is absent, is skipped.
func unpublishedPin(dir, logRange string, d landDeps) string {
	base, tip, ok := strings.Cut(logRange, "..")
	if !ok || base == "" || tip == "" {
		return ""
	}
	out, err := d.git.run(dir, "diff", "--raw", "--no-renames", "--ignore-submodules=none", base, tip)
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(out, "\n") {
		meta, path, ok := strings.Cut(line, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) < 5 || f[1] != "160000" || strings.Trim(f[3], "0") == "" {
			continue
		}
		sha := f[3]
		sub := filepath.Join(dir, path)
		if _, err := d.git.run(sub, "cat-file", "-e", sha+"^{commit}"); err != nil {
			continue
		}
		remote := pinRemote(sub, d)
		_, _ = d.git.run(sub, "fetch", "--quiet", "--tags", remote)
		if !pinPublished(sub, sha, d) {
			return path + " at " + sha + " is not on any branch or tag of its remote " + remote
		}
	}
	return ""
}

// pushSubmodulePin returns the recurse flag for a push of the range: "no" once
// every changed pin is published, else a refusal naming the unpublished pin.
func pushSubmodulePin(dir, logRange string, d landDeps) (flag, refusal string) {
	if pin := unpublishedPin(dir, logRange, d); pin != "" {
		return "", "submodule " + pin + "; push the submodule first"
	}
	return "--recurse-submodules=no", ""
}

// pinRemote is the remote a submodule publishes to: its branch's, as git picks for a submodule, and
// origin when it is detached or has no other answer.
func pinRemote(sub string, d landDeps) string {
	if r := defaultRemote(sub, d); r != "" {
		return r
	}
	return "origin"
}

// pinPublished reports whether a remote branch contains sha, or sha is an
// ancestor of a tag the remote lists. Local tags are not consulted: one never
// pushed would otherwise count.
func pinPublished(sub, sha string, d landDeps) bool {
	remote := pinRemote(sub, d)
	held, err := d.git.run(sub, "for-each-ref", "--contains", sha, "--count=1", "--format=%(refname)", "refs/remotes/"+remote)
	if err == nil && strings.TrimSpace(held) != "" {
		return true
	}
	tags, err := d.git.run(sub, "ls-remote", "--tags", remote)
	if err != nil {
		return false
	}
	var oids []string
	for line := range strings.SplitSeq(tags, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			oids = append(oids, f[0])
		}
	}
	// Chunked so a remote with tens of thousands of tags stays under the argv limit.
	for chunk := range slices.Chunk(oids, 1000) {
		// sha is listed unless one of the tags reaches it; a tag never fetched is ignored, not an error.
		args := append([]string{"rev-list", "-n", "1", "--ignore-missing", sha, "--not"}, chunk...)
		if out, err := d.git.run(sub, args...); err == nil && strings.TrimSpace(out) == "" {
			return true
		}
	}
	return false
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

type landCatchUpRepo struct {
	Repo  string `json:"repo"`
	Moved bool   `json:"moved"`
	Head  string `json:"head"`
}

// landCatchUp runs only catchUpMove on each repo, then with install the moved repo's install;
// a repo that needs no catch-up reports moved=false.
func landCatchUp(ctx context.Context, repos []string, asJSON, install bool, d landDeps) exitcode.Code {
	out := make([]landCatchUpRepo, 0, len(repos))
	failed := false
	for _, r := range repos {
		repo, moved, _ := catchUpMove(ctx, r, d)
		if repo == "" {
			repo = r
		} else if moved && install && installOne(ctx, repo, d) {
			failed = true
		}
		out = append(out, landCatchUpRepo{Repo: repo, Moved: moved, Head: headSHA(repo, d)})
	}
	if asJSON {
		_ = json.NewEncoder(d.stdout).Encode(struct {
			Repos []landCatchUpRepo `json:"repos"`
		}{out})
	}
	if failed {
		return exitcode.LandInstallFailed
	}
	return exitcode.Success
}
