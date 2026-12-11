// Package app implements the `rgit show FILE:SYMBOL...` command surface: each named symbol's own
// bytes, verbatim, at the worktree or at a revision. It is a thin caller over
// the same anchor resolution blame and log use -- no new resolution
// machinery, and nothing is written. The extent it prints is byte-for-byte
// the extent commit would splice, which is the point: reading a symbol and
// staging it must never disagree about where it starts and ends.
package app

import (
	"context"
	"fmt"
	"io"

	diffpkg "github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

const showHelp = `usage: rgit show FILE:SYMBOL... [--source <rev>] [--follow-rename] [--porcelain]

Print each named symbol's own bytes -- exactly the extent the anchor resolves
to, with no trailing newline the file did not already carry.

--source <rev>  Read <rev>:FILE instead of the worktree, the only way to read
                a symbol as of a tag, branch, or commit. FILE is the path's
                current name. Combined with --follow-rename, the walk starts
                at <rev> and still re-resolves at each later rename boundary.
--follow-rename Re-resolves the symbol at each rename boundary and prints its
                bytes from the oldest path segment. With no rename, reads the
                committed blob rather than a dirty worktree. A plain path is
                refused (exit 129).
--porcelain     Frame every extent the way several are framed, so a script
                need not special-case an argument list that happens to hold
                one. Single-anchor and multi-anchor output are both framed;
                this is the machine-readable framing scripts should parse.

With one anchor and no --porcelain, stdout is those bytes and nothing else,
so it pipes. With several, each extent is framed by a header line
"FILE:ANCHOR<TAB>NBYTES" followed by exactly NBYTES bytes: a symbol's own text
can contain anything, including a line that looks like a header, so the length
is what makes the stream unambiguous rather than a delimiter that could
collide.

By default a symbol is read from the worktree file, falling back to its HEAD
blob when the worktree copy is gone -- the same source blame resolves against,
so what this prints is what commit would stage.

Every anchor is resolved before any byte is written, so a failure anywhere in
the list leaves stdout untouched rather than half a stream. An anchor that
does not resolve is exit 3 (or 4 if ambiguous, 9 if the language has no
grammar) -- never a silently widened whole-file dump.

Full reference: docs/USAGE.md
`

// runShow resolves every named anchor and writes their extents to stdout.
// It shares blame's and log's own arg loop rather than reaching for pflag,
// so every usage refusal -- a bare pathspec, a lone "--" -- is worded
// identically across all three.
func runShow(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	source := ""
	porcelain := false
	followRename := false
	positionals, code, done := parseAnchorCommandArgs("show", args,
		[]anchorCommandFlag{
			{tokens: []string{"--source"}, val: &source},
			{tokens: []string{"--porcelain"}, set: &porcelain},
			{tokens: []string{"--follow-rename"}, set: &followRename},
		},
		0, showHelp, stdout, stderr, false)
	if done {
		return code
	}
	// Resolved in full before anything is written, the same "resolve every
	// target before staging any" rule commit's own staging follows: a
	// half-written stream is worse than none, because a caller reading it
	// cannot tell a truncated extent from a complete one.
	fetch := showSource(source)
	if followRename && source == "" {
		fetch = showHeadSource()
	}
	extents := make([][]byte, 0, len(positionals))
	files := make([]string, 0, len(positionals))
	names := make([]string, 0, len(positionals))
	var opened *openedRepo
	defer func() { opened.closeFiles() }()
	for _, positional := range positionals {
		if opened == nil {
			var code exitcode.Code
			opened, code = openAnchorRepo(ctx, dir, stderr, "show", positional)
			if code != exitcode.Success {
				return code
			}
			opened.files = map[string]*anchorFile{}
		}
		repo, file, src, res, anchorName, code := resolveAnchorExtent(ctx, dir, stderr, opened, positional, source, "show", showHelp, fetch)
		if code != exitcode.Success {
			return code
		}
		warnIfOrdinalAnchor(stderr, file, anchorName, res)
		ext := src[res.Extent.Start:res.Extent.End]
		if followRename {
			startRev := "HEAD"
			if source != "" {
				startRev = source
			}
			ext, code = followRenameSymbol(ctx, repo, startRev, file, src, res, anchorName, stderr)
			if code != exitcode.Success {
				return code
			}
		}
		extents = append(extents, ext)
		files = append(files, file)
		names = append(names, anchorName)
	}

	framed := porcelain || len(extents) > 1
	for i, ext := range extents {
		// The header goes through the ordinary (control-stripped) writer: it
		// is a line of text, and a hostile path in it must not reach the
		// terminal as an escape sequence. The extent does not -- NBYTES
		// frames bytes rgit promised to write verbatim, so stripping one
		// would leave the count describing output that was never emitted and
		// push every later record out of frame. FILE is C-quoted so a
		// newline or leading quote cannot split the frame.
		if framed {
			fmt.Fprintf(stdout, "%s:%s\t%d\n", diffpkg.QuotePath(files[i]), names[i], len(ext))
		}
		if err := writeVerbatim(stdout, ext); err != nil {
			fmt.Fprintf(stderr, "rgit: cannot write: %v\n", err)
			return exitcode.GitFailure
		}
	}
	return exitcode.Success
}

// showHeadSource reads the HEAD blob only. Rename history is committed
// content: a dirty worktree must not supply the extent --follow-rename walks.
func showHeadSource() anchorSourceFunc {
	return func(ctx context.Context, repo *gitx.Repo, _, file string) ([]byte, string, bool, error) {
		blob, exists, err := repo.CatFile(ctx, "HEAD", file)
		if err != nil {
			return nil, "", false, err
		}
		if !exists {
			return nil, "has no HEAD history", false, nil
		}
		return blob, "", true, nil
	}
}

// followRenameSymbol walks file's rename history via gitx.FindRename and
// returns the symbol's bytes on the oldest path segment. Each boundary is
// one re-resolve against the pre-rename blob, the same segment walk blame
// and log use. With no rename, the HEAD extent the caller already resolved
// is returned unchanged.
func followRenameSymbol(ctx context.Context, repo *gitx.Repo, startRev, file string, src []byte, res *resolve.Resolution, anchorName string, stderr io.Writer) ([]byte, exitcode.Code) {
	var oldest []byte
	code := walkRenameSegments(ctx, repo, "show", startRev, file, anchorName, src, res, stderr, func(_, _ string, src []byte, res *resolve.Resolution, _ string, found bool) exitcode.Code {
		if !found {
			oldest = src[res.Extent.Start:res.Extent.End]
		}
		return exitcode.Success
	})
	return oldest, code
}

// showSource builds the anchorSourceFunc for one --source value: a revision's
// blob when given, otherwise the worktree with blame's own HEAD fallback.
//
// The revision itself was verified by resolveAnchorExtent before
// classification ran, so a typo'd --source is already an exit-128 refusal by
// the time this is reached; only the path's presence here is a question.
func showSource(source string) anchorSourceFunc {
	return func(ctx context.Context, repo *gitx.Repo, root, file string) ([]byte, string, bool, error) {
		if source != "" {
			blob, exists, err := repo.CatFile(ctx, source, file)
			if err != nil {
				return nil, "", false, err
			}
			if !exists {
				return nil, fmt.Sprintf("is absent at %s", source), false, nil
			}
			return blob, "", true, nil
		}
		blob, _, exists, err := readWorktreeOrHEAD(ctx, repo, root, file)
		if err != nil {
			return nil, "", false, err
		}
		if !exists {
			return nil, "is absent from the worktree and has no HEAD history", false, nil
		}
		return blob, "", true, nil
	}
}
