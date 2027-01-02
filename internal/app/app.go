// Package app is rgit's command surface: argument parsing, validation,
// and dispatch. It lives outside main so every entry point is reachable
// from a test without building and executing a binary.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
)

const usageLine = "usage: rgit [--version] [--json] [-C <path>] <diff|commit|show|blame|log|context|languages|doctor|completion|symbols|find|land|release|restore-lockfiles|setup-worktree> [flags] [target...]"

// tsOnlyNotice is what any command that runs the diff cross-check --
// currently rgit diff, rgit commit, and rgit context -- prints when no live
// language server was reached in time. docs/INSTALL.md § Verify tells the
// reader to grep a command's stderr for it, so those commands cannot answer
// "was the cross-check live?" differently -- one constant instead of one
// copy per caller that could drift apart.
const tsOnlyNotice = "rgit: [ts-only] no live language server reached in time; extents unverified"

// topLevelHelp is what `rgit --help`, `-h`, and `help` print. Kept to the
// same "--help tokens" budget as a subcommand's own help: orientation, not
// a manual -- docs/USAGE.md is that.
const topLevelHelp = usageLine + `

rgit commit with targets is "git commit --only" at symbol granularity: name a
FILE:NAME anchor (e.g. auth.go:ValidateToken) instead of a whole path, and
only that symbol's extent is committed. -i includes other staged work.

Commands:
  diff        Show what is committable: staged, unstaged, and untracked
  commit      Commit named targets (only those; -i includes other staged work)
  show        Print one symbol's own bytes, at the worktree or a revision
  blame       Blame bounded to one symbol's own extent
  log         Patch-free history of one symbol
  context     One-call repository orientation, as a record stream
  languages   List grammars compiled into this binary
  doctor      Report environment health (language servers, grammars, git)
  completion  Print a shell completion script (bash, zsh, fish, pwsh)
  symbols     List declared symbols in a worktree file
  find        Find symbols by name and print their code
  land        Gate, then push ahead commits, or open a PR when branch rules require it
  release     Bump version sites, land, tag and push the tag, install
  restore-lockfiles  Restore lockfiles changed without their manifest
  setup-worktree     Link node_modules and copy .env files into a linked worktree

Global flags:
  -C <path>    run as if rgit was started in <path> (before the command)
  --json       one JSON object on stdout (diff, commit, log, context, languages, doctor, symbols, find, land)
  --version    print the version and exit
  -h, --help   show this help and exit

Run 'rgit <command> --help' for that command's own flags -- show, blame, log,
languages, doctor, symbols, and find each have a real flag surface too, not only
diff and commit.
Full reference: docs/USAGE.md
`

// versionBuildLine names the toolchain and platform this binary was built
// for. It is the third line of --version, never the first: the first is a
// parsed contract (docs/USAGE.md), and the grammar line already occupies the
// second.
//
// Worth printing because it is free and because every one of these values can
// differ between two binaries reporting the same version -- which is exactly
// the ambiguity a bug report has to resolve, and the reporter never thinks to
// include.
func versionBuildLine() string {
	return fmt.Sprintf("built with %s, %s/%s", runtime.Version(), runtime.GOOS, runtime.GOARCH)
}

// Run dispatches one rgit invocation and returns its exit code. version is
// supplied by the caller so the build-time -ldflags value stays attached to
// package main.
func Run(ctx context.Context, version string, args []string, stdout, stderr io.Writer) exitcode.Code {
	outW, errW := &controlWriter{w: stdout}, &controlWriter{w: stderr}
	defer func() { _, _ = outW.flush(), errW.flush() }()
	stdout, stderr = outW, errW
	// --json is stripped here so it can sit before or after the command,
	// then handed to the subcommand through ctx rather than parsed again.
	args, asJSON := takeJSON(args)
	dir, args, code, ok := parseChdir(args, stderr)
	if !ok {
		return code
	}
	ctx = withJSONFlag(ctx, asJSON)

	if len(args) == 0 {
		// Bare `git` prints its own full help to stdout at exit 1 -- but
		// rgit has no useful no-op mode, and every other usage error in
		// exitcode's table (missing message, no target, a path escape, ...)
		// is already pinned to exit 129. Naming no command is the same kind
		// of usage error: there is nothing to dispatch, so it keeps rgit's
		// own uniform convention rather than adopting git's
		// top-level-dispatcher-only quirk.
		fmt.Fprintln(stderr, "rgit: no command given")
		fmt.Fprintln(stderr, usageLine)
		return exitcode.InvalidUsage
	}

	switch args[0] {
	case "--help", "-h":
		fmt.Fprint(stdout, topLevelHelp)
		return exitcode.Success
	case "help":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "help", stderr); code != exitcode.Success {
			return code
		}
		return runHelp(ctx, dir, args[1:], stdout, stderr)
	case "--version", "version":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "version", stderr); code != exitcode.Success {
			return code
		}
		// The first line stays byte-identical to what scripts and
		// cmd/rgit-install already parse (docs/USAGE.md) -- everything a
		// caller might want beyond the bare version goes on lines after it,
		// never on it. `version` is git's own command spelling of --version.
		fmt.Fprintf(stdout, "rgit %s\n", version)
		fmt.Fprintln(stdout, versionGrammarsLine())
		fmt.Fprintln(stdout, versionBuildLine())
		return exitcode.Success
	case "diff":
		return runDiff(ctx, dir, args[1:], stdout, stderr)
	case "commit":
		return runCommit(ctx, dir, args[1:], stdout, stderr)
	case "show":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "show", stderr); code != exitcode.Success {
			return code
		}
		return runShow(ctx, dir, args[1:], stdout, stderr)
	case "blame":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "blame", stderr); code != exitcode.Success {
			return code
		}
		return runBlame(ctx, dir, args[1:], stdout, stderr)
	case "log":
		return runLog(ctx, dir, args[1:], stdout, stderr)
	case "context":
		return runContext(ctx, dir, args[1:], stdout, stderr)
	case "languages":
		return runLanguages(ctx, dir, args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(ctx, dir, args[1:], stdout, stderr)
	case "completion":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "completion", stderr); code != exitcode.Success {
			return code
		}
		return runCompletion(args[1:], stdout, stderr)
	case "man":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "man", stderr); code != exitcode.Success {
			return code
		}
		return runMan(ctx, version, args[1:], stdout, stderr)
	case "symbols":
		return runSymbols(ctx, dir, args[1:], stdout, stderr)
	case "find":
		return runFind(context.WithValue(ctx, findVersionKey{}, version), dir, args[1:], stdout, stderr)
	case "land":
		return runLand(ctx, dir, args[1:], stdout, stderr)
	case "release":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "release", stderr); code != exitcode.Success {
			return code
		}
		return runRelease(ctx, dir, args[1:], stdout, stderr)
	case "restore-lockfiles":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "restore-lockfiles", stderr); code != exitcode.Success {
			return code
		}
		return runRestoreLockfiles(ctx, dir, args[1:], stdout, stderr)
	case "setup-worktree":
		if code := refuseUnsupportedJSON(asJSON || hasJSONFlag(args[1:]), "setup-worktree", stderr); code != exitcode.Success {
			return code
		}
		return runSetupWorktree(ctx, dir, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "rgit: unknown command %q\n", args[0])
		if hint := unknownCommandHint(args[0]); hint != "" {
			fmt.Fprintln(stderr, hint)
		}
		fmt.Fprintln(stderr, usageLine)
		return exitcode.InvalidUsage
	}
}

// runHelp is `rgit help` and `rgit help <command>`. Bare help, and help
// with an extra --help/-h, stay the top-level listing. A known command
// name reprints that command's --help text without opening a repository.
func runHelp(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, topLevelHelp)
		return exitcode.Success
	}
	cmd := args[0]
	helpArgs := []string{"--help"}
	switch cmd {
	case "diff":
		return runDiff(ctx, dir, helpArgs, stdout, stderr)
	case "commit":
		return runCommit(ctx, dir, helpArgs, stdout, stderr)
	case "show":
		return runShow(ctx, dir, helpArgs, stdout, stderr)
	case "blame":
		return runBlame(ctx, dir, helpArgs, stdout, stderr)
	case "log":
		return runLog(ctx, dir, helpArgs, stdout, stderr)
	case "context":
		return runContext(ctx, dir, helpArgs, stdout, stderr)
	case "languages":
		return runLanguages(ctx, dir, helpArgs, stdout, stderr)
	case "doctor":
		return runDoctor(ctx, dir, helpArgs, stdout, stderr)
	case "completion":
		return runCompletion(helpArgs, stdout, stderr)
	case "symbols":
		return runSymbols(ctx, dir, helpArgs, stdout, stderr)
	case "find":
		return runFind(ctx, dir, helpArgs, stdout, stderr)
	case "land":
		return runLand(ctx, dir, helpArgs, stdout, stderr)
	case "release":
		return runRelease(ctx, dir, helpArgs, stdout, stderr)
	case "restore-lockfiles":
		return runRestoreLockfiles(ctx, dir, helpArgs, stdout, stderr)
	case "setup-worktree":
		return runSetupWorktree(ctx, dir, helpArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "rgit: unknown command %q\n", cmd)
		fmt.Fprintln(stderr, usageLine)
		return exitcode.InvalidUsage
	}
}

// parseChdir consumes the leading `-C <path>` options and returns the
// directory every repository-opening subcommand should resolve from, plus
// the remaining arguments. dir is "" when none was given, meaning "the
// process working directory" -- openRepo's own default, so an invocation
// without -C reaches git through exactly the path it always did.
//
// This is git's own option, matched rather than reinvented (AGENTS.md's one
// invariant), down to each observable: -C is accepted only *before* the
// command, since `git commit -C <commit>` already means "reuse that
// commit's message" and the two spellings must not collide; options
// accumulate, each read relative to the last (`-C a -C b` is `-C a/b`) with
// an absolute path resetting; and `-C ""` is a documented no-op rather than
// an error or a jump to the root.
//
// Where it diverges is the *message* on two refusals, never the exit code.
// git rejects the glued `-C<path>` as an unknown option, which rgit does
// too -- but it names the fix, because -C exists here for the caller
// writing git-shaped commands from memory, and "unknown command" would send
// them looking for a missing subcommand instead of a missing space.
//
// ok is false when the caller must return code immediately; the refusal has
// already been written to stderr.
func parseChdir(args []string, stderr io.Writer) (dir string, rest []string, code exitcode.Code, ok bool) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-C") {
		if args[0] != "-C" {
			fmt.Fprintf(stderr, "rgit: -C takes its directory as a separate argument (-C <path>), not %q\n", args[0])
			fmt.Fprintln(stderr, usageLine)
			return "", nil, exitcode.InvalidUsage, false
		}
		if len(args) < 2 {
			fmt.Fprintln(stderr, "rgit: no directory given for '-C' option")
			fmt.Fprintln(stderr, usageLine)
			return "", nil, exitcode.InvalidUsage, false
		}
		switch next := args[1]; next {
		case "":
		default:
			dir = underDir(dir, next)
		}
		args = args[2:]
	}
	if dir == "" {
		return "", args, exitcode.Success, true
	}

	// Validated here, before dispatch, rather than left to the first git
	// call: git chdirs up front and dies whatever command followed, so a
	// broken -C must not be silent on `doctor`, `languages`, `completion`
	// or `--version` merely because those never open a repository. The
	// exit code is git's own for a chdir it cannot perform (128), not the
	// 129 a malformed option gets.
	info, err := os.Stat(dir) //nolint:gosec // dir is the -C argument; Stat only checks it is a directory
	if err != nil {
		// The errno alone, matching git's own "cannot change to '<path>':
		// No such file or directory". os.Stat's wrapper would repeat the
		// path back and name a syscall the caller never asked for.
		if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
			err = pathErr.Err
		}
		fmt.Fprintf(stderr, "rgit: cannot change to %q: %v\n", dir, err)
		return "", nil, exitcode.GitFailure, false
	}
	if !info.IsDir() {
		fmt.Fprintf(stderr, "rgit: cannot change to %q: not a directory\n", dir)
		return "", nil, exitcode.GitFailure, false
	}
	return dir, args, exitcode.Success, true
}

// gitVerbRemedy maps git verbs rgit has a counterpart for to that counterpart.
var gitVerbRemedy = map[string]string{
	"push":   "rgit land",
	"status": "rgit context",
	"add":    "rgit commit --stage-only",
}

// gitVerbs are git commands rgit does not wrap at all.
var gitVerbs = map[string]bool{
	"checkout": true, "switch": true, "branch": true, "merge": true, "rebase": true,
	"pull": true, "fetch": true, "clone": true, "init": true, "reset": true,
	"stash": true, "tag": true, "remote": true, "restore": true, "rm": true,
	"mv": true, "cherry-pick": true, "revert": true, "config": true, "clean": true,
}

// unknownCommandHint names the nearest rgit command by edit distance, or
// points a git verb at its rgit counterpart or at plain git.
func unknownCommandHint(cmd string) string {
	if r, ok := gitVerbRemedy[cmd]; ok {
		return "rgit does not wrap git " + cmd + "; use " + r
	}
	if gitVerbs[cmd] {
		return "rgit does not wrap git " + cmd + "; run git " + cmd
	}
	best, bestD := "", 3
	for c := range strings.FieldsSeq(rgitSubcommands) {
		if strings.HasPrefix(c, "-") {
			continue
		}
		if d := editDistance(cmd, c); d < bestD {
			best, bestD = c, d
		}
	}
	if best != "" {
		return "did you mean: " + best + "?"
	}
	return ""
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev = cur
	}
	return prev[len(b)]
}
