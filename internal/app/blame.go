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

const blameHelp = `usage: rgit blame FILE:SYMBOL... [--source <rev>] [--follow-rename] [git blame flags]

git blame limited to each symbol's own lines, read from the worktree (HEAD if the file is gone).

--source <rev>    resolve and blame <rev>:FILE instead
--follow-rename   follow the symbol through renames, committed versions only
-p, --porcelain   git's porcelain format

Forwarded to git: --line-porcelain -w -M[N] -C[N] -e -s -l -t -f -n -c --root --date=FORMAT
--since=DATE --ignore-rev REV --ignore-revs-file FILE

Exit: 3 symbol not found, 4 ambiguous, 9 no grammar for the language, 128 unknown revision.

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
