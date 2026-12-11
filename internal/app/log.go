// Package app implements the `rgit log` command surface, two invocation shapes sharing one exit-
// code table and one patch-free-by-default rule (docs/USAGE.md § Log):
//
//   - `rgit log FILE:SYMBOL` -- patch-free history of one symbol, one
//     record per commit that touched the extent resolved at HEAD, or at
//     --source's revision. A thin caller over anchor resolution and
//     `git log -L`: git's own -L
//     implementation already re-derives the touched line range at each
//     ancestor commit itself, so there is no per-commit tree-sitter
//     re-parse here and no second attribution path.
//   - `rgit log [PATH...]` -- path-scoped history with no symbol at all,
//     with or without --since/--until. Selected when every positional
//     classifies as a pathspec (the six-rule table, not a colon heuristic:
//     an existing path like src/notes:draft.md is still a pathspec) so a
//     lockfile, a JSON file, or a directory does not fall through to the
//     anchor form. Zero positionals and no date stays the anchor form's
//     exit 129, unless --follow is set: that flag selects this form and
//     then requires exactly one path.
//
// One guardrail is non-negotiable for both:
// patches are opt-in (-p/--patch), never default -- the default stream is
// bounded by commit count, not by code size, which `git log -L` or a bare
// `git log` would not be on their own (both always show the patch).
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/cli"
	diffpkg "github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

const logHelp = `usage: rgit log [A..B] FILE:SYMBOL [--source <rev>] [--since=DATE] [--until=DATE] [-n N|--max-count=N|-N] [--author=PATTERN] [--grep=PATTERN] [--first-parent] [--follow-rename] [--porcelain | --json | -p|--patch]
       rgit log [REV|A..B] [--since=DATE] [--until=DATE] [-n N|--max-count=N|-N] [--author=PATTERN] [--grep=PATTERN] [--first-parent] [--follow] [--porcelain | --json | -p|--patch] [PATH...]

History of one symbol: one record per commit whose own diff touched its
current extent, newest first. Patch-free by default -- plain
"git log -L" always prints the full patch body for every touching commit,
which is exactly the flood this command exists to avoid.

The anchor is resolved once, against HEAD -- never the worktree -- since
history is a question about what has already been committed, and git log
-L itself walks HEAD's own history with no notion of the worktree at all.
--source <rev> resolves against <rev>:FILE instead, the same read show and
blame --source use, then runs git log -L on that extent starting at <rev>.
Both spellings (--source REV and --source=REV). FILE is the path's current
name. Combined with --follow-rename, the walk starts at <rev> and still
re-resolves at each later rename boundary. An unknown revision is exit 128;
a path absent at a known one is exit 3.
Plain git log -L already follows a rename when git's similarity heuristic
detects one, but a rename that also reshuffles the symbol can silently stop
short. --follow-rename re-resolves the anchor's extent at each rename
boundary and continues under the pre-rename path (docs/LIMITATIONS.md).

PATH... with no FILE:SYMBOL positional is ordinary, non-anchored git
history, with or without a date. Every positional is classified with the
same six-rule table as commit and diff, so an existing path that contains
a colon stays a pathspec. A positional that is no existing path but is
a revision or an A..B / A...B range selects the history walked, as in git
log; a deleted file is still a path; anything else is exit 129. With neither a path, a date, nor --follow, log
requires a FILE:SYMBOL anchor.

--follow continues one path's history past renames, forwarded to git's
own --follow. It requires exactly one path; zero paths, or two or more,
is exit 129. A FILE:SYMBOL anchor does not take --follow; that form's
rename walk is --follow-rename.

--since=DATE bounds either form. Forwarded to git's own --since unparsed,
so anything git accepts there ("2024-01-01", "2 weeks ago") works here too.

--until=DATE bounds the selected form's other end, alone or combined with
--since. With no path and a date bound, the unanchored form is the whole
repository's history in that window, matching plain "git log --since=DATE".

-n, --max-count=N limits either form to at most N commits, forwarded to
git's own count limit. Under --follow-rename the limit applies per rename
segment, so the total can exceed N. Without -n, history is unbounded.

--follow-rename walks the file's rename history: at each commit that
renamed it, the anchor's extent is re-resolved against the pre-rename blob
just before the rename, and history continues under that path. Without it,
plain "git log -L" rename following still applies when similarity detects
the rename, but reordering across the boundary can still lose the thread.

-N is git's short spelling of -n N. A count, a date or a filter below with
no path lists the whole repository's history, as plain git log does.

--author=PATTERN keeps commits whose author matches, and
--grep=PATTERN those whose message matches; each repeats and is forwarded
to git unparsed.

--first-parent follows only the first parent of each merge, as in git.

A..B or A...B beside FILE:SYMBOL walks that range instead of HEAD's whole
history; the anchor is resolved at B. Not with --source or --follow-rename.

--porcelain lists stable tab-separated HASH<TAB>SUBJECT records instead of
the aligned "<abbrev-hash> <subject>" default.

--json lists those same commits, each with its author and date, as one
JSON object: see
docs/CODES.md#rgit-log---json. Mutually exclusive with --porcelain and
with -p/--patch.

-p, --patch opts into the real patch body for each commit -- git's own
log output, unmodified, not a second record shape rgit invents.
Mutually exclusive with --porcelain and with --json.

Full reference: docs/USAGE.md
`

// hasTimeRangeFlag reports whether args names --since or --until, in
// either of git's own two spellings for a long option taking a value
// ("--since VALUE" or "--since=VALUE").
//
// A count or a commit filter selects whole-repository history the same way:
// plain "git log -n 3" and "git log --author=X" need no path either.
func hasTimeRangeFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--first-parent" || strings.HasPrefix(a, "-n") {
			return true
		}
		for _, name := range []string{"--since", "--until", "--max-count", "--author", "--grep"} {
			if a == name || strings.HasPrefix(a, name+"=") {
				return true
			}
		}
	}
	return false
}

// expandLogCount rewrites git's -NUM spelling of the count limit to
// --max-count=NUM ahead of either parser, neither of which has a flag named
// by a number. A value flag's own argument is left alone: "--source -1" is a
// revision.
func expandLogCount(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(out, args[i:]...)
		}
		if isLogValueFlag(a) && i+1 < len(args) {
			out = append(out, a, args[i+1])
			i++
			continue
		}
		if len(a) > 1 && a[0] == '-' && strings.Trim(a[1:], "0123456789") == "" {
			a = "--max-count=" + a[1:]
		}
		out = append(out, a)
	}
	return out
}

// hasFollowFlag reports whether args names the path form's --follow.
// --follow-rename is a different flag and must not select this form.
func hasFollowFlag(args []string) bool {
	for _, a := range args {
		if a == "--follow" || strings.HasPrefix(a, "--follow=") {
			return true
		}
	}
	return false
}

// logInteriorColonPositionals collects positionals that look like they
// might be FILE:SYMBOL anchors: an interior colon, not leading-colon
// pathspec magic, and not after "--". A colon is not enough on its own --
// src/notes:draft.md is a legal path (docs/USAGE.md rule 4) -- so callers
// that pick between log's two forms still have to classify each token.
func logInteriorColonPositionals(args []string) []string {
	var out []string
	afterSeparator := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			afterSeparator = true
			continue
		}
		if afterSeparator {
			continue
		}
		switch {
		case isLogValueFlag(a):
			i++
			continue
		case strings.HasPrefix(a, "--since="), strings.HasPrefix(a, "--until="), strings.HasPrefix(a, "-n"), strings.HasPrefix(a, "--max-count="), strings.HasPrefix(a, "--source="),
			strings.HasPrefix(a, "--author="), strings.HasPrefix(a, "--grep="):
			continue
		case a == "--porcelain", a == "--json", a == "-p", a == "--patch", a == "--follow-rename", a == "--help", a == "-h":
			continue
		case strings.Contains(a, ":") && !strings.HasPrefix(a, ":"):
			out = append(out, a)
		}
	}
	return out
}

// isLogValueFlag reports whether a is a log flag whose next token is its
// value, so the form classifiers do not mistake that value for a positional.
func isLogValueFlag(a string) bool {
	switch a {
	case "--since", "--until", "-n", "--max-count", "--source", "--author", "--grep":
		return true
	}
	return false
}

func runLog(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	args = expandLogCount(args)
	// No path and no date is still the anchor form, which refuses with
	// exit 129. A path selects path-scoped history once classification
	// says every positional is a pathspec, date or not. --follow selects
	// the same path form, then requires exactly one path.
	if hasTimeRangeFlag(args) || hasFollowFlag(args) || logHasPositionals(args) {
		anchor, opened, code := logSelectsAnchor(ctx, dir, args, stderr)
		if code != exitcode.Success {
			return code
		}
		if !anchor {
			return runLogPathScoped(ctx, dir, args, stdout, stderr)
		}
		return runLogAnchor(ctx, dir, opened, args, stdout, stderr)
	}
	return runLogAnchor(ctx, dir, nil, args, stdout, stderr)
}

// logHasPositionals reports whether args names a path or anchor, including
// a token after "--". Flags and their values are not positionals, so
// "rgit log --porcelain" stays the no-argument refusal.
func logHasPositionals(args []string) bool {
	afterSeparator := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			afterSeparator = true
			continue
		}
		if afterSeparator {
			return true
		}
		switch {
		case isLogValueFlag(a):
			i++
		case strings.HasPrefix(a, "-"):
			continue
		default:
			return true
		}
	}
	return false
}

// logSelectsAnchor reports whether the invocation should keep the
// FILE:SYMBOL form. The cheap colon scan is only a filter: an existing
// path that itself contains a colon is a pathspec, the same rule 4 commit
// and diff already apply, and that form is path-scoped history. A token
// that classifies as KindAnchor, or that fails classification entirely
// (so runLogAnchor can print its own message), keeps the symbol-scoped form.
//
// The repo it opened is returned so the anchor form does not open and
// classify it a second time.
func logSelectsAnchor(ctx context.Context, dir string, args []string, stderr io.Writer) (bool, *openedRepo, exitcode.Code) {
	candidates := logInteriorColonPositionals(args)
	if len(candidates) == 0 {
		return false, nil, exitcode.Success
	}

	root, prefix, repo, code := openRepo(ctx, dir, stderr)
	if code != exitcode.Success {
		hintRepoForTargets(ctx, stderr, "log", dir, candidates)
		return false, nil, code
	}
	opened := &openedRepo{root: root, prefix: prefix, repo: repo, checker: &cli.GitPathChecker{Root: root, Prefix: prefix, Repo: repo}}
	revs := cli.GitRevisionResolver{Repo: repo}
	for _, a := range candidates {
		classified, err := cli.ClassifyArgs(ctx, []string{a}, false, opened.checker, revs)
		if err != nil {
			if _, ok := errors.AsType[*cli.UnresolvedArgError](err); ok {
				return true, opened, exitcode.Success
			}
			return false, nil, printClassifyError(stderr, err)
		}
		if len(classified) > 0 && classified[0].Kind == cli.KindAnchor {
			return true, opened, exitcode.Success
		}
	}
	return false, nil, exitcode.Success
}

// runLogAnchor is rgit log's FILE:SYMBOL form. Flags go through the shared
// anchor parser; setLogMaxCount still checks -n/--max-count.
func runLogAnchor(ctx context.Context, dir string, opened *openedRepo, args []string, stdout, stderr io.Writer) exitcode.Code {
	var opts logAnchorOptions
	opts.asJSON = jsonFlag(ctx)
	positionals, code, done := parseAnchorCommandArgs("log", args, []anchorCommandFlag{
		{tokens: []string{"--porcelain"}, set: &opts.porcelain},
		{tokens: []string{"--json"}, set: &opts.asJSON},
		{tokens: []string{"-p", "--patch"}, set: &opts.patch},
		{tokens: []string{"--follow-rename"}, set: &opts.followRename},
		{tokens: []string{"--source"}, val: &opts.source},
		{tokens: []string{"--since"}, val: &opts.since, quoteMissing: true},
		{tokens: []string{"--until"}, val: &opts.until, quoteMissing: true},
		{tokens: []string{"-n", "--max-count"}, quoteMissing: true, glued: true, accept: func(flag, value string) bool {
			return setLogMaxCount(&opts, flag, value, stderr)
		}},
		{tokens: []string{"--first-parent"}, set: &opts.firstParent},
		{tokens: []string{"--author"}, quoteMissing: true, accept: func(flag, value string) bool {
			opts.filters = append(opts.filters, flag+"="+value)
			return true
		}},
		{tokens: []string{"--grep"}, quoteMissing: true, accept: func(flag, value string) bool {
			opts.filters = append(opts.filters, flag+"="+value)
			return true
		}},
	}, 2, logHelp, stdout, stderr, true)
	if done {
		return code
	}
	if code := refuseLogFormatConflict(opts.porcelain, opts.asJSON, opts.patch, stderr); code != exitcode.Success {
		return code
	}
	if opts.firstParent {
		opts.filters = append(opts.filters, "--first-parent")
	}
	opts.positional = positionals[0]
	// resolveAt is the revision whose blob gives the extent, and walk what
	// git log -L starts from: its line numbers are read against that
	// revision, HEAD when none is named.
	resolveAt, walk := opts.source, opts.source
	if len(positionals) == 2 {
		if opened == nil {
			if opened, code = openAnchorRepo(ctx, dir, stderr, "log", positionals[0]); code != exitcode.Success {
				return code
			}
		}
		var rangeToken string
		rangeToken, opts.positional, code = splitLogRange(ctx, opened.repo, positionals, opts.source != "" || opts.followRename, stderr)
		if code != exitcode.Success {
			return code
		}
		resolveAt, walk = diffpkg.RangeEnds(rangeToken)[1], rangeToken
		if resolveAt == "" {
			resolveAt = "HEAD"
		}
	}
	// History is a question about what has already been committed, never
	// about an uncommitted worktree edit. The default resolves against
	// HEAD's own blob so the derived line range matches `git log -L`, which
	// walks HEAD's history and knows nothing about the worktree. --source
	// resolves against that revision instead, the same read show and blame
	// use, and the walk starts there.
	fetch := showHeadSource()
	if resolveAt != "" {
		fetch = showSource(resolveAt)
	}
	var resolveErr bytes.Buffer
	repo, file, blob, res, anchorName, code := resolveAnchorExtent(ctx, dir, &resolveErr, opened, opts.positional, resolveAt, "log", logHelp, fetch)
	if code == exitcode.AnchorUnresolvable && resolveAt == "" {
		// The refusal alone does not say that log reads HEAD, which is the
		// whole reason a symbol blame and show can see is missing here.
		hint := " (not in HEAD; try --source REV)"
		if _, _, _, _, _, probe := resolveAnchorExtent(ctx, dir, io.Discard, opened, opts.positional, "", "log", logHelp, showSource("")); probe == exitcode.Success {
			hint = " (in the worktree only; log reads committed history)"
		}
		fmt.Fprintf(stderr, "%s%s\n", strings.TrimRight(resolveErr.String(), "\n"), hint)
		return code
	}
	_, _ = stderr.Write(resolveErr.Bytes())
	if code != exitcode.Success {
		return code
	}
	warnIfOrdinalAnchor(stderr, file, anchorName, res)

	extra := logDateArgs(opts.since, opts.until, opts.maxCount, opts.maxCountSet, logFormatArgs(opts.patch, opts.porcelain, opts.asJSON))
	extra = append(opts.filters, extra...)

	startRev := "HEAD"
	if opts.source != "" {
		startRev = opts.source
	}
	out, finish := logSink(stdout, stderr, opts.asJSON)
	if opts.followRename {
		code := runLogFollowRename(ctx, repo, startRev, file, blob, res, anchorName, extra, out, stderr)
		if code != exitcode.Success {
			return code
		}
		return finish()
	}

	start, end := lineRange(blob, res.Extent)
	logArgs := extra
	if walk != "" {
		// The line numbers were taken from this revision's blob, so the
		// walk has to start there. git log -L without a revision reads
		// those numbers against HEAD.
		logArgs = append([]string{walk}, extra...)
	}
	if err := repo.LogLineRangeTo(ctx, out, file, start, end, logArgs...); err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return exitcode.GitFailure
	}
	return finish()
}

type logAnchorOptions struct {
	since        string
	until        string
	maxCount     int
	maxCountSet  bool
	porcelain    bool
	asJSON       bool
	patch        bool
	followRename bool
	source       string
	positional   string
	firstParent  bool
	// filters are --author=, --grep= and --first-parent, forwarded as typed.
	filters []string
}

// splitLogRange picks the one A..B or A...B range out of the anchor form's
// two positionals; the other is the anchor. An anchor always holds a colon
// and a range never does, so the shape alone tells them apart.
func splitLogRange(ctx context.Context, repo *gitx.Repo, positionals []string, exclusive bool, stderr io.Writer) (rangeToken, anchor string, code exitcode.Code) {
	isRange := func(s string) bool { return strings.Contains(s, "..") && !strings.Contains(s, ":") }
	switch {
	case isRange(positionals[0]) && !isRange(positionals[1]):
		rangeToken, anchor = positionals[0], positionals[1]
	case isRange(positionals[1]) && !isRange(positionals[0]):
		rangeToken, anchor = positionals[1], positionals[0]
	default:
		fmt.Fprintf(stderr, "rgit: log: unrecognized argument %q\n", positionals[1])
		printUsage(stderr, logHelp)
		return "", "", exitcode.InvalidUsage
	}
	if exclusive {
		fmt.Fprintln(stderr, "rgit: log: a revision range cannot be combined with --source or --follow-rename")
		printUsage(stderr, logHelp)
		return "", "", exitcode.InvalidUsage
	}
	ok, err := logResolvesAsRevision(ctx, repo, rangeToken)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return "", "", exitcode.GitFailure
	}
	if !ok {
		fmt.Fprintf(stderr, "rgit: not a valid revision range: %s\n", rangeToken)
		return "", "", exitcode.GitFailure
	}
	return rangeToken, anchor, exitcode.Success
}

func setLogMaxCount(opts *logAnchorOptions, flag, value string, stderr io.Writer) bool {
	maxCount, err := strconv.Atoi(value)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: log: invalid value %q for %s\n", value, flag)
		return false
	}
	opts.maxCount = maxCount
	opts.maxCountSet = true
	return true
}

func logDateArgs(since, until string, maxCount int, maxCountSet bool, extra []string) []string {
	if maxCountSet {
		extra = append([]string{"--max-count=" + strconv.Itoa(maxCount)}, extra...)
	}
	if until != "" {
		extra = append([]string{"--until=" + until}, extra...)
	}
	if since != "" {
		extra = append([]string{"--since=" + since}, extra...)
	}
	return extra
}

// runLogFollowRename walks file's rename history one segment at a time,
// newest first: HEAD's own extent (already resolved by the caller as head/
// res) covers the segment from HEAD back to the nearest rename boundary
// (or, absent one, the file's whole history); each further segment
// re-resolves the anchor against the pre-rename blob one commit before
// that boundary and repeats, via gitx.FindRename. This is deliberately not
// a per-commit tree-sitter re-parse: git log -L
// already re-derives how a fixed line range moves within one file's own
// history, so only a rename crossing to a new path name -- found once per
// segment, not once per commit -- needs a fresh resolve.
func runLogFollowRename(ctx context.Context, repo *gitx.Repo, startRev, file string, src []byte, res *resolve.Resolution, anchorName string, extra []string, stdout, stderr io.Writer) exitcode.Code {
	return walkRenameSegments(ctx, repo, "log", startRev, file, anchorName, src, res, stderr, func(rev, file string, src []byte, res *resolve.Resolution, renameCommit string, found bool) exitcode.Code {
		start, end := lineRange(src, res.Extent)
		// Bounded to the rename boundary when one was found -- otherwise
		// this segment's own git log -L would walk straight through it and
		// duplicate the history the next segment (under the pre-rename path) is
		// about to report on its own.
		segRev := rev
		if found {
			segRev = renameCommit + "~1.." + rev
		}
		segArgs := append([]string{segRev}, extra...)
		out, err := verbatimWriter(stdout)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: cannot write: %v\n", err)
			return exitcode.GitFailure
		}
		if err := repo.LogLineRangeTo(ctx, out, file, start, end, segArgs...); err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return exitcode.GitFailure
		}
		return exitcode.Success
	})
}

// runLogPathScoped is rgit log's path form: ordinary, non-anchored git
// history of one or more paths, optionally bounded by date. Flags are
// parsed with pflag, matching commit.go and diff.go's own
// style for a surface with value-taking flags -- this form's arity (zero or
// more path positionals, none of them a required anchor) does not fit
// shared.go's parseAnchorCommandArgs, which always requires at least one
// anchor.
func runLogPathScoped(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	var since, until string
	var maxCount int
	var porcelain, patch, follow, firstParent bool
	var authors, greps []string
	asJSON := jsonFlag(ctx)

	fs := pflag.NewFlagSet("log", pflag.ContinueOnError)
	fs.SetInterspersed(true)
	fs.SetOutput(io.Discard)
	fs.StringVar(&since, "since", "", "only commits at or after this date (forwarded to git)")
	fs.StringVar(&until, "until", "", "only commits at or before this date (forwarded to git)")
	fs.IntVarP(&maxCount, "max-count", "n", 0, "maximum number of commits (forwarded to git)")
	fs.BoolVar(&porcelain, "porcelain", false, "stable tab-separated HASH<TAB>SUBJECT records")
	fs.BoolVar(&asJSON, "json", false, "one JSON object of the porcelain records")
	fs.BoolVarP(&patch, "patch", "p", false, "include the real patch body")
	fs.BoolVar(&follow, "follow", false, "continue one path's history past renames")
	fs.BoolVar(&firstParent, "first-parent", false, "follow only the first parent of a merge (forwarded to git)")
	fs.StringArrayVar(&authors, "author", nil, "only commits by a matching author (forwarded to git)")
	fs.StringArrayVar(&greps, "grep", nil, "only commits whose message matches (forwarded to git)")

	if code, done := parseFlagsOrHelp(fs, args, stdout, stderr, logHelp); done {
		return code
	}
	if code := refuseLogFormatConflict(porcelain, asJSON, patch, stderr); code != exitcode.Success {
		return code
	}

	root, prefix, repo, code := openRepo(ctx, dir, stderr)
	if code != exitcode.Success {
		hintRepoForTargets(ctx, stderr, "log", dir, fs.Args())
		return code
	}

	_, born, err := repo.RevParseVerify(ctx, "HEAD")
	if err != nil {
		born = true
	}
	revs, paths, code := classifyLogPositionals(ctx, restoreDoubleDash(fs), root, prefix, repo, born, stderr)
	if code != exitcode.Success {
		return code
	}

	// git log --follow walks rename history for one pathspec. A usage error
	// is exit 129, so any other count is refused before git runs.
	if follow && len(paths) != 1 {
		fmt.Fprintln(stderr, "rgit: log: --follow requires exactly one path")
		printUsage(stderr, logHelp)
		return exitcode.InvalidUsage
	}

	extra := logFormatArgs(patch, porcelain, asJSON)
	for _, a := range authors {
		extra = append(extra, "--author="+a)
	}
	for _, g := range greps {
		extra = append(extra, "--grep="+g)
	}
	if firstParent {
		extra = append(extra, "--first-parent")
	}
	if fs.Changed("max-count") {
		extra = append([]string{"--max-count=" + strconv.Itoa(maxCount)}, extra...)
	}
	if follow {
		extra = append([]string{"--follow"}, extra...)
	}

	extra = append(extra, revs...)

	if !born {
		_, finish := logSink(stdout, stderr, asJSON)
		return finish()
	}
	out, finish := logSink(stdout, stderr, asJSON)
	if err := repo.LogTo(ctx, out, since, until, paths, extra...); err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return exitcode.GitFailure
	}
	return finish()
}

// classifyLogPositionals sorts the path form's positionals as git log does:
// an existing path, pathspec magic or anything after "--" is a path, and a
// token that is none of those but resolves as a revision or range goes to
// git ahead of "--". A deleted file exists nowhere and still has history, so
// what is left counts as a path only when some commit touched it; otherwise
// it is rule 6's refusal, not an empty success.
func classifyLogPositionals(ctx context.Context, positionals []string, root, prefix string, repo *gitx.Repo, born bool, stderr io.Writer) (revs, paths []string, code exitcode.Code) {
	checker := &cli.GitPathChecker{Root: root, Prefix: prefix, Repo: repo}
	type unknownPath struct {
		path string
		err  *cli.UnresolvedArgError
	}
	var unknown []unknownPath
	afterSeparator := false
	for _, p := range positionals {
		if p == "--" && !afterSeparator {
			afterSeparator = true
			continue
		}
		resolved, err := repoPath(root, prefix, p)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return nil, nil, exitcode.InvalidUsage
		}
		if !afterSeparator {
			_, err := cli.ClassifyArgs(ctx, []string{p}, false, checker, cli.GitRevisionResolver{Repo: repo})
			if uerr, ok := errors.AsType[*cli.UnresolvedArgError](err); ok {
				isRev, err := logResolvesAsRevision(ctx, repo, p)
				if err != nil {
					return nil, nil, printClassifyError(stderr, err)
				}
				if isRev {
					revs = append(revs, p)
					continue
				}
				unknown = append(unknown, unknownPath{path: resolved, err: uerr})
			} else if err != nil {
				return nil, nil, printClassifyError(stderr, err)
			}
		}
		paths = append(paths, resolved)
	}
	for _, u := range unknown {
		var touched bytes.Buffer
		if born {
			args := append([]string{"-1", "--format=%H"}, revs...)
			if err := repo.LogTo(ctx, &touched, "", "", []string{u.path}, args...); err != nil {
				fmt.Fprintf(stderr, "rgit: %v\n", err)
				return nil, nil, exitcode.GitFailure
			}
		}
		if touched.Len() == 0 {
			u.err.Tried = append(u.err.Tried, "revision or range (git rev-parse --verify)", "path with committed history (git log)")
			return nil, nil, printClassifyError(stderr, u.err)
		}
	}
	return revs, paths, exitcode.Success
}

// logResolvesAsRevision reports whether token is a revision, or an A..B or
// A...B range whose named ends both are. An omitted end is HEAD, as in git.
func logResolvesAsRevision(ctx context.Context, repo *gitx.Repo, token string) (bool, error) {
	ends := []string{token}
	if strings.Contains(token, "..") {
		ends = diffpkg.RangeEnds(token)
		if ends[0] == "" && ends[1] == "" {
			return false, nil
		}
	}
	for _, end := range ends {
		if end == "" {
			continue
		}
		if _, ok, err := repo.RevParseVerify(ctx, end); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func refuseLogFormatConflict(porcelain, asJSON, patch bool, stderr io.Writer) exitcode.Code {
	if !refuseFormatConflict(stderr, porcelain, asJSON, patch, false) {
		return exitcode.Success
	}
	printUsage(stderr, logHelp)
	return exitcode.InvalidUsage
}

func logSink(stdout, stderr io.Writer, asJSON bool) (io.Writer, func() exitcode.Code) {
	if !asJSON {
		out, err := verbatimWriter(stdout)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: cannot write: %v\n", err)
			return io.Discard, func() exitcode.Code { return exitcode.GitFailure }
		}
		return out, func() exitcode.Code { return exitcode.Success }
	}
	enc := newLogJSONWriter(stdout)
	return enc, func() exitcode.Code {
		if err := enc.Close(); err != nil {
			fmt.Fprintf(stderr, "rgit: log: %v\n", err)
			return exitcode.GitFailure
		}
		return exitcode.Success
	}
}

// logJSONWriter turns HASH, DATE, AUTHOR, SUBJECT records into the --json envelope as
// they arrive, so the commits array is never held as one slice and git's
// stdout is never copied into a []byte first.
type logJSONCommit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Date    string `json:"date"`
}

type logJSONWriter struct {
	w     io.Writer
	buf   []byte
	n     int
	err   error
	began bool
}

func newLogJSONWriter(w io.Writer) *logJSONWriter {
	return &logJSONWriter{w: w}
}

func (e *logJSONWriter) Write(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	if err := e.ensureBegan(); err != nil {
		e.err = err
		return 0, err
	}
	e.buf = append(e.buf, p...)
	for {
		i := bytes.IndexByte(e.buf, '\n')
		if i < 0 {
			break
		}
		if err := e.line(e.buf[:i]); err != nil {
			e.err = err
			return 0, err
		}
		e.buf = e.buf[i+1:]
	}
	return len(p), nil
}

func (e *logJSONWriter) Close() error {
	if e.err != nil {
		return e.err
	}
	if err := e.ensureBegan(); err != nil {
		return err
	}
	if len(e.buf) > 0 {
		if err := e.line(bytes.TrimRight(e.buf, "\r")); err != nil {
			return err
		}
		e.buf = nil
	}
	if e.n == 0 {
		_, err := io.WriteString(e.w, "]\n}\n")
		return err
	}
	_, err := io.WriteString(e.w, "\n  ]\n}\n")
	return err
}

func (e *logJSONWriter) ensureBegan() error {
	if e.began {
		return nil
	}
	e.began = true
	_, err := io.WriteString(e.w, "{\n  \"schema\": "+strconv.Itoa(jsonSchema)+",\n  \"commits\": [")
	return err
}

func (e *logJSONWriter) line(line []byte) error {
	line = bytes.TrimRight(line, "\r")
	if len(line) == 0 {
		return nil
	}
	// A unit separator, since an author name may hold a tab; the subject is last so it may hold one too.
	fields := strings.SplitN(string(line), "\x1f", 4)
	if len(fields) != 4 {
		return fmt.Errorf("malformed log record %q", line)
	}
	var rec bytes.Buffer
	enc := json.NewEncoder(&rec)
	enc.SetEscapeHTML(false)
	enc.SetIndent("    ", "  ")
	if err := enc.Encode(logJSONCommit{Hash: fields[0], Subject: fields[3], Author: fields[2], Date: fields[1]}); err != nil {
		return err
	}
	body := bytes.TrimRight(rec.Bytes(), "\n")
	if e.n == 0 {
		if _, err := io.WriteString(e.w, "\n"); err != nil {
			return err
		}
	} else if _, err := io.WriteString(e.w, ",\n"); err != nil {
		return err
	}
	e.n++
	_, err := e.w.Write(body)
	return err
}

// logFormatArgs is the extra git-log arguments both of rgit log's forms
// derive identically from patch versus record output: real patch when opted
// in, or the record shape --porcelain and --json consume.
func logFormatArgs(patch, porcelain, asJSON bool) []string {
	switch {
	case patch:
		// "-p" is a no-op alongside the anchor form's own "-L", which
		// already implies a patch body on its own (measured directly: `git
		// log -L1,1:f` and `git log -L1,1:f -p` produce byte-identical
		// output) -- but the path-scoped form runs plain `git log`, which
		// shows no diff at all without it. One shared arg list has to work
		// for both callers, so it is always passed explicitly rather than
		// relying on the anchor form's own implicit behavior.
		return []string{"-p"}
	case asJSON:
		return []string{"--no-patch", "--format=%H%x1f%aI%x1f%an%x1f%s"}
	case porcelain:
		return []string{"--no-patch", "--format=%H%x09%s"}
	default:
		return []string{"--no-patch", "--format=%h %s"}
	}
}
