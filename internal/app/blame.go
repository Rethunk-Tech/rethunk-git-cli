// Package app implements the `rgit blame FILE:SYMBOL` command surface: git blame bounded to one
// symbol's own extent instead of a whole file. It is a thin caller over
// anchor resolution and `git blame -L` -- no new resolution machinery, no
// second attribution path. docs/USAGE.md § Blame's own guardrail is
// non-negotiable: an anchor that does not resolve is an error, never a
// silently widened whole-file blame.
package app

import (
	"context"
	"fmt"
	"io"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

const blameHelp = `usage: rgit blame FILE:SYMBOL... [--source <rev>] [--follow-rename] [-p|--porcelain|--line-porcelain] [-w] [-M[N]] [-C[N]] [-e] [-s] [-l] [-t] [-f] [-n] [-c] [--root] [--date=FORMAT] [--since=DATE] [--ignore-rev REV] [--ignore-revs-file FILE]

Blame bounded to one symbol's own extent: git blame -L over just the lines
the anchor resolves to, never the whole file. Several anchors are blamed
one after another, stopping at the first that fails. By default that extent is the
current worktree file. If the worktree file is gone, the default resolves
against its HEAD blob.
An anchor that does not resolve is exit 3 (or 4 if ambiguous, 9 if the
language has no grammar) -- never a silently widened, whole-file blame.

--source <rev>  Blame <rev>:FILE instead: the lines the anchor resolves to
                in that revision's blob, via the same read show --source
                uses. FILE is the path's current name. Combined with
                --follow-rename, the walk starts at <rev> and still
                re-resolves at each later rename boundary.
                An unknown revision is exit 128; a path absent at a known
                one is exit 3.
--follow-rename walks the file's rename history, re-resolving the symbol at
each rename boundary against committed blobs, never the dirty worktree.
Without it, blame stops at the current file name.

-p, --porcelain passes straight through to git's own "git blame --porcelain"
format (see docs/CODES.md#output-records) -- both spellings, matching git
blame's own flag exactly: unlike "git log -p" or "git diff -p", git blame's
"-p" already means "--porcelain", not "patch" (blame has no patch mode of
its own to opt into; it annotates lines, it does not diff them). The
default is git's own human-readable blame output, likewise unmodified.

-w, -M[N], -C[N], -e, -s, -l, -t, -f, -n, -c, --root, --line-porcelain,
--date=FORMAT, --since=DATE, --ignore-rev REV and --ignore-revs-file FILE
are git blame's own, forwarded as typed and as often as typed (-C -C -C is
git's third level): ignore whitespace, detect moved or copied lines, show
the author email, drop author and time, long hashes, raw timestamps, file
names, line numbers, the older output format, boundary roots, a per-line
porcelain, the date format, a date bound, and revisions to skip.

Full reference: docs/USAGE.md
`

// blameSource reads the file from the worktree, falling back to HEAD when
// it was deleted; headOnly reports that the HEAD copy was used.
func blameSource(followRename bool, headOnly *bool) anchorSourceFunc {
	headFetch := showHeadSource()
	return func(ctx context.Context, repo *gitx.Repo, root, file string) ([]byte, string, bool, error) {
		if followRename {
			src, detail, ok, err := headFetch(ctx, repo, root, file)
			if ok {
				*headOnly = true
			}
			return src, detail, ok, err
		}
		src, fromHEAD, exists, err := readWorktreeOrHEAD(ctx, repo, root, file)
		if err != nil {
			return nil, "", false, err
		}
		if !exists {
			return nil, "no longer exists in the worktree", false, nil
		}
		*headOnly = fromHEAD
		return src, "", true, nil
	}
}

// runBlame's flag surface is FILE:SYMBOL anchors plus --source,
// -p/--porcelain, --follow-rename and git blame's own pass-through flags,
// hand-parsed via parseAnchorCommandArgs.
func runBlame(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	porcelain := false
	followRename := false
	source := ""
	// Forwarded to git blame as typed, in typed order, each as often as typed:
	// git gives -C, -C -C and -C -C -C three different meanings.
	var extra []string
	passValue := func(flag, value string) bool {
		extra = append(extra, flag+"="+value)
		return true
	}
	positionals, code, done := parseAnchorCommandArgs("blame", args,
		[]anchorCommandFlag{
			{tokens: []string{"-p", "--porcelain"}, set: &porcelain},
			{tokens: []string{"--follow-rename"}, set: &followRename},
			{tokens: []string{"--source"}, val: &source},
			{tokens: []string{"-M", "-C"}, pass: &extra, digits: true},
			{tokens: []string{"-w", "-e", "-s", "-c", "-l", "-t", "-f", "-n", "--root", "--line-porcelain"}, pass: &extra},
			{tokens: []string{"--date", "--ignore-rev", "--ignore-revs-file", "--since"}, accept: passValue},
		},
		0, blameHelp, stdout, stderr, false)
	if done {
		return code
	}
	if porcelain {
		extra = append([]string{"--porcelain"}, extra...)
	}
	var opened *openedRepo
	defer func() { opened.closeFiles() }()
	headOnlyFiles := make(map[string]bool)
	for _, positional := range positionals {
		if opened == nil {
			opened, code = openAnchorRepo(ctx, dir, stderr, "blame", positional)
			if code != exitcode.Success {
				return code
			}
			opened.files = map[string]*anchorFile{}
		}
		if code := blameAnchor(ctx, dir, opened, headOnlyFiles, positional, source, followRename, extra, stdout, stderr); code != exitcode.Success {
			return code
		}
	}
	return exitcode.Success
}

// blameAnchor blames one anchor's extent with extra passed to git blame.
func blameAnchor(ctx context.Context, dir string, opened *openedRepo, headOnlyFiles map[string]bool, positional, source string, followRename bool, extra []string, stdout, stderr io.Writer) exitcode.Code {
	fetch := func(ctx context.Context, repo *gitx.Repo, root, file string) ([]byte, string, bool, error) {
		headOnly := false
		src, detail, ok, err := blameSource(followRename, &headOnly)(ctx, repo, root, file)
		headOnlyFiles[file] = headOnly
		return src, detail, ok, err
	}
	if source != "" {
		fetch = showSource(source)
	}
	repo, file, src, res, anchorName, code := resolveAnchorExtent(ctx, dir, stderr, opened, positional, source, "blame", blameHelp, fetch)
	if code != exitcode.Success {
		return code
	}
	warnIfOrdinalAnchor(stderr, file, anchorName, res)

	start, end := lineRange(src, res.Extent)

	if followRename {
		startRev := "HEAD"
		if source != "" {
			startRev = source
		}
		return runBlameFollowRename(ctx, repo, startRev, file, src, res, anchorName, extra, stdout, stderr)
	}

	var out []byte
	var err error
	if source != "" || headOnlyFiles[file] {
		rev := source
		if rev == "" {
			rev = "HEAD"
		}
		out, err = repo.BlameRevision(ctx, rev, file, start, end, extra...)
	} else {
		out, err = repo.Blame(ctx, file, start, end, extra...)
	}
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return exitcode.GitFailure
	}
	if err := writeVerbatim(stdout, out); err != nil {
		fmt.Fprintf(stderr, "rgit: cannot write: %v\n", err)
		return exitcode.GitFailure
	}
	return exitcode.Success
}

// runBlameFollowRename walks one path segment at a time, newest first. A
// segment's blame is bounded by git's normal path history; after the nearest
// rename, the next segment starts from the pre-rename path's parent commit and
// resolves the anchor against that blob.
func runBlameFollowRename(ctx context.Context, repo *gitx.Repo, startRev, file string, src []byte, res *resolve.Resolution, anchorName string, extra []string, stdout, stderr io.Writer) exitcode.Code {
	return walkRenameSegments(ctx, repo, "blame", startRev, file, anchorName, src, res, stderr, func(rev, file string, src []byte, res *resolve.Resolution, _ string, _ bool) exitcode.Code {
		start, end := lineRange(src, res.Extent)
		out, err := repo.BlameRevision(ctx, rev, file, start, end, extra...)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return exitcode.GitFailure
		}
		if err := writeVerbatim(stdout, out); err != nil {
			fmt.Fprintf(stderr, "rgit: cannot write: %v\n", err)
			return exitcode.GitFailure
		}
		return exitcode.Success
	})
}
