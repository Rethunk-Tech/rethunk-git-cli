package diff

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/cli"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// sideKind is which of the three places a file's content for one side of a
// comparison comes from.
type sideKind int

const (
	sideWorktree sideKind = iota
	sideIndex
	sideRev
)

// contentSide is one endpoint of a diff comparison — worktree, index, or a
// specific revision — abstracting over docs/USAGE.md § Diff scope's four
// scopes so the rest of this package reads and stats a path without caring
// which scope produced it.
type contentSide struct {
	kind sideKind
	rev  string // meaningful only when kind == sideRev
}

func worktreeSide() contentSide      { return contentSide{kind: sideWorktree} }
func indexSide() contentSide         { return contentSide{kind: sideIndex} }
func revSide(rev string) contentSide { return contentSide{kind: sideRev, rev: rev} }

// read returns path's content on this side. exists is false when the side
// simply has no such path — new-in-this-diff and deleted-in-this-diff are
// both ordinary outcomes here, not errors, matching gitx.CatFile's own
// convention.
//
// cache, when non-nil, is checked before falling back to a live CatFile
// call — blobCache's own doc comment explains why a miss is a fallback and
// never an error: a cache built from the same (side, path) pairs the
// caller is about to read misses only when that invariant does not hold,
// which is a caller bug to surface as a wrong answer, not a panic.
func (s contentSide) read(ctx context.Context, repo *gitx.Repo, root, path string, cache *blobCache) (content []byte, exists bool, err error) {
	content, exists, _, err = s.readBounded(ctx, repo, root, path, cache)
	return content, exists, err
}

// readBounded is read with gitx.BatchCatFileMaxBlob's cap reported rather
// than hidden: tooLarge means the side exists but is bigger than a batched
// read materializes, so the caller must fall back to a file-level answer
// instead of treating the empty content as the file's real bytes. The
// uncapped sides (a worktree read, a promisor retry through CatFile) are never
// too large, so a caller that only ever sees those can ignore the flag.
func (s contentSide) readBounded(ctx context.Context, repo *gitx.Repo, root, path string, cache *blobCache) (content []byte, exists, tooLarge bool, err error) {
	switch s.kind {
	case sideWorktree:
		content, exists, err = readWorktreeClean(ctx, repo, root, path)
		return content, exists, false, err
	case sideIndex:
		// CatFile builds rev+":"+path; an empty rev yields ":path", which
		// git reads as the index's stage-0 entry.
		var unmerged bool
		if cache != nil && cache.unmerged != nil {
			unmerged = cache.unmerged[path]
		} else {
			var err error
			if unmerged, err = repo.IsUnmerged(ctx, path); err != nil {
				return nil, false, false, err
			}
		}
		if unmerged {
			content, exists, err = util.ReadFileIfExists(root, path)
			return content, exists, false, err
		}
		if res, ok := cache.lookup("", path); ok {
			return res.Content, res.Exists, res.TooLarge, nil
		}
		content, exists, err = repo.CatFile(ctx, "", path)
		return content, exists, false, err
	case sideRev:
		if cache != nil {
			if res, ok := cache.lookup(s.rev, path); ok {
				return res.Content, res.Exists, res.TooLarge, nil
			}
		}
		content, exists, err = repo.CatFile(ctx, s.rev, path)
		return content, exists, false, err
	}
	return nil, false, false, fmt.Errorf("diff: unknown content side kind %d", s.kind)
}

// isLink reports whether path is a symlink on this side: an Lstat for the
// worktree (a read would follow the target, possibly out of the repo or into
// a directory), mode 120000 for a git-backed side.
//
// known is the mode git's raw diff record already gave for this side, or ""
// when there is none and the tree has to be asked.
func (s contentSide) isLink(ctx context.Context, repo *gitx.Repo, root, path, known string) (bool, error) {
	if s.kind == sideWorktree {
		fi, err := os.Lstat(filepath.Join(root, path))
		return err == nil && fi.Mode()&os.ModeSymlink != 0, nil
	}
	mode, found, err := s.modeOr(ctx, repo, root, path, known)
	return found && mode == "120000", err
}

// absentMode is the raw diff record's mode for a side with no entry;
// gitlinkMode is a submodule's, which has a commit and no blob.
const (
	absentMode  = "000000"
	gitlinkMode = "160000"
)

// modeOr is mode answered from a raw diff record's mode when the record has
// one. The worktree side always stats: a raw record reports the index mode
// there when core.fileMode is off.
func (s contentSide) modeOr(ctx context.Context, repo *gitx.Repo, root, path, known string) (mode string, found bool, err error) {
	if known != "" && s.kind != sideWorktree {
		return known, known != absentMode, nil
	}
	return s.mode(ctx, repo, root, path)
}

// zeroCountReport is buildFileReport's answer for a numstat entry with no
// line change: a mode change, a move, or an empty file appearing or
// disappearing.
func zeroCountReport(ctx context.Context, repo *gitx.Repo, root string, scope Scope, oldPath, newPath string, e gitx.NumstatEntry) (*FileReport, error) {
	// A gitlink naming the same commit on both sides is listed only because
	// the submodule's own worktree is dirty. Its directory mode is not a mode
	// change, and the parent has nothing to commit for it.
	if e.OldMode == gitlinkMode && e.NewMode == gitlinkMode && e.SameObject {
		return &FileReport{Path: newPath, Rows: []Row{{Status: StatusSubmodule, Added: "0", Deleted: "0"}}}, nil
	}
	oldMode, oldFound, err := scope.Old.modeOr(ctx, repo, root, oldPath, e.OldMode)
	if err != nil {
		return nil, err
	}
	newMode, newFound, err := scope.New.modeOr(ctx, repo, root, newPath, e.NewMode)
	if err != nil {
		return nil, err
	}
	if oldFound && newFound && oldMode != newMode {
		note := formatModeNote(oldMode, oldFound, newMode, newFound)
		return &FileReport{Path: newPath, Rows: []Row{{Status: StatusMode, Added: "0", Deleted: "0", ModeNote: note}}}, nil
	}
	// A whole-file move (git's numstat names both sides, a pure rename
	// carries no line change) or an empty file appearing or disappearing has
	// no content to attribute by symbol and is not a mode change. It keeps a
	// row of its own at its new path, the path git's listing reports it under.
	status := StatusMod
	if !newFound {
		status = StatusDeleted
	}
	return &FileReport{Path: newPath, Rows: []Row{{Status: status, Added: "0", Deleted: "0"}}}, nil
}

// noSymbolsReport is the one-row answer for a file with no per-symbol
// attribution: git's own counts.
func noSymbolsReport(path, added, deleted string) *FileReport {
	return &FileReport{Path: path, Rows: []Row{{Status: StatusNoSymbols, Added: added, Deleted: deleted}}}
}

func eitherSideIsLink(ctx context.Context, repo *gitx.Repo, root string, scope Scope, oldPath, newPath string, e gitx.NumstatEntry) (bool, error) {
	if link, err := scope.Old.isLink(ctx, repo, root, oldPath, e.OldMode); err != nil || link {
		return link, err
	}
	return scope.New.isLink(ctx, repo, root, newPath, e.NewMode)
}

// readWorktreeClean reads path from the worktree with the CRLF-to-LF
// conversion git applies before comparing it to a blob, so a CRLF checkout
// does not show every line as changed.
func readWorktreeClean(ctx context.Context, repo *gitx.Repo, root, path string) ([]byte, bool, error) {
	content, exists, err := util.ReadFileIfExists(root, path)
	if err != nil || !bytes.Contains(content, []byte("\r\n")) || util.LooksBinary(content) {
		return content, exists, err
	}
	clean, err := repo.CleansCRLF(ctx, path)
	if err != nil || !clean {
		return content, exists, err
	}
	return bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n")), exists, nil
}

// mode returns the git file mode recorded for path on this side, for
// StatusMode rendering. found mirrors read's "no such path" convention.
func (s contentSide) mode(ctx context.Context, repo *gitx.Repo, root, path string) (mode string, found bool, err error) {
	switch s.kind {
	case sideWorktree:
		return worktreeMode(root, path)
	case sideIndex:
		return repo.LsFilesStage(ctx, path)
	case sideRev:
		entry, found, err := repo.LsTree(ctx, s.rev, path)
		if err != nil || !found {
			return "", found, err
		}
		return entry.Mode, true, nil
	}
	return "", false, fmt.Errorf("diff: unknown content side kind %d", s.kind)
}

// worktreeMode is contentSide.mode's worktree branch: OpenRoot so a symlink
// that climbs out of root is refused the same way ReadFileIfExists already
// refuses it, instead of os.Stat following the escape and reporting an
// outside file's mode.
func worktreeMode(rootDir, path string) (mode string, found bool, err error) {
	err = util.InRoot(rootDir, func(root *os.Root) error {
		info, serr := root.Stat(path)
		if serr != nil {
			if os.IsNotExist(serr) {
				return nil
			}
			return serr
		}
		mode, found = util.GitFileMode(info), true
		return nil
	})
	return mode, found, err
}

// blobCache holds every git-backed blob buildFileReport's own per-file loop
// (run.go) is about to read, fetched once up front through
// gitx.Repo.BatchCatFile instead of one `git cat-file` subprocess per file
// per side -- the batching internal/gitx.BatchCatFile's own doc comment
// describes, applied here at the one call site that reads N files in a
// loop. Keyed by rev+":"+path, the identical string CatFile itself builds,
// so sideIndex's own empty rev ("" -> ":path") and sideRev(rev)'s explicit
// one never collide.
//
// A cache miss is never an error: prefetchBlobs only ever populates it from
// the exact (side, path) pairs the same invocation is about to read, so a
// miss reaching contentSide.read's fallback would mean prefetchBlobs and
// the file loop disagreed about which paths matter -- a bug to keep
// contentSide.read's live CatFile fallback available for, not a state this
// cache needs to guard against with its own error path.
type blobCache struct {
	byKey map[string]gitx.BatchCatFileResult
	// unmerged is the index's unmerged paths, listed once (unmergedFor).
	unmerged map[string]bool
}

func blobCacheKey(rev, path string) string { return rev + ":" + path }

func (c *blobCache) lookup(rev, path string) (gitx.BatchCatFileResult, bool) {
	if c == nil {
		return gitx.BatchCatFileResult{}, false
	}
	res, ok := c.byKey[blobCacheKey(rev, path)]
	return res, ok
}

// unmergedFor lists the index's unmerged paths for a scope that reads the
// index or the worktree, none for a rev-to-rev one.
func unmergedFor(ctx context.Context, repo *gitx.Repo, scope Scope) (map[string]bool, error) {
	if scope.Old.kind == sideRev && scope.New.kind == sideRev {
		return map[string]bool{}, nil
	}
	return repo.UnmergedPaths(ctx)
}

// entryPaths is a numstat entry's path on each side: a rename's two names
// differ, every other change has the one.
func entryPaths(e gitx.NumstatEntry) (oldPath, newPath string) {
	if e.OldPath == "" {
		return e.Path, e.Path
	}
	return e.OldPath, e.Path
}

// prefetchBlobs batches every git-backed read buildFileReport is about to
// make for entries: scope.Old and scope.New of each, skipping sideWorktree
// (a local file, never a subprocess) and every entry buildFileReport answers
// without content. git's "-"/"-" counts are its answer that a file is binary
// and "0"/"0" that no line changed, so reading those blobs is pure cost: a
// repo whose only change is a 300 MB binary would pull it into memory to
// throw it away.
//
// A side the raw record already says has no blob (no entry, or a gitlink) is
// cached as absent without being requested: a --batch miss costs BatchCatFile
// one tree lookup to rule out an unfetched promisor object.
func prefetchBlobs(ctx context.Context, repo *gitx.Repo, scope Scope, unmerged map[string]bool, entries []gitx.NumstatEntry) (*blobCache, error) {
	var requests []gitx.BatchCatFileRequest
	byKey := map[string]gitx.BatchCatFileResult{}
	for _, e := range entries {
		requests = append(requests, blobRequests(scope, e, func(rev, path string) {
			byKey[blobCacheKey(rev, path)] = gitx.BatchCatFileResult{}
		})...)
	}
	results, err := repo.BatchCatFile(ctx, requests)
	if err != nil {
		return nil, err
	}
	for i, req := range requests {
		byKey[blobCacheKey(req.Rev, req.Path)] = results[i]
	}
	return &blobCache{byKey: byKey, unmerged: unmerged}, nil
}

// blobRequests is prefetchBlobs' rule for one entry: the blobs to request,
// with absent called for each side known to have none.
func blobRequests(scope Scope, e gitx.NumstatEntry, absent func(rev, path string)) []gitx.BatchCatFileRequest {
	if (e.Added == "-" && e.Deleted == "-") || (e.Added == "0" && e.Deleted == "0") {
		return nil
	}
	var requests []gitx.BatchCatFileRequest
	addSide := func(s contentSide, path, mode string) {
		if s.kind == sideWorktree {
			return
		}
		// rev is "" for the index side, which is how CatFile names it too.
		if mode == absentMode || mode == gitlinkMode {
			absent(s.rev, path)
			return
		}
		requests = append(requests, gitx.BatchCatFileRequest{Rev: s.rev, Path: path})
	}
	oldPath, newPath := entryPaths(e)
	addSide(scope.Old, oldPath, e.OldMode)
	addSide(scope.New, newPath, e.NewMode)
	return requests
}

// blobWindows splits entries into runs whose prefetched blobs total at most
// budget bytes, so memory follows the budget and not the size of the diff.
// An entry larger than the budget is a window of its own. Sizes cost one
// `git cat-file --batch-check`, skipped when even blobs at the per-blob cap
// could not pass the budget.
func blobWindows(ctx context.Context, repo *gitx.Repo, scope Scope, entries []gitx.NumstatEntry, budget int64) ([][]gitx.NumstatEntry, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	var requests []gitx.BatchCatFileRequest
	perEntry := make([]int, len(entries))
	for i, e := range entries {
		reqs := blobRequests(scope, e, func(string, string) {})
		perEntry[i] = len(reqs)
		requests = append(requests, reqs...)
	}
	if int64(len(requests))*gitx.BatchCatFileMaxBlob <= budget {
		return [][]gitx.NumstatEntry{entries}, nil
	}
	sizes, err := repo.BatchCheckSizes(ctx, requests)
	if err != nil {
		return nil, err
	}
	var windows [][]gitx.NumstatEntry
	start, next := 0, 0
	var held int64
	for i := range entries {
		var cost int64
		for range perEntry[i] {
			// A blob past the cap is discarded by BatchCatFile, never held.
			if sizes[next] <= gitx.BatchCatFileMaxBlob {
				cost += sizes[next]
			}
			next++
		}
		if i > start && held+cost > budget {
			windows = append(windows, entries[start:i])
			start, held = i, 0
		}
		held += cost
	}
	return append(windows, entries[start:]), nil
}

// Scope is one resolved rgit diff scope: the two sides to compare for
// symbol-level content, the extra arguments that select the identical
// comparison in `git diff --numstat`, and whether untracked files belong in
// the result.
type Scope struct {
	Old, New         contentSide
	NumstatArgs      []string
	IncludeUntracked bool
}

// ResolveScope implements docs/USAGE.md § Diff scope's four scopes plus the
// two extra positional-revision forms plain `git diff` itself accepts (one
// bare revision against the worktree, two revisions against each other) —
// both reachable once cli.ClassifyArgs's rule 3 has classified a positional
// as KindRevision.
func ResolveScope(ctx context.Context, repo *gitx.Repo, opts Options) (Scope, error) {
	rangeToken := opts.RangeFlag
	if opts.PositionalRange != "" {
		if rangeToken != "" {
			return Scope{}, &UsageError{Msg: "--range and a positional revision range are mutually exclusive"}
		}
		rangeToken = opts.PositionalRange
	}
	if strings.HasPrefix(rangeToken, "-") {
		// A revision never begins with "-"; git would read one as an option
		// instead, and `git diff`'s own options include --output (writes the
		// diff over any file named) and --ext-diff (runs a configured
		// command). A read-only report must refuse the value rather than
		// hand it to git's parser.
		return Scope{}, &UsageError{Msg: fmt.Sprintf("revision range %q must not begin with \"-\"", rangeToken)}
	}

	hasRevArgs := rangeToken != "" || len(opts.Revisions) > 0
	if (opts.Staged || opts.Unstaged) && hasRevArgs {
		return Scope{}, &UsageError{Msg: "--staged/--unstaged and a revision range are mutually exclusive"}
	}
	if len(opts.RevPaths) == 2 && (opts.Staged || opts.Unstaged || hasRevArgs || len(opts.Files) > 0) {
		return Scope{}, &UsageError{Msg: "a two-blob \"A:f.go B:f.go\" scope is exclusive of every other scope selector and pathspec"}
	}

	switch {
	case len(opts.RevPaths) == 2:
		return resolveRevPathScope(opts.RevPaths[0], opts.RevPaths[1]), nil
	case opts.Staged:
		// The old side is HEAD, or the empty tree on an unborn branch: on a
		// branch with no commit yet, HEAD names no object at all, so asking
		// git to read it failed the whole report with git's own 128 --
		// where plain `git diff --staged` compares against the empty tree
		// and succeeds.
		base, err := repo.CommittableBase(ctx)
		if err != nil {
			return Scope{}, err
		}
		return Scope{Old: revSide(base), New: indexSide(), NumstatArgs: []string{"--staged"}}, nil
	case opts.Unstaged:
		return Scope{Old: indexSide(), New: worktreeSide()}, nil
	case rangeToken != "":
		return resolveRangeScope(ctx, repo, rangeToken)
	case len(opts.Revisions) == 1:
		r := opts.Revisions[0]
		return Scope{Old: revSide(r), New: worktreeSide(), NumstatArgs: []string{r}}, nil
	case len(opts.Revisions) == 2:
		a, b := opts.Revisions[0], opts.Revisions[1]
		return Scope{Old: revSide(a), New: revSide(b), NumstatArgs: []string{a, b}}, nil
	case len(opts.Revisions) > 2:
		return Scope{}, &UsageError{Msg: "at most two revision arguments are accepted"}
	default:
		base := opts.Base
		if base == "" {
			var err error
			base, err = repo.CommittableBase(ctx)
			if err != nil {
				return Scope{}, err
			}
		}
		return Scope{Old: revSide(base), New: worktreeSide(), NumstatArgs: []string{base}, IncludeUntracked: true}, nil
	}
}

// resolveRevPathScope builds the two-blob "A:f.go B:f.go" scope from a
// pair BucketClassified already verified name the identical path.
// NumstatArgs passes both blob refs straight through to `git diff
// --numstat`, which accepts them exactly like any other two comparison
// endpoints and reports one ordinary numstat row for the path -- no
// synthetic file key needed, since the path itself is already the row's
// own key. contentSide's existing revSide covers reading each side's blob
// (CatFile(rev, path)), so the rest of Run needs no changes at all to
// attribute this scope by symbol the same way any other does.
func resolveRevPathScope(a, b cli.RevPath) Scope {
	return Scope{
		Old:         revSide(a.Rev),
		New:         revSide(b.Rev),
		NumstatArgs: []string{a.Rev + ":" + a.Path, b.Rev + ":" + b.Path},
	}
}

// resolveRangeScope splits a "A..B" or "A...B" positional. The three-dot
// form's old-side content endpoint is the merge base, not A itself — git's
// own `--numstat A...B` already gets this right for the file-level totals,
// but per-symbol content diffing needs an actual revision to read, so the
// merge base has to be resolved explicitly.
func resolveRangeScope(ctx context.Context, repo *gitx.Repo, rangeToken string) (Scope, error) {
	// Check the ends first so an unknown revision is reported as one line,
	// not as the git invocation that failed on it.
	ends := RangeEnds(rangeToken)
	if len(ends) == 0 {
		ends = []string{rangeToken}
	}
	for _, e := range ends {
		if e == "" {
			continue
		}
		if _, ok, err := repo.RevParseVerify(ctx, e); err != nil {
			return Scope{}, err
		} else if !ok {
			return Scope{}, &RangeError{Token: rangeToken}
		}
	}
	if a, b, ok := strings.Cut(rangeToken, "..."); ok {
		if a == "" {
			a = "HEAD"
		}
		if b == "" {
			b = "HEAD"
		}
		base, ok, err := repo.MergeBase(ctx, a, b)
		if err != nil {
			return Scope{}, err
		}
		if !ok {
			return Scope{}, &UsageError{Msg: fmt.Sprintf("no merge base between %q and %q", a, b)}
		}
		return Scope{Old: revSide(base), New: revSide(b), NumstatArgs: []string{rangeToken}}, nil
	}
	if a, b, ok := strings.Cut(rangeToken, ".."); ok {
		if a == "" {
			a = "HEAD"
		}
		if b == "" {
			b = "HEAD"
		}
		return Scope{Old: revSide(a), New: revSide(b), NumstatArgs: []string{rangeToken}}, nil
	}
	// --range's explicit form accepts a single revision with no "..", same
	// as a bare positional revision would.
	return Scope{Old: revSide(rangeToken), New: worktreeSide(), NumstatArgs: []string{rangeToken}}, nil
}

// anchorFileExists reports whether a is FILE:NAME for an existing FILE, with the
// same last-colon-leftward walk as the classifier's anchor rule.
func anchorFileExists(ctx context.Context, a string, paths *cli.GitPathChecker) (bool, error) {
	for idx := strings.LastIndexByte(a, ':'); idx > 0; idx = strings.LastIndexByte(a[:idx], ':') {
		if idx >= len(a)-1 {
			continue
		}
		if ok, err := paths.ExistsInWorktreeOrHEAD(ctx, a[:idx]); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// ExtractRangeToken pulls a bare ".."/"..." shaped revision-range
// positional out of args before cli.ClassifyArgs sees it: rule 3 verifies
// via `git rev-parse --verify`, which names exactly one object and fails
// outright on range syntax (exit 1, even though it echoes both endpoints
// to stdout) — so a range token would otherwise fall through every rule to
// an unresolvable-argument error instead of selecting a scope.
//
// Only a token with no existing worktree, index, or HEAD path of that exact
// name is treated as a range: git forbids ".." in ref names, but a legitimate
// relative pathspec like "../shared/util.go" also contains "..", and path
// existence must win over the heuristic.
func ExtractRangeToken(ctx context.Context, args []string, paths *cli.GitPathChecker) (token string, rest []string, err error) {
	dashAt := -1
	for i, a := range args {
		if a == "--" {
			dashAt = i
			break
		}
	}
	limit := len(args)
	if dashAt >= 0 {
		limit = dashAt
	}

	found := -1
	var foundToken string
	for i := 0; i < limit; i++ {
		a := args[i]
		if strings.HasPrefix(a, ":") || !strings.Contains(a, "..") {
			continue
		}
		exists, perr := paths.ExistsInWorktreeOrHEAD(ctx, a)
		if perr != nil {
			return "", nil, perr
		}
		if !exists {
			exists, perr = anchorFileExists(ctx, a, paths)
			if perr != nil {
				return "", nil, perr
			}
		}
		if exists {
			continue
		}
		if found >= 0 {
			// A path that exists only in the other candidate's range ends is a
			// pathspec, so whichever of the two names such a path is not the range.
			paths.ExtraRevs = append(paths.ExtraRevs, RangeEnds(a)...)
			earlierIsPath, perr := paths.ExistsInWorktreeOrHEAD(ctx, foundToken)
			if perr != nil {
				return "", nil, perr
			}
			if earlierIsPath {
				found = i
				foundToken = a
				continue
			}
			return "", nil, &UsageError{Msg: fmt.Sprintf("multiple revision-range-shaped arguments given: %q and %q", foundToken, a)}
		}
		found = i
		foundToken = a
		paths.ExtraRevs = append(paths.ExtraRevs, RangeEnds(a)...)
	}
	if found < 0 {
		return "", args, nil
	}

	rest = make([]string, 0, len(args)-1)
	rest = append(rest, args[:found]...)
	rest = append(rest, args[found+1:]...)
	return foundToken, rest, nil
}

// RangeEnds splits "A..B" or "A...B" into its two revisions, or returns a
// lone revision as is.
func RangeEnds(token string) []string {
	if a, b, ok := strings.Cut(token, "..."); ok {
		return []string{a, b}
	}
	if a, b, ok := strings.Cut(token, ".."); ok {
		return []string{a, b}
	}
	return []string{token}
}

// RangeError is a revision range naming a revision git does not know.
type RangeError struct{ Token string }

func (e *RangeError) Error() string { return "not a valid revision range: " + e.Token }
