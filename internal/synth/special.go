package synth

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// PathError is a target refused before any resolution was attempted on it:
// a special path a symbol anchor cannot address (exit 10), a
// gitignored-and-untracked path (exit 7), or a symbol anchor naming a
// language with no grammar in this build (exit 9). See docs/CODES.md and
// docs/ANCHORS.md; Code is set to match directly rather than requiring
// callers to pattern-match text.
type PathError struct {
	Code   exitcode.Code
	Path   string
	Reason string
}

func (e *PathError) Error() string {
	return fmt.Sprintf("synth: %s: %s", e.Path, e.Reason)
}

// pathKind classifies what a path IS, independent of whether the caller
// named it with a symbol anchor or a plain pathspec.
type pathKind int

const (
	pathRegular pathKind = iota
	pathSymlink
	pathGitlink
	pathBinary
	pathUnmerged
	pathSkipWorktree
	pathAssumeUnchanged
)

// Origin is which store ClassifyAt asks: the worktree (Lstat, no follow),
// the index, or a revision tree. Diff uses each side's own origin;
// commit's classifyPath still prefers the worktree and falls back to HEAD.
type Origin int

const (
	OriginWorktree Origin = iota
	OriginIndex
	OriginRevision
)

func (k pathKind) IsSymlink() bool { return k == pathSymlink }

func (k pathKind) Refusal(path string) error { return refusalFor(path, k) }

// ClassifyPath is commit's kind: worktree Lstat first, HEAD tree if absent.
func ClassifyPath(ctx context.Context, repo *gitx.Repo, root, path string) (pathKind, error) {
	return classifyPath(ctx, repo, root, path)
}

// PathClassifier is ClassifyPath over one prefetched index listing, so
// classifying many paths costs two git spawns rather than two per path.
type PathClassifier struct {
	repo  *gitx.Repo
	root  string
	reads *planReads
}

// NewPathClassifier reads the unmerged set and the `ls-files -v` tags once.
// A failed read leaves that part to the per-path fallback.
func NewPathClassifier(ctx context.Context, repo *gitx.Repo, root string) *PathClassifier {
	reads := &planReads{}
	if unmerged, err := repo.UnmergedPaths(ctx); err == nil {
		reads.unmerged = unmerged
	}
	if tags, err := repo.AllIndexWorktreeTags(ctx); err == nil {
		reads.tags, reads.hasTags = tags, true
	}
	return &PathClassifier{repo: repo, root: root, reads: reads}
}

// Classify is ClassifyPath for path.
func (c *PathClassifier) Classify(ctx context.Context, path string) (pathKind, error) {
	return classifyPathWith(ctx, c.repo, c.root, path, c.reads)
}

// ClassifyAt reports kind from one origin only, so a worktree symlink is
// never read as its target and an index or revision 120000 is never
// mistaken for the worktree file.
func ClassifyAt(ctx context.Context, repo *gitx.Repo, root, path string, origin Origin, rev string) (pathKind, error) {
	switch origin {
	case OriginWorktree:
		return classifyWorktreeSide(root, path)
	case OriginIndex:
		return classifyIndexEntry(ctx, repo, path)
	case OriginRevision:
		if rev == "" {
			rev = "HEAD"
		}
		return classifyTreeEntry(ctx, repo, rev, path)
	default:
		return pathRegular, fmt.Errorf("synth: unknown path origin %d", origin)
	}
}

func classifyWorktreeSide(root, path string) (pathKind, error) {
	info, err := os.Lstat(filepath.Join(root, path))
	if err != nil {
		if os.IsNotExist(err) {
			return pathRegular, nil
		}
		return pathRegular, err
	}
	kind, _, err := classifyWorktreeEntry(root, path, info)
	return kind, err
}

func classifyIndexEntry(ctx context.Context, repo *gitx.Repo, path string) (pathKind, error) {
	unmerged, err := repo.IsUnmerged(ctx, path)
	if err != nil {
		return pathRegular, err
	}
	if unmerged {
		return pathUnmerged, nil
	}
	mode, found, err := repo.LsFilesStage(ctx, path)
	if err != nil {
		return pathRegular, err
	}
	if !found {
		return pathRegular, nil
	}
	switch mode {
	case "120000":
		return pathSymlink, nil
	case "160000":
		return pathGitlink, nil
	}
	sample, exists, err := repo.CatFileSample(ctx, "", path, util.BinarySampleLimit)
	if err != nil {
		return pathRegular, err
	}
	if exists && util.LooksBinary(sample) {
		return pathBinary, nil
	}
	return pathRegular, nil
}

// classifyPath determines a path's kind by preferring the worktree entry
// (Lstat, so a symlink is detected as itself rather than followed) and
// falling back to the HEAD tree entry when the worktree has nothing --
// the case docs/ANCHORS.md documents for "staging a symbol deletion from
// a deleted file". A path present in neither is reported pathRegular:
// classifyPath's job is refusing addressable-but-wrong-kind paths, not
// diagnosing "does not exist", which resolve.Resolve already does with
// the right exit code.
func classifyPath(ctx context.Context, repo *gitx.Repo, root, path string) (pathKind, error) {
	return classifyPathWith(ctx, repo, root, path, nil)
}

func classifyPathWith(ctx context.Context, repo *gitx.Repo, root, path string, reads *planReads) (pathKind, error) {
	unmerged, err := reads.isUnmerged(ctx, repo, path)
	if err != nil {
		return pathRegular, err
	}
	if unmerged {
		return pathUnmerged, nil
	}
	skip, assume, found, err := reads.worktreeBits(ctx, repo, path)
	if err != nil {
		return pathRegular, err
	}
	if found {
		switch {
		case skip:
			return pathSkipWorktree, nil
		case assume:
			return pathAssumeUnchanged, nil
		}
	}

	full := filepath.Join(root, path)
	info, statErr := os.Lstat(full)
	switch {
	case statErr == nil:
		kind, isDir, err := classifyWorktreeEntry(root, path, info)
		if err != nil || kind != pathRegular || !isDir {
			return kind, err
		}
		// A worktree directory with no ".git" inside it is not yet proof
		// there is no submodule here: an uninitialized (or since-deinited)
		// submodule is exactly this shape -- HEAD still records its gitlink,
		// but "git submodule update --init" was never run, so nothing
		// distinguishes it from an ordinary directory by Lstat alone.
		// Falling through to the same HEAD-tree-mode check the "absent from
		// the worktree entirely" branch below already does is what lets an
		// uninitialized submodule refuse a symbol anchor the same way an
		// initialized one does (exit 10), rather than falling all the way
		// through to a misleading "no grammar registered" (exit 9) once the
		// directory's own contents turn out unparseable.
		return classifyTreeEntry(ctx, repo, "HEAD", path)
	case !os.IsNotExist(statErr):
		return pathRegular, statErr
	}

	return classifyTreeEntry(ctx, repo, "HEAD", path)
}

// classifyTreeEntry is classifyPath's HEAD-tree fallback, shared by the
// "absent from the worktree entirely" path and the "worktree directory
// exists but isn't recognizably a submodule" path above -- both ultimately
// ask the identical question, "what does this revision's own tree say this
// path is", and must answer it identically.
func classifyTreeEntry(ctx context.Context, repo *gitx.Repo, rev, path string) (pathKind, error) {
	entry, found, err := repo.LsTreeTolerant(ctx, rev, path)
	if err != nil {
		return pathRegular, err
	}
	if !found {
		return pathRegular, nil
	}
	switch entry.Mode {
	case "120000":
		return pathSymlink, nil
	case "160000":
		return pathGitlink, nil
	}
	sample, exists, err := repo.CatFileSample(ctx, rev, path, util.BinarySampleLimit)
	if err != nil {
		return pathRegular, err
	}
	if exists && util.LooksBinary(sample) {
		return pathBinary, nil
	}
	return pathRegular, nil
}

func classifyWorktreeEntry(root, path string, info os.FileInfo) (kind pathKind, isDir bool, err error) {
	if info.Mode()&os.ModeSymlink != 0 {
		return pathSymlink, false, nil
	}
	if info.IsDir() {
		full := filepath.Join(root, path)
		if _, err := os.Stat(filepath.Join(full, ".git")); err == nil {
			return pathGitlink, true, nil
		}
		// Not recognizably a submodule by local shape alone -- classifyPath
		// still cross-checks HEAD's own tree mode before settling on
		// pathRegular (an uninitialized submodule is exactly this shape).
		return pathRegular, true, nil
	}
	binary, berr := util.LooksBinaryFile(root, path)
	if berr != nil {
		return pathRegular, false, berr
	}
	if binary {
		return pathBinary, false, nil
	}
	return pathRegular, false, nil
}

// refusalFor turns a non-regular pathKind into the PathError docs/ANCHORS.md
// specifies for a symbol anchor targeting it. Called only when a target
// is an anchor, not a bare pathspec -- those kinds stage just fine via
// plain `git add` (docs/ANCHORS.md § Paths that anchors cannot address).
func refusalFor(path string, kind pathKind) error {
	switch kind {
	case pathSymlink:
		return &PathError{Code: exitcode.SpecialPathRefused, Path: path, Reason: "symlink; name the path instead of a symbol"}
	case pathGitlink:
		return &PathError{Code: exitcode.SpecialPathRefused, Path: path, Reason: "submodule; name the path instead of a symbol"}
	case pathBinary:
		return &PathError{Code: exitcode.SpecialPathRefused, Path: path, Reason: "binary; name the path instead of a symbol"}
	case pathUnmerged:
		return &PathError{Code: exitcode.SpecialPathRefused, Path: path, Reason: "unmerged; name the path instead of a symbol"}
	case pathSkipWorktree:
		return &PathError{Code: exitcode.SpecialPathRefused, Path: path, Reason: "skip-worktree; name the path instead of a symbol"}
	case pathAssumeUnchanged:
		return &PathError{Code: exitcode.SpecialPathRefused, Path: path, Reason: "assume-unchanged; name the path instead of a symbol"}
	case pathRegular:
		return nil
	}
	return nil
}

// checkBelowSubmodule refuses a path inside a submodule: its files are the
// submodule's to commit, and git answers any question about them with a fatal
// "is in submodule". Only a directory holding its own .git costs a git call.
func checkBelowSubmodule(ctx context.Context, repo *gitx.Repo, root, path string) error {
	for i := strings.IndexByte(path, '/'); i >= 0; {
		dir := path[:i]
		if _, err := os.Lstat(filepath.Join(root, dir, ".git")); err == nil {
			mode, found, err := repo.LsFilesStage(ctx, dir)
			if err != nil {
				return err
			}
			if found && mode == "160000" {
				return &PathError{
					Code:   exitcode.SpecialPathRefused,
					Path:   path,
					Reason: fmt.Sprintf("inside submodule %s; run rgit -C %s commit %s", dir, dir, path[i+1:]),
				}
			}
		}
		next := strings.IndexByte(path[i+1:], '/')
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return nil
}

// checkGitignoreRefusal implements "gitignored and untracked" exit 7,
// matching plain `git add`'s own refusal (docs/ANCHORS.md). Already-
// tracked-but-now-ignored paths, including index-only entries (a common
// .gitignore edit after the fact), are not refused, exactly as git add itself
// does not refuse them.
func checkGitignoreRefusal(ctx context.Context, repo *gitx.Repo, path string, reads *planReads) error {
	ignored, err := reads.checkIgnore(ctx, repo, path)
	if err != nil {
		return err
	}
	if !ignored {
		return nil
	}

	_, found, err := repo.LsFilesStage(ctx, path)
	if err != nil {
		return err
	}
	if found {
		return nil
	}
	ignoreCase, err := repo.IgnoreCase(ctx)
	if err != nil {
		return err
	}
	if ignoreCase {
		_, found, err = repo.LsFilesStageFold(ctx, path)
		if err != nil {
			return err
		}
		if found {
			return nil
		}
	}

	_, tracked, err := repo.LsTreeTolerant(ctx, "HEAD", path)
	if err != nil {
		return err
	}
	if tracked {
		return nil
	}
	return &PathError{Code: exitcode.PathRefused, Path: path, Reason: "gitignored and untracked"}
}
