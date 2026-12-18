package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/cli"
	diffpkg "github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/synth"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// splitAnchor splits a FILE:NAME anchor the way cli.ClassifyArgs's rule 5
// does: walk every colon from the last leftward and keep the first left
// side paths reports as existing. A name may itself contain a colon
// ("s.css:a:hover"), and stopping at the last one would name a path that
// exists nowhere. When no left side exists, the last colon is the split,
// so a not-yet-tracked file still parses. ok is false when the value has
// no colon, nothing before it, or nothing after it -- none of which names
// a symbol. Both subcommands share this so a value one accepts is never
// one another silently drops. paths nil skips the existence walk.
func splitAnchor(ctx context.Context, s string, paths *cli.GitPathChecker) (file, name string, ok bool, err error) {
	if paths != nil {
		for idx := strings.LastIndexByte(s, ':'); idx > 0; idx = strings.LastIndexByte(s[:idx], ':') {
			if idx >= len(s)-1 {
				continue
			}
			file, name = s[:idx], s[idx+1:]
			exists, ferr := paths.ExistsInWorktreeOrHEAD(ctx, file)
			if ferr != nil {
				return "", "", false, ferr
			}
			if exists {
				return file, name, true, nil
			}
		}
	}
	idx := strings.LastIndexByte(s, ':')
	if idx <= 0 || idx == len(s)-1 {
		return "", "", false, nil
	}
	return s[:idx], s[idx+1:], true, nil
}

// checkPathEscape refuses a pathspec or anchor file whose path climbs
// above root via "..". A leading-colon pathspec is magic passed through
// verbatim (docs/USAGE.md § Argument shape), not a literal path, so it is
// exempt -- there is nothing here to resolve against root at all.
//
// This is the one piece of path safety rgit owns rather than delegating,
// so every command that resolves a caller-supplied path applies it --
// diff and commit directly, blame and log via resolveAnchorExtent's own
// call to repoPath below: docs/USAGE.md's exit table lists a path escape
// as 129 without qualifying it to any one command.
func checkPathEscape(root, path string) error {
	if strings.HasPrefix(path, ":") {
		return nil
	}
	rel, err := filepath.Rel(root, filepath.Join(root, path))
	if err != nil || cli.EscapesRoot(rel) {
		return &pathEscapeError{path: path}
	}
	return nil
}

type pathEscapeError struct{ path string }

func (e *pathEscapeError) Error() string {
	return fmt.Sprintf("path %q escapes the repository root", e.path)
}

// relToRoot maps an absolute path onto root and refuses a result that
// climbs above it. Rel failure is the raw error (GitFailure at the
// caller); an escape is *pathEscapeError (InvalidUsage). Absolute
// arguments cannot go through repoPath: PrefixPath has no notion of
// them, so Rel would be dropped and `rgit symbols /abs/file.go` from a
// subdirectory would fail.
func relToRoot(root, abs string) (string, error) {
	resolvedAbs, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedAbs)
	if err != nil {
		return "", err
	}
	if cli.EscapesRoot(rel) {
		return "", &pathEscapeError{path: rel}
	}
	return rel, nil
}

// repoPath resolves one caller-supplied path to its root-relative form and
// refuses it if it climbs above root. Every pathspec and every anchor file
// diff, commit, blame, and log resolve goes through here, so the one piece
// of path safety rgit owns rather than delegating to git cannot end up
// applied on one command and skipped on another.
func repoPath(root, prefix, path string) (string, error) {
	p, err := cli.RootRelative(root, prefix, path)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(path) {
		return p, nil
	}
	if err := checkPathEscape(root, p); err != nil {
		return "", err
	}
	return p, nil
}

// ignoreCaseOrFail reads core.ignorecase, printing the shared refusal and
// returning GitFailure when git cannot answer.
// classifyExit maps argument classification and --sym splitting failures:
// usage (unclassifiable token, diff usage, malformed --sym, path escape) is
// 129; a git or filesystem lookup that blew up mid-classify is 128.
func classifyExit(err error) exitcode.Code {
	if _, ok := errors.AsType[*cli.UnresolvedArgError](err); ok {
		return exitcode.InvalidUsage
	}
	if _, ok := errors.AsType[*diffpkg.UsageError](err); ok {
		return exitcode.InvalidUsage
	}
	if _, ok := errors.AsType[*gitx.GitError](err); ok {
		return exitcode.GitFailure
	}
	if _, ok := errors.AsType[*gitx.ExecError](err); ok {
		return exitcode.GitFailure
	}
	if _, ok := errors.AsType[*os.PathError](err); ok {
		return exitcode.GitFailure
	}
	return exitcode.InvalidUsage
}

func printClassifyError(stderr io.Writer, err error) exitcode.Code {
	fmt.Fprintf(stderr, "rgit: %v\n", err)
	return classifyExit(err)
}

func ignoreCaseOrFail(ctx context.Context, repo *gitx.Repo, stderr io.Writer) (bool, exitcode.Code) {
	ignoreCase, err := repo.IgnoreCase(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: cannot read core.ignorecase: %v\n", err)
		return false, exitcode.GitFailure
	}
	return ignoreCase, exitcode.Success
}

// parseCountFlag parses the non-negative count after a value flag, printing
// the refusal with help on a missing or invalid value.
func parseCountFlag(args []string, i int, cmd, name, help string, stderr io.Writer) (n int, next bool, code exitcode.Code, ok bool) {
	value, next, ok := flagValue(args, i, name)
	if !ok {
		fmt.Fprintf(stderr, "rgit: %s requires a count\n", name)
		printUsage(stderr, help)
		return 0, false, exitcode.InvalidUsage, false
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		fmt.Fprintf(stderr, "rgit: %s: invalid value %q for %s\n", cmd, value, name)
		printUsage(stderr, help)
		return 0, false, exitcode.InvalidUsage, false
	}
	return n, next, exitcode.Success, true
}

func refuseSpecialForRead(ctx context.Context, repo *gitx.Repo, root, path, sourceRev string, stderr io.Writer) exitcode.Code {
	return refuseSpecialForReadWith(ctx, repo, root, path, sourceRev, nil, stderr)
}

// refuseSpecialForReadWith classifies a worktree path through classifier when
// one is given, sparing its per-path git spawns.
func refuseSpecialForReadWith(ctx context.Context, repo *gitx.Repo, root, path, sourceRev string, classifier *synth.PathClassifier, stderr io.Writer) exitcode.Code {
	var (
		kind interface{ Refusal(string) error }
		err  error
	)
	switch {
	case sourceRev == "" && classifier != nil:
		kind, err = classifier.Classify(ctx, path)
	case sourceRev != "":
		kind, err = synth.ClassifyAt(ctx, repo, root, path, synth.OriginRevision, sourceRev)
	default:
		kind, err = synth.ClassifyPath(ctx, repo, root, path)
	}
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return exitcode.GitFailure
	}
	rerr := kind.Refusal(path)
	if rerr == nil {
		return exitcode.Success
	}
	fmt.Fprintf(stderr, "rgit: %v\n", rerr)
	if perr, ok := errors.AsType[*synth.PathError](rerr); ok {
		return perr.Code
	}
	return exitcode.SpecialPathRefused
}

// readWorktreeOrHEAD reads path from the worktree, falling back to HEAD's blob
// when the worktree file is gone. exists is false when neither holds it.
func readWorktreeOrHEAD(ctx context.Context, repo *gitx.Repo, root, path string) (src []byte, fromHEAD, exists bool, err error) {
	src, err = util.ReadFileInRoot(root, path)
	if err == nil {
		return src, false, true, nil
	}
	if !os.IsNotExist(err) {
		return nil, false, false, err
	}
	src, exists, err = repo.CatFile(ctx, "HEAD", path)
	if err != nil || !exists {
		return nil, false, false, err
	}
	return src, true, true, nil
}

// newTargetFlagSet builds the flag set both subcommands start from: git's
// own interspersed parsing (git accepts flags after positionals, and stdlib
// flag does not), errors reported by us rather than by pflag's usage
// printer, and the --sym/--file pair, which names targets identically on
// each command. Callers add their own flags to the returned set.
func newTargetFlagSet(name string, syms, files *[]string) *pflag.FlagSet {
	fs := pflag.NewFlagSet(name, pflag.ContinueOnError)
	fs.SetInterspersed(true)
	fs.SetOutput(io.Discard)
	fs.StringArrayVar(syms, "sym", nil, "explicit FILE:NAME anchor (repeatable)")
	fs.StringArrayVar(files, "file", nil, "explicit pathspec (repeatable)")
	return fs
}

// invocationPath resolves a user-named path the way git does: relative to the
// directory rgit was invoked from (the -C directory, or "" for the process's),
// not to the repository root git itself runs from.
func invocationPath(dir, path string) (string, error) {
	if dir == "" && !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir = cwd
	}
	return underDir(dir, path), nil
}

// underDir joins p onto dir when p is relative, and leaves an absolute p
// unchanged — the same `-C dir` accumulation git uses for a later path.
func underDir(dir, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// readPathspecFile reads git's pathspec-file format. Each non-empty line (or
// NUL-delimited record) is returned as one target; records are appended to the
// command's positionals and are never parsed as flags.
// A relative path is read from dir, the -C directory ("" is the process's).
func readPathspecFile(dir, path string, nul bool) ([]string, error) {
	var (
		data []byte
		err  error
	)
	if path == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		var resolved string
		if resolved, err = invocationPath(dir, path); err == nil {
			data, err = os.ReadFile(filepath.Clean(resolved)) //nolint:gosec,nolintlint // the caller's own --pathspec-from-file, resolved under -C like git; G703 fires only on some runs
		}
	}
	if err != nil {
		return nil, err
	}

	separator := "\n"
	if nul {
		separator = "\x00"
	}
	targets := make([]string, 0)
	for target := range strings.SplitSeq(string(data), separator) {
		if separator == "\n" {
			// A list written on Windows ends every record with "\r\n". git's
			// own pathspec file reader drops the CR, and a target keeping it
			// names a path no filesystem has: here it reached classification
			// as "a.go\r" and was refused outright.
			target = strings.TrimSuffix(target, "\r")
		}
		if target != "" {
			if !nul && strings.HasPrefix(target, `"`) {
				target = diffpkg.UnquotePath(target)
			}
			targets = append(targets, target)
		}
	}
	return targets, nil
}

// parseFlagsOrHelp runs fs.Parse for both subcommands, reporting a parse
// failure as docs/USAGE.md's exit 129 with the same message shape on
// either, and handling -h/--help. pflag's ContinueOnError returns
// pflag.ErrHelp from Parse rather than printing anything itself -- the
// FlagSet's own output is discarded (see newTargetFlagSet) precisely so
// nothing is written by accident -- so this is the one place that turns
// ErrHelp into the caller-supplied help text on stdout at exit 0, instead
// of the exit-129 usage error every other Parse failure gets.
//
// done is true whenever the caller must return code immediately: on any
// Parse failure, ErrHelp included. A successful help print is also a stop
// -- it must not fall through into validation that assumes flags were
// meant to be acted on (e.g. reporting a missing commit message after just
// printing how to supply one).
func parseFlagsOrHelp(fs *pflag.FlagSet, args []string, stdout, stderr io.Writer, help string) (code exitcode.Code, done bool) {
	err := fs.Parse(args)
	if err == nil {
		return exitcode.Success, false
	}
	if errors.Is(err, pflag.ErrHelp) {
		fmt.Fprint(stdout, help)
		return exitcode.Success, true
	}
	fmt.Fprintf(stderr, "rgit: %s: %v\n", fs.Name(), err)
	if strings.HasPrefix(err.Error(), "unknown shorthand flag: 'C' in ") {
		fmt.Fprintln(stderr, dashCHint)
	}
	printUsage(stderr, help)
	return exitcode.InvalidUsage, true
}

const dashCHint = "rgit: -C goes before the command: rgit -C <path> <command> ..."

// pathAnchorContradiction implements docs/USAGE.md's "--sym and --file on
// the same path → exit 5": naming a path both ways is a contradiction the
// caller must resolve, not a case rgit could silently pick a side on.
//
// It runs on the merged, prefix-resolved targets rather than on the flag
// values alone, so the positional form is held to the identical rule. The
// two spellings have to agree: a whole-path target stages every byte of the
// file, while an anchor target stages a blob synthesized from HEAD plus one
// extent, and the synthesized blob is written to the index second. Letting
// both through means the anchor silently discards the rest of the file's
// worktree changes -- the caller asked for the whole path and would get one
// symbol, with nothing on stderr to say so.
//
// Each pathspec is expanded through git rather than compared as a string,
// because `git add` matches more than an exact name: "src" stages every file
// under it, and a glob or a leading-colon magic form stages whatever it
// selects. Comparing the literal pathspec left all of those contradictions
// undetected.
func pathAnchorContradiction(ctx context.Context, repo *gitx.Repo, paths, anchorFiles []string, stderr io.Writer) exitcode.Code {
	// No pathspec at all would make ls-files list the whole tree.
	if len(anchorFiles) == 0 || len(paths) == 0 {
		return exitcode.Success
	}
	pathSet, err := pathspecMatches(ctx, repo, paths)
	if err != nil {
		// The expansion is a check on arguments rgit already accepted,
		// so failing it is fatal rather than a silent pass: an
		// unevaluable pathspec is exactly one whose overlap cannot be
		// ruled out.
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return exitcode.GitFailure
	}
	for _, file := range anchorFiles {
		if pathSet[file] {
			fmt.Fprintf(stderr, "rgit: %q is named both as a path and as a symbol anchor\n", file)
			return exitcode.ContradictoryAnchors
		}
	}
	return exitcode.Success
}

// pathspecMatches returns every file the pathspecs stage -- tracked, ignored-
// but-tracked, and untracked-but-addable. `git add` is the authority on
// what a pathspec matches, so this asks git for the identical set with
// ls-files' --cached/--others pair rather than reimplementing pathspec
// matching here. A pathspec naming nothing contributes nothing; `git add`
// reports that itself. The set is only tested for membership, so all the
// pathspecs go to one call.
func pathspecMatches(ctx context.Context, repo *gitx.Repo, pathspecs []string) (map[string]bool, error) {
	args := []string{"--cached", "--others", "--exclude-standard", "--"}
	for _, spec := range pathspecs {
		args = append(args, repo.LiteralPathspec(ctx, spec))
	}
	matches, err := repo.LsFilesTracked(ctx, args...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(matches))
	for _, path := range matches {
		out[path] = true
	}
	return out, nil
}

// conventionalShapeRe and hasConventionalShape below are commit.go's own
// helpers, not shared with diff -- there is no commit message to check on
// a read-only command. Kept in this file only because commit.go was
// already large; unlike everything else here, a rename or move to
// commit.go would not change what calls what.
//
// conventionalShapeRe is a loose match for "type(scope): subject" and
// "type(scope)!: subject" — just enough to decide whether the warning in
// docs/USAGE.md ("A missing conventional-commit shape ... warns on
// stderr; the commit proceeds") should fire. It is advisory only.
var conventionalShapeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*(\([^()]+\))?!?: .+`)

func hasConventionalShape(messages []string) bool {
	if len(messages) == 0 {
		// -F was used (the message lives in a file the execution step
		// reads, not something this parse-only phase inspects), or
		// --amend/--fixup/--squash is generating its own message ("reuse
		// HEAD's" via --no-edit, or "fixup!"/"squash! <subject>") --
		// either way there is no in-process string here to judge, so none
		// of these warn.
		return true
	}
	return conventionalShapeRe.MatchString(messages[0])
}

// restoreDoubleDash reconstructs the "--" separator pflag consumes
// during Parse. fs.Args() alone loses the fact that "--" was ever
// present, but cli.ClassifyArgs's rule 1 ("everything after -- is a
// pathspec, always") needs to see it to force those positionals rather
// than running them through the other five rules.
func restoreDoubleDash(fs *pflag.FlagSet) []string {
	args := fs.Args()
	dashAt := fs.ArgsLenAtDash()
	if dashAt < 0 {
		return args
	}
	withDash := make([]string, 0, len(args)+1)
	withDash = append(withDash, args[:dashAt]...)
	withDash = append(withDash, "--")
	withDash = append(withDash, args[dashAt:]...)
	return withDash
}

// openRepo resolves dir's git toplevel and returns a Repo rooted there.
// Every subcommand needs this before classification, since rules 3-5 all
// query git or the filesystem.
//
// dir is the global -C option's directory (app.go's parseChdir), or "" for
// the process working directory -- the only two things "where was rgit
// started" can mean, resolved here rather than at each of the five call
// sites, so no subcommand can end up reading one of them and its neighbour
// the other.
func openRepo(ctx context.Context, dir string, stderr io.Writer) (root, prefix string, repo *gitx.Repo, code exitcode.Code) {
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return "", "", nil, exitcode.GitFailure
		}
		dir = cwd
	}

	probe := gitx.New(dir)
	top, pfx, err := probe.RootAndPrefix(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return "", "", nil, exitcode.GitFailure
	}

	return top, pfx, probe.Reroot(top), exitcode.Success
}

// openedRepo is a repository openRepo already resolved, with the path checker
// that remembers what it asked git, handed from log's anchor selection to its
// anchor resolution so neither is repeated.
type openedRepo struct {
	root, prefix string
	repo         *gitx.Repo
	checker      *cli.GitPathChecker

	// files, when set, keeps each file's vetted source and its parse across
	// the anchors of one command; whoever set it calls closeFiles.
	files map[string]*anchorFile
}

// anchorFile is one file resolveAnchorExtent already cleared as readable,
// fetched and parsed.
type anchorFile struct {
	src    []byte
	parsed *resolve.File
}

func (o *openedRepo) closeFiles() {
	if o == nil {
		return
	}
	for _, f := range o.files {
		f.parsed.Close()
	}
}

// openAnchorRepo opens the repository an anchor command resolves against,
// hinting the -C spelling for positional when there is none.
func openAnchorRepo(ctx context.Context, dir string, stderr io.Writer, cmdName, positional string) (*openedRepo, exitcode.Code) {
	root, prefix, repo, code := openRepo(ctx, dir, stderr)
	if code != exitcode.Success {
		hintRepoForTargets(ctx, stderr, cmdName, dir, []string{positional})
		return nil, code
	}
	return &openedRepo{root: root, prefix: prefix, repo: repo, checker: &cli.GitPathChecker{Root: root, Prefix: prefix, Repo: repo}}, exitcode.Success
}

// hintRepoForTargets follows a failed openRepo when rgit ran outside any
// repository: if every target path lies in one repository, it prints the -C
// spelling with repo-relative targets, the form the caller meant.
func hintRepoForTargets(ctx context.Context, stderr io.Writer, cmdName, dir string, targets []string) {
	if dir != "" {
		return
	}
	var top string
	rels := make([]string, 0, len(targets))
	for _, t := range targets {
		if t == "--" {
			continue
		}
		path, suffix := t, ""
		if i := strings.LastIndexByte(t, ':'); i > 0 {
			if _, err := os.Lstat(t); err != nil { //nolint:gosec,nolintlint // t is a target the user named; gosec's G703 taint pass flags it only on some runs
				path, suffix = t[:i], t[i:]
			}
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return
		}
		probe, base := abs, ""
		if info, err := os.Stat(abs); err != nil || !info.IsDir() { //nolint:gosec,nolintlint // abs is a target the user named; gosec's G703 taint pass flags it only on some runs
			probe, base = filepath.Dir(abs), filepath.Base(abs)
		}
		root, prefix, err := gitx.New(probe).RootAndPrefix(ctx)
		if err != nil || (top != "" && root != top) {
			return
		}
		top = root
		rel := filepath.Join(prefix, base)
		if rel == "" {
			rel = "."
		}
		rels = append(rels, shellWord(rel+suffix))
	}
	if top == "" {
		return
	}
	fmt.Fprintf(stderr, "run: rgit -C %s %s … %s\n", shellWord(top), cmdName, strings.Join(rels, " "))
}

// shellWord single-quotes s when a shell would otherwise split or expand it.
func shellWord(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"$`\\*?[]{}()<>|&;!#~") {
		return s
	}
	return gitx.ShellQuote(s)
}

// anchorSourceFunc fetches the blob resolveAnchorExtent resolves an
// anchor's extent against. blame's reads the worktree copy at root/file;
// log's reads HEAD's own blob via git cat-file -- the one place the two
// commands genuinely differ (docs/USAGE.md: blame resolves the worktree,
// log resolves HEAD). ok is false when there is nothing to resolve against
// (a deleted worktree file, a file with no HEAD history); notFoundDetail is
// then the parenthetical resolveAnchorExtent appends to the AnchorUnresolvable
// message blame.go supplies for a missing worktree copy, or "has no HEAD
// history" when HEAD has no blob.
type anchorSourceFunc func(ctx context.Context, repo *gitx.Repo, root, file string) (src []byte, notFoundDetail string, ok bool, err error)

// resolveAnchorExtent is the wiring blame.go and log.go otherwise duplicate
// in full: open the repo, classify positional through the six-rule table,
// require it land on a FILE:SYMBOL anchor (cli.KindAnchor), resolve the
// file's language from the same bytes fetchSource returns, and resolve the
// anchor's extent against it. Shebang sniffing therefore follows the
// command's selected side (worktree, HEAD, or --source) rather than
// always peeking the worktree and then HEAD.
//
// cmdName and help supply each command's own "<cmdName> requires a
// FILE:SYMBOL anchor[, not a plain path]" wording and usage text -- kept
// distinct per caller on purpose; homogenising user-facing strings across
// commands is a separate call this helper does not make.
//
// On success code is exitcode.Success and repo, file, src, res are all
// populated; otherwise every refusal has already been written to stderr
// and the caller must return code immediately.
func resolveAnchorExtent(ctx context.Context, dir string, stderr io.Writer, opened *openedRepo, positional, sourceRev, cmdName, help string, fetchSource anchorSourceFunc) (repo *gitx.Repo, file string, src []byte, res *resolve.Resolution, anchorName string, code exitcode.Code) {
	if opened == nil {
		opened, code = openAnchorRepo(ctx, dir, stderr, cmdName, positional)
		if code != exitcode.Success {
			return nil, "", nil, nil, "", code
		}
	}
	root, prefix, repo := opened.root, opened.prefix, opened.repo
	positional, forced := strings.CutPrefix(positional, forcedAnchorPrefix)

	// sourceRev is verified here, before classification consults it: rule 4
	// asks git whether the FILE half exists at that revision, and a revision
	// git cannot resolve would otherwise read as "no such path" -- exit 3 or
	// 129 -- instead of docs/CODES.md's 128 for an unknown --source.
	if sourceRev != "" && sourceRev != "HEAD" {
		if _, ok, err := repo.RevParseVerify(ctx, sourceRev); err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return nil, "", nil, nil, "", exitcode.GitFailure
		} else if !ok {
			fmt.Fprintf(stderr, "rgit: not a valid revision: %s\n", sourceRev)
			return nil, "", nil, nil, "", exitcode.GitFailure
		}
	}

	// Reused rather than hand-parsed: the six-rule precedence table
	// (internal/cli) is what already decides pathspec vs. anchor for
	// commit and diff, and a bare pathspec here (an existing path with no
	// name after it) must be refused the same way rather than silently
	// misread as an anchor with an empty name.
	checker := opened.checker
	checker.ExtraRevs = []string{sourceRev}
	var classified []cli.Classification
	var err error
	if forced {
		symFile, symName, ok, serr := splitAnchor(ctx, positional, checker)
		if serr != nil || !ok {
			fmt.Fprintf(stderr, "rgit: %s: --sym %q is not a FILE:NAME anchor\n", cmdName, positional)
			printUsage(stderr, help)
			return nil, "", nil, nil, "", exitcode.InvalidUsage
		}
		classified = []cli.Classification{{Kind: cli.KindAnchor, Anchor: cli.Anchor{File: symFile, Name: symName}}}
	} else {
		classified, err = cli.ClassifyArgs(ctx, []string{positional}, false, checker, cli.GitRevisionResolver{Repo: repo})
	}
	if err != nil {
		code = printClassifyError(stderr, err)
		if _, ok := errors.AsType[*cli.UnresolvedArgError](err); ok && looksLikeRevision(ctx, repo, positional) {
			fmt.Fprintf(stderr, "rgit: %s: a revision is not an anchor prefix; use --source REV FILE:SYMBOL\n", cmdName)
		}
		return nil, "", nil, nil, "", code
	}
	if len(classified) == 0 {
		// A bare "--" is consumed whole by rule 1 (everything after "--" is
		// a pathspec, always) and classifies to nothing -- the same refusal
		// as no positional at all, not a classified[0] panic.
		fmt.Fprintf(stderr, "rgit: %s requires a FILE:SYMBOL anchor; -- makes what follows a pathspec, drop the --\n", cmdName)
		printUsage(stderr, help)
		return nil, "", nil, nil, "", exitcode.InvalidUsage
	}
	c := classified[0]
	if c.Kind != cli.KindAnchor {
		fmt.Fprintf(stderr, "rgit: %s requires a FILE:SYMBOL anchor, not a plain path\n", cmdName)
		printUsage(stderr, help)
		return nil, "", nil, nil, "", exitcode.InvalidUsage
	}

	file, err = repoPath(root, prefix, c.Anchor.File)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return nil, "", nil, nil, "", exitcode.InvalidUsage
	}

	known := opened.files[file]
	if known == nil {
		known, code = loadAnchorFile(ctx, repo, root, file, c.Anchor.Name, sourceRev, fetchSource, stderr)
		if code != exitcode.Success {
			return nil, "", nil, nil, "", code
		}
		if opened.files != nil {
			opened.files[file] = known
		} else {
			defer known.parsed.Close()
		}
	}

	res, err = known.parsed.Resolve(c.Anchor.Name)
	if err != nil {
		return nil, "", nil, nil, "", printResolveError(stderr, file, err)
	}

	return repo, file, known.src, res, c.Anchor.Name, exitcode.Success
}

func printResolveError(stderr io.Writer, file string, err error) exitcode.Code {
	if rerr, ok := resolve.AsResolveError(err); ok {
		if rerr.Path == "" {
			rerr.Path = file
		}
		fmt.Fprintf(stderr, "rgit: %s\n", rerr.Error())
		return rerr.Code
	}
	fmt.Fprintf(stderr, "rgit: %v\n", err)
	return exitcode.GitFailure
}

// loadAnchorFile is resolveAnchorExtent's per-file half: refuse a special
// path, fetch the selected side's bytes, pick the language from them and
// parse. anchor only words the refusals.
func loadAnchorFile(ctx context.Context, repo *gitx.Repo, root, file, anchor, sourceRev string, fetchSource anchorSourceFunc, stderr io.Writer) (*anchorFile, exitcode.Code) {
	if code := refuseSpecialForRead(ctx, repo, root, file, sourceRev, stderr); code != exitcode.Success {
		return nil, code
	}

	ignoreCase, ignoreCaseCode := ignoreCaseOrFail(ctx, repo, stderr)
	if ignoreCaseCode != exitcode.Success {
		return nil, ignoreCaseCode
	}

	src, notFoundDetail, ok, err := fetchSource(ctx, repo, root, file)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return nil, exitcode.GitFailure
	}
	if !ok {
		if code := refuseUnsupportedLanguage(ctx, repo, root, file, anchor, ignoreCase, stderr); code != exitcode.Success {
			return nil, code
		}
		rerr := &resolve.ResolveError{Code: exitcode.AnchorUnresolvable, Anchor: anchor, Path: file}
		fmt.Fprintf(stderr, "rgit: %s (%q %s)\n", rerr.Error(), file, notFoundDetail)
		return nil, rerr.Code
	}

	lang, ok, _, err := resolve.LanguageForPathFolding(root, file, ignoreCase, func() ([]byte, bool, error) {
		sample := src
		if len(sample) > resolve.ShebangPeekBytes {
			sample = sample[:resolve.ShebangPeekBytes]
		}
		return sample, true, nil
	})
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return nil, exitcode.GitFailure
	}
	if !ok {
		rerr := &resolve.ResolveError{Code: exitcode.UnsupportedLanguage, Anchor: anchor, Path: file}
		fmt.Fprintf(stderr, "rgit: %s\n", rerr.Error()+unsupportedLanguageHint(filepath.Ext(file), ignoreCase))
		return nil, rerr.Code
	}

	parsed, err := resolve.OpenContext(ctx, lang, src)
	if err != nil {
		return nil, printResolveError(stderr, file, err)
	}
	return &anchorFile{src: src, parsed: parsed}, exitcode.Success
}

// refuseUnsupportedLanguage reports exit 9 when the path has no grammar even
// on the worktree/HEAD sides used only to classify a missing selected blob.
// A .go file absent at HEAD stays unresolvable (3); a .txt with no shebang
// stays unsupported (9).
func refuseUnsupportedLanguage(ctx context.Context, repo *gitx.Repo, root, file, anchor string, ignoreCase bool, stderr io.Writer) exitcode.Code {
	lang, ok, _, err := resolve.LanguageForPathFolding(root, file, ignoreCase, resolve.FirstShebangSample(
		resolve.WorktreeShebangSample(root, file),
		func() ([]byte, bool, error) {
			return repo.CatFileSample(ctx, "HEAD", file, resolve.ShebangPeekBytes)
		},
	))
	_ = lang
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return exitcode.GitFailure
	}
	if ok {
		return exitcode.Success
	}
	rerr := &resolve.ResolveError{Code: exitcode.UnsupportedLanguage, Anchor: anchor, Path: file}
	fmt.Fprintf(stderr, "rgit: %s\n", rerr.Error()+unsupportedLanguageHint(filepath.Ext(file), ignoreCase))
	return rerr.Code
}

// warnIfOrdinalAnchor prints commit.go's own ordinal-anchor advisory
// (internal/synth/stage.go's plan.Ordinals, surfaced by runCommit) on any
// other command that resolves a single explicit anchor -- blame, log, and
// diff's --sym. Advisory only: never fails the command, matching commit's
// own [warning] rather than an error. Fires only when the anchor
// resolved by position (Resolution.IsOrdinal), so a declaration whose own name
// ends in #N (an HTML div#1) stays quiet.
func warnIfOrdinalAnchor(stderr io.Writer, file, anchorName string, res *resolve.Resolution) {
	if res.IsOrdinal() {
		warnOrdinalAnchor(stderr, file, anchorName)
	}
}

func warnOrdinalAnchor(stderr io.Writer, file, anchorName string) {
	fmt.Fprintf(stderr, "[warning] anchor '%s:%s' is positional; inserting a symbol above it repoints it -- qualify it where the language allows\n", file, anchorName)
}

// unsupportedLanguageHint returns a rebuild suggestion for ext when it is a
// known gated extension this exact build was not compiled with, or "" when
// ext is genuinely unsupported (no grammar exists at all, gated or not) or
// is in fact already compiled in. resolve.GatedTag (internal/resolve/
// gated.go) owns which extensions are gated and by what tag, and already
// checks the "already registered" case against its own registry -- this
// function owns only the user-facing sentence.
//
// Both mapStageError (commit.go) and runDiff's own resolve.ResolveError
// handling (diff.go) call this on an exitcode.UnsupportedLanguage failure,
// so a .sql anchor gets the same rebuild hint whichever subcommand hit it.
func unsupportedLanguageHint(ext string, fold bool) string {
	tag, ok := resolve.GatedTagFolding(ext, fold)
	if !ok {
		return ""
	}
	return fmt.Sprintf(" (this build was compiled without -tags %s; installing the tree-sitter CLI and rebuilding would enable it -- see docs/INSTALL.md § SQL support, or run rgit doctor)", tag)
}

// resolveFailure maps a *resolve.ResolveError (wrapped or not) to its Code
// and user-facing message, appending unsupportedLanguageHint when that is
// the failure. Anything else is git/system: exit 128. commit's mapStageError
// and diff's diffRunFailure both dispatch through here so the hint lives
// once.
func resolveFailure(err error, fold bool) (exitcode.Code, string) {
	if rerr, ok := resolve.AsResolveError(err); ok {
		msg := rerr.Error()
		if rerr.Code == exitcode.UnsupportedLanguage {
			if ext, ok := extForFailedSym(rerr); ok {
				msg += unsupportedLanguageHint(ext, fold)
			}
		}
		return rerr.Code, msg
	}
	return exitcode.GitFailure, err.Error()
}

// extForFailedSym returns the file extension of a failed *resolve.
// ResolveError's own Path, for unsupportedLanguageHint's benefit.
// internal/diff/run.go's validateSym populates Path on this exact error
// (Code == exitcode.UnsupportedLanguage) precisely so this never has to
// recover the file by matching the failed anchor's bare name back against
// the --sym list -- two files sharing a bare symbol name would otherwise
// resolve to whichever came first in that list. Path empty (ok=false)
// should not happen on this error, since
// validateSym always sets it before returning, but a caller with no other
// site to attach one from is still an honest "no hint" rather than a
// panic.
func extForFailedSym(rerr *resolve.ResolveError) (string, bool) {
	if rerr.Path == "" {
		return "", false
	}
	return filepath.Ext(rerr.Path), true
}

// refuseExtraArgs names the first unrecognized argument and prints the usage hint.
// usageHint is a usage error's hint: the usage block of help (up to its first blank line), then a pointer to the full text.
func usageHint(help string) string {
	head, _, _ := strings.Cut(help, "\n\n")
	hint := strings.TrimRight(head, "\n") + "\n"
	if f := strings.Fields(head); len(f) > 2 && f[1] == "rgit" {
		hint += "see rgit " + f[2] + " --help\n"
	}
	return hint
}

// refuseFormatConflict prints the mutual-exclusion refusal for the first
// conflicting pair among the output-format flags, in one fixed order for
// every command, and reports whether it refused. The caller adds its usage
// text and exit code. Commands without a flag pass false for it.
func refuseFormatConflict(stderr io.Writer, porcelain, asJSON, patch, quiet bool) bool {
	pairs := []struct {
		a, b         bool
		aName, bName string
	}{
		{porcelain, quiet, "--porcelain", "--quiet"},
		{asJSON, quiet, "--json", "--quiet"},
		{porcelain, patch, "--porcelain", "--patch"},
		{asJSON, patch, "--json", "--patch"},
		{porcelain, asJSON, "--porcelain", "--json"},
	}
	for _, p := range pairs {
		if p.a && p.b {
			fmt.Fprintf(stderr, "rgit: %s and %s are mutually exclusive\n", p.aName, p.bName)
			return true
		}
	}
	return false
}

func printUsage(w io.Writer, help string) { fmt.Fprint(w, usageHint(help)) }

func refuseExtraArgs(cmdName string, args []string, stderr io.Writer, help string) exitcode.Code {
	fmt.Fprintf(stderr, "rgit: %s: unrecognized argument %q\n", cmdName, args[0])
	printUsage(stderr, help)
	return exitcode.InvalidUsage
}

// walkRenameSegments walks file's rename history newest first, starting
// at startRev (HEAD when empty). visit runs on the current segment; blame
// and log run git -L there, and show keeps the oldest extent. The
// re-resolve (cat-file, language, Resolve) is the same for all three.
// cmdName is only the "blame", "log", or "show" in the missing-blob and
// unsupported-language sentences.
func walkRenameSegments(ctx context.Context, repo *gitx.Repo, cmdName, startRev, file, anchorName string, src []byte, res *resolve.Resolution, stderr io.Writer, visit func(rev, file string, src []byte, res *resolve.Resolution, renameCommit string, found bool) exitcode.Code) exitcode.Code {
	ignoreCase, ignoreCaseCode := ignoreCaseOrFail(ctx, repo, stderr)
	if ignoreCaseCode != exitcode.Success {
		return ignoreCaseCode
	}

	rev := startRev
	if rev == "" {
		rev = "HEAD"
	}
	for {
		renameCommit, oldPath, found, err := repo.FindRename(ctx, rev, file)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return exitcode.GitFailure
		}
		if code := visit(rev, file, src, res, renameCommit, found); code != exitcode.Success {
			return code
		}
		if !found {
			return exitcode.Success
		}

		rev = renameCommit + "~1"
		file = oldPath
		var exists bool
		src, exists, err = repo.CatFile(ctx, rev, file)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return exitcode.GitFailure
		}
		if !exists {
			fmt.Fprintf(stderr, "rgit: %s: %q does not exist at %s\n", cmdName, file, rev)
			return exitcode.AnchorUnresolvable
		}
		// The blob is read before the language lookup so the name a file
		// carried before the rename gets the shebang match docs/ANCHORS.md
		// promises. Keying on the extension alone stranded an extensionless
		// script mid-history: the current name resolved, the old one did not.
		lang, ok := resolve.ForPathFolding(file, src, ignoreCase)
		if !ok {
			fmt.Fprintf(stderr, "rgit: %s: %q: unsupported language before the rename to its current name%s\n", cmdName, file, unsupportedLanguageHint(filepath.Ext(file), ignoreCase))
			return exitcode.UnsupportedLanguage
		}
		res, err = resolve.ResolveContext(ctx, lang, src, anchorName)
		if err != nil {
			if rerr, ok := resolve.AsResolveError(err); ok {
				fmt.Fprintf(stderr, "rgit: %s\n", rerr.Error())
				return rerr.Code
			}
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return exitcode.GitFailure
		}
	}
}

// lineRange converts ext's byte offsets in src to the 1-based, inclusive
// line range git's own `-L start,end` wants. Lives here rather than in
// blame.go, its original home, because log.go needs it too: ext.End is
// exclusive and a tree-sitter node's own EndByte() never includes a
// trailing newline, so the extent's last real byte sits at End-1, not
// End -- using End directly would pull the following line into the
// blamed/logged range whenever the extent's own content ends exactly at a
// line boundary.
func lineRange(src []byte, ext resolve.Extent) (start, end int) {
	startLine := bytes.Count(src[:ext.Start], []byte{'\n'})
	endOffset := ext.End
	if endOffset > ext.Start {
		endOffset--
	}
	endLine := bytes.Count(src[:endOffset], []byte{'\n'})
	return startLine + 1, endLine + 1
}

// looksLikeRevision reports whether token, or the part before its first
// colon (REV:FILE:NAME), names a revision.
func looksLikeRevision(ctx context.Context, repo *gitx.Repo, token string) bool {
	rev, _, _ := strings.Cut(token, ":")
	for _, r := range []string{token, rev} {
		if _, ok, err := repo.RevParseVerify(ctx, r); err == nil && ok && r != "" {
			return true
		}
	}
	return false
}

// anchorCommandFlag is one flag parseAnchorCommandArgs recognizes alongside
// the single FILE:SYMBOL positional -- a token (or, for a short and long
// spelling, several) and the destination it fills when seen. Exactly one of
// set, val, and accept is non-nil: set marks a boolean flag, val a
// value-taking one accepted as "--flag value" and "--flag=value". accept is
// val's sibling when the caller has to check the value (log's
// -n/--max-count): it receives the flag spelling and the value, and a false
// return means it already wrote the refusal.
//
// quoteMissing selects `option %q requires a value` for --since/--until/-n.
// Blame and show leave it false so --source stays `%s requires a value`.
// glued lets a two-character token carry its value in the same argument
// (`-nN`), which the long-option "=" spelling does not cover.
type anchorCommandFlag struct {
	tokens       []string
	set          *bool
	val          *string
	accept       func(flag, value string) bool
	quoteMissing bool
	glued        bool
	// pass forwards a boolean token to git as typed, once per occurrence, so
	// a repeated -C keeps its meaning. digits also takes the glued numeric
	// forms (-M5, -C20).
	pass   *[]string
	digits bool
}

// forcedAnchorPrefix marks a positional that --sym named: it is an anchor
// whatever exists on disk under that spelling.
const forcedAnchorPrefix = "\x00sym\x00"

func displayAnchor(s string) string { return strings.TrimPrefix(s, forcedAnchorPrefix) }

// passDigits reports whether a is tok followed by one or more digits.
func passDigits(tok, a string) bool {
	rest, ok := strings.CutPrefix(a, tok)
	return ok && rest != "" && strings.Trim(rest, "0123456789") == ""
}

// parseAnchorCommandArgs is the FILE:SYMBOL arg loop blame, show, and
// log's anchor form share. log's path form (runLogPathScoped) does not
// use it: zero or more path positionals and no required anchor still go
// through pflag, the same way commit and diff do.
//
//   - --help/-h always wins, checked first every iteration -- so it is
//     found "anywhere" in args (the rule for every hand-parsed command),
//     not only as the sole argument or only before the positional.
//   - A recognized flag from flags is consumed. A value flag takes the
//     next argument whatever it looks like, including one starting with
//     "-": git accepts `--source -1` for a revision spelled that way.
//   - A positional beyond maxPositionals, or an unrecognized "-"-prefixed
//     token, is refused by name. "--" is exempt (never itself a
//     positional) unless refuseLoneSeparator is set: blame and show pass
//     false, so a bare "--" classifies to nothing and is refused by
//     resolveAnchorExtent. Log passes true, because its own sentence
//     ("--" cannot be used as a FILE:SYMBOL anchor) is not that refusal.
//   - Anything else becomes a positional.
//
// maxPositionals caps how many anchors the command accepts; 0 means
// unlimited. log passes 2, one anchor and an optional revision or range,
// since -L bounds its git invocation to one line range; show and blame pass 0
// and read every anchor named.
//
// done is true whenever the caller must return code immediately (help
// printed, or a refusal already written to stderr); positionals is only
// meaningful when done is false, and is guaranteed non-empty then.
func parseAnchorCommandArgs(cmdName string, args []string, flags []anchorCommandFlag, maxPositionals int, help string, stdout, stderr io.Writer, refuseLoneSeparator bool) (positionals []string, code exitcode.Code, done bool) {
	p := anchorParser{cmdName: cmdName, help: help, stderr: stderr}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--help" || a == "-h" {
			fmt.Fprint(stdout, help)
			return nil, exitcode.Success, true
		}

		if a == "--sym" || strings.HasPrefix(a, "--sym=") {
			value, ok := strings.CutPrefix(a, "--sym=")
			if !ok {
				if i+1 >= len(args) {
					fmt.Fprintf(stderr, "rgit: %s: --sym requires a value\n", cmdName)
					printUsage(stderr, help)
					return nil, exitcode.InvalidUsage, true
				}
				i++
				value = args[i]
			}
			positionals = append(positionals, forcedAnchorPrefix+value)
			continue
		}

		matched := false
		for _, f := range flags {
			var failed bool
			if i, matched, failed = p.tryFlag(f, args, i); failed {
				return nil, exitcode.InvalidUsage, true
			}
			if matched {
				break
			}
		}
		if matched {
			continue
		}

		if p.refusePositional(a, len(positionals), maxPositionals, refuseLoneSeparator) {
			return nil, exitcode.InvalidUsage, true
		}
		positionals = append(positionals, a)
	}
	if len(positionals) == 0 {
		fmt.Fprintf(stderr, "rgit: %s requires a FILE:SYMBOL anchor\n", cmdName)
		printUsage(stderr, help)
		return nil, exitcode.InvalidUsage, true
	}
	return positionals, exitcode.Success, false
}

type anchorParser struct {
	cmdName string
	help    string
	stderr  io.Writer
	// seenSource is set by the first --source, whatever its value.
	seenSource bool
}

// assign stores a value-flag's value; true means accept refused it and the
// usage text is already written.
func (p *anchorParser) assign(f anchorCommandFlag, flag, value string) (failed bool) {
	if f.accept == nil {
		if flag == "--source" {
			if value == "" {
				fmt.Fprintf(p.stderr, "rgit: %s: --source requires a value\n", p.cmdName)
				printUsage(p.stderr, p.help)
				return true
			}
			if p.seenSource {
				fmt.Fprintf(p.stderr, "rgit: %s: --source given more than once\n", p.cmdName)
				printUsage(p.stderr, p.help)
				return true
			}
			p.seenSource = true
		}
		*f.val = value
		return false
	}
	if f.accept(flag, value) {
		return false
	}
	printUsage(p.stderr, p.help)
	return true
}

// tryFlag consumes args[i] when it is f, returning the index of the last
// argument used. failed means a refusal is already written.
func (p *anchorParser) tryFlag(f anchorCommandFlag, args []string, i int) (next int, matched, failed bool) {
	a := args[i]
	if f.pass != nil {
		if slices.Contains(f.tokens, a) || (f.digits && slices.ContainsFunc(f.tokens, func(tok string) bool { return passDigits(tok, a) })) {
			*f.pass = append(*f.pass, a)
			return i, true, false
		}
		return i, false, false
	}
	if !slices.Contains(f.tokens, a) {
		matched, failed = p.tryInlineValue(f, a)
		return i, matched, failed
	}
	if f.val == nil && f.accept == nil {
		*f.set = true
		return i, true, false
	}
	if i+1 >= len(args) {
		if f.quoteMissing {
			fmt.Fprintf(p.stderr, "rgit: %s: option %q requires a value\n", p.cmdName, a)
		} else {
			fmt.Fprintf(p.stderr, "rgit: %s: %s requires a value\n", p.cmdName, a)
		}
		printUsage(p.stderr, p.help)
		return i, true, true
	}
	return i + 1, true, p.assign(f, a, args[i+1])
}

// tryInlineValue matches the "--flag=value" and glued "-nN" spellings of a
// value flag.
func (p *anchorParser) tryInlineValue(f anchorCommandFlag, a string) (matched, failed bool) {
	if f.val == nil && f.accept == nil {
		return false, false
	}
	for _, tok := range f.tokens {
		if strings.HasPrefix(tok, "--") {
			if v, found := strings.CutPrefix(a, tok+"="); found {
				return true, p.assign(f, tok, v)
			}
		}
		if f.glued && len(tok) == 2 && strings.HasPrefix(a, tok) && len(a) > len(tok) {
			return true, p.assign(f, tok, a[len(tok):])
		}
	}
	return false, false
}

// refusePositional reports whether a is not acceptable as the next
// positional, having written the refusal.
func (p *anchorParser) refusePositional(a string, have, maxPositionals int, refuseLoneSeparator bool) bool {
	switch {
	case a == "--" && refuseLoneSeparator && have == 0:
		fmt.Fprintf(p.stderr, "rgit: %s: %q cannot be used as a FILE:SYMBOL anchor; %s requires a FILE:SYMBOL anchor\n", p.cmdName, a, p.cmdName)
	case maxPositionals > 0 && have >= maxPositionals,
		a != "--" && strings.HasPrefix(a, "-"):
		fmt.Fprintf(p.stderr, "rgit: %s: unrecognized argument %q\n", p.cmdName, a)
		if strings.HasPrefix(a, "-C") {
			fmt.Fprintln(p.stderr, dashCHint)
		}
	default:
		return false
	}
	printUsage(p.stderr, p.help)
	return true
}

// stripControl removes terminal control bytes from text rgit prints (commit
// subjects, authors, paths from a hostile repository): C0 controls other than
// \n, \t, NUL (symbols --porcelain's record separator) and the CR of a CRLF,
// plus DEL and UTF-8-encoded C1 controls (U+0080-U+009F, which include CSI
// and OSC introducers).
func stripControl(b []byte) []byte {
	if !hasControlToStrip(b) {
		return b
	}
	out := append([]byte(nil), b...)
	return stripControlInPlace(out)
}

var controlByte = func() [256]bool {
	var table [256]bool
	for i := 1; i < 0x20; i++ {
		table[i] = true
	}
	table['\n'], table['\t'], table['\r'] = false, false, true
	table[0x7f], table[0xc2] = true, true
	return table
}()

func hasControlToStrip(b []byte) bool {
	for i, c := range b {
		if !controlByte[c] {
			continue
		}
		switch c {
		case '\r':
			if i+1 < len(b) && b[i+1] == '\n' {
				continue
			}
			return true
		case 0xc2:
			if i+1 < len(b) && b[i+1] >= 0x80 && b[i+1] <= 0x9f {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func stripControlInPlace(b []byte) []byte {
	write := 0
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == '\n' || c == '\t' || c == 0:
		case c == '\r' && i+1 < len(b) && b[i+1] == '\n':
		case c < 0x20 || c == 0x7f:
			continue
		case c == 0xc2 && i+1 < len(b) && b[i+1] >= 0x80 && b[i+1] <= 0x9f:
			i++
			continue
		}
		b[write] = c
		write++
	}
	return b[:write]
}

// controlWriter applies stripControl to everything Run writes. A trailing
// 0xc2 or CR is held until the next byte says whether it starts a C1 control
// or a CRLF; flush settles the held byte once output is done.
type controlWriter struct {
	w          io.Writer
	pending    [1]byte
	hasPending bool
	scratch    []byte
}

func (c *controlWriter) Write(p []byte) (int, error) {
	if !c.hasPending {
		end := len(p)
		if end > 0 && (p[end-1] == 0xc2 || p[end-1] == '\r') {
			c.pending[0], c.hasPending = p[end-1], true
			end--
		}
		data := p[:end]
		if len(data) == 0 {
			return len(p), nil
		}
		if !hasControlToStrip(data) {
			if _, err := c.w.Write(data); err != nil {
				return 0, err
			}
			return len(p), nil
		}
		c.scratch = append(c.scratch[:0], data...)
	} else {
		c.scratch = append(c.scratch[:0], c.pending[0])
		c.scratch = append(c.scratch, p...)
		c.hasPending = false
		if last := len(c.scratch) - 1; last >= 0 && (c.scratch[last] == 0xc2 || c.scratch[last] == '\r') {
			c.pending[0], c.hasPending = c.scratch[last], true
			c.scratch = c.scratch[:last]
		}
	}
	if len(c.scratch) == 0 {
		return len(p), nil
	}
	if hasControlToStrip(c.scratch) {
		c.scratch = stripControlInPlace(c.scratch)
	}
	if _, err := c.w.Write(c.scratch); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *controlWriter) flush() error {
	if !c.hasPending {
		return nil
	}
	c.scratch = append(c.scratch[:0], c.pending[0])
	c.hasPending = false
	if hasControlToStrip(c.scratch) {
		c.scratch = stripControlInPlace(c.scratch)
	}
	_, err := c.w.Write(c.scratch)
	return err
}

// writeVerbatim writes p as the exact bytes it is, bypassing stripControl.
// For output whose own contract is byte-exactness -- a symbol's extent, or
// git's own patch body -- rewriting a control byte would emit something
// other than what rgit promised: show's length frame would then count bytes
// it never wrote, and the patch would stop matching git's. Everywhere else
// the stripping stands (a hostile repository names a file with an escape
// sequence, and a terminal must not obey it).
func writeVerbatim(w io.Writer, p []byte) error {
	return writeVerbatimTo(w, func(raw io.Writer) error {
		_, err := raw.Write(p)
		return err
	})
}

// verbatimWriter is writeVerbatim for a streamed payload (git's log patch):
// the writer beneath a controlWriter, or w itself.
func verbatimWriter(w io.Writer) (io.Writer, error) {
	var raw io.Writer
	err := writeVerbatimTo(w, func(r io.Writer) error { raw = r; return nil })
	return raw, err
}

func writeVerbatimTo(w io.Writer, write func(io.Writer) error) error {
	if c, ok := w.(*controlWriter); ok {
		// Any byte held back from the previous write must land first, or
		// it would be emitted after this payload instead of before it.
		if err := c.flush(); err != nil {
			return err
		}
		return write(c.w)
	}
	return write(w)
}
