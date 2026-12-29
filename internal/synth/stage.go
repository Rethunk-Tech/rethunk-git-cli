package synth

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsp"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// SymbolTarget names one symbol anchor to stage within one file.
type SymbolTarget struct {
	Path   string
	Anchor string
}

// Target is one thing rgit commit was asked to stage. Exactly one of
// Pathspec or Symbol is meaningful: a plain path/pathspec is delegated
// straight to `git add`, never synthesized; a symbol anchor goes through
// blob synthesis (AGENTS.md's delegation boundary).
type Target struct {
	Pathspec string
	Symbol   SymbolTarget
}

// PathTarget wraps a plain pathspec.
func PathTarget(pathspec string) Target { return Target{Pathspec: pathspec} }

// AnchorTarget wraps a FILE:NAME symbol anchor.
func AnchorTarget(path, anchor string) Target {
	return Target{Symbol: SymbolTarget{Path: path, Anchor: anchor}}
}

// Outcome reports what resolving one Target found: real, uncommitted
// content worth staging, or an extent already byte-identical to HEAD --
// docs/USAGE.md § Targets with nothing to commit, which the caller turns
// into a per-target warning and the exit-11 rule.
type Outcome int

const (
	Staged Outcome = iota
	Unchanged
)

// TargetResult pairs a Target with what resolving it found, in the same
// order as the targets slice the caller passed to PlanStage or Stage.
type TargetResult struct {
	Target  Target
	Outcome Outcome

	// Added and Deleted are the line counts for this target's own extent,
	// so a --dry-run preview can report magnitude and not just names. They
	// come from the same counter `rgit diff` uses; a preview that disagreed
	// with the diff it previews would be worse than none. Both are zero for
	// a pathspec target these cover the whole path, matching what
	// `rgit diff` reports for a file with no addressable symbols.
	Added   int
	Deleted int

	// sepKey is the order key of a named top-level insert into a file with no base
	// blob; see freshInsertKey. Zero for every other row.
	sepKey uint

	// Path is the file this row reports on, and the label a caller sees.
	// For a symbol anchor it is the anchored file. For a pathspec it is
	// one of the files that pathspec stages -- a directory or glob
	// produces one result per file, so a listing breaks down the same way
	// `rgit diff` does rather than collapsing to a single total nobody can
	// act on. It falls back to the pathspec itself when nothing matched.
	//
	// Path and start order the results: alphabetical by file, then
	// ascending by position within it, matching `rgit diff` and `git
	// status`. Listing targets in the order the caller happened to name
	// them makes output unstable between runs and awkward to grep.
	Path  string
	start uint
}

// filePlan accumulates every resolved edit for one file, plus the source
// state classify needs to resolve further anchors against it.
type filePlan struct {
	path       string
	lang       resolve.Language
	headSrc    []byte
	headExists bool
	workSrc    []byte
	workExists bool
	// worktreeExists is the worktree copy specifically. Index-backed
	// current bytes still set workExists so anchors can resolve, but
	// resolveMode must not os.Stat a path that is only in the index.
	worktreeExists bool
	workOrder      []string // qualified anchor names in worktree declaration order
	ops            []editOp

	moves     map[string]diff.Move
	movesRead bool

	// headFile and workFile are the two sources parsed once and held open;
	// every anchor in this file resolves against them rather than re-parsing.
	// Either is nil when that side has no such file. close() releases both.
	headFile  *resolve.File
	workFile  *resolve.File
	escalated []string // member anchors widened to their enclosing container

	// pendingCrossCheck accumulates every worktree resolution classify
	// resolved for this file that still needs verifying against a live
	// language server (deferCrossCheck). crossCheckPending drains it in one
	// batched query per file instead of classify dialing once per anchor --
	// N documentSymbol round trips for N anchors in one file.
	pendingCrossCheck []*resolve.Resolution

	// declsByExtent holds each side's declaration table keyed by extent, so
	// sharedExtentNames lists a file's declarations once, not once per anchor.
	declsByExtent map[*resolve.File]map[resolve.Extent][]string
}

// Plan is a resolved, not-yet-applied stage: every target has been
// classified and cross-checked -- a pure read -- but nothing has touched
// the git index or written an object yet. A caller that needs to inspect
// what resolution found before writing anything at all (rgit commit's
// --dry-run, and its "every named target already matches HEAD" exit-11
// rule) reads the fields below, decides, and calls Apply second.
type Plan struct {
	pathspecs []string
	// trackedSpecs are directory and glob pathspecs, which stage tracked files only.
	trackedSpecs []string
	files        []*filePlan
	base         string // revision symbols are spliced into; "" is the index

	// Results reports what resolution found for each target, in the order
	// PlanStage received them.
	Results []TargetResult

	// TSOnly reports whether any anchor degraded to tree-sitter-only
	// resolution because no live language server answered in time for its
	// cross-check -- normal, not an error, but the
	// caller's job to announce once on stderr.
	TSOnly bool

	// Preamble lists files whose @header/@imports were staged for them
	// because the file is new -- docs/ANCHORS.md's "both are staged
	// automatically for an untracked file", without which the synthesized
	// blob is a bare function body with no package clause. Ordinals lists
	// anchors that resolved by position ("init#2") rather than by a unique
	// or container-qualified name, a last resort because an inserted symbol
	// repoints it. Escalated lists member anchors widened to their
	// enclosing container because HEAD has neither -- a method cannot be
	// added to a class that does not exist yet. All three are the caller's
	// to announce on stderr; synth writes to no stream of its own.
	Preamble  []string
	Ordinals  []string
	Escalated []string

	// CountingWarnings holds one message per pathspec whose --dry-run line
	// counts could not be fully computed. The commit itself does not
	// depend on them -- Apply stages a pathspec via plain `git add`
	// regardless -- so a counting failure never fails the plan; it would
	// only make a preview understate its own totals with nothing to say
	// so, which is what this exists to prevent. It also carries importNotices'
	// messages, which the caller prints the same way.
	CountingWarnings []string
}

// PlanStage resolves every target against repo's worktree (root) and HEAD
// without writing anything -- the pure read that must succeed for all of
// them before Apply writes any synthesized blob, so a failure leaves the
// index exactly as found (AGENTS.md's invariant table). A caller that never calls the returned Plan's Apply (a
// --dry-run preview, or the "nothing to commit" exit-11 case) never touches
// the index at all.
func PlanStage(ctx context.Context, repo *gitx.Repo, root string, targets []Target) (*Plan, error) {
	return planStage(ctx, repo, root, targets, "HEAD")
}

// PlanStageOnIndex is PlanStage for staging into the real index (`-i`,
// `--stage-only`): symbols are spliced into each file's stage-0 blob, so work
// already staged in the same file survives.
func PlanStageOnIndex(ctx context.Context, repo *gitx.Repo, root string, targets []Target) (*Plan, error) {
	return planStage(ctx, repo, root, targets, "")
}

func planStage(ctx context.Context, repo *gitx.Repo, root string, targets []Target, base string) (*Plan, error) {
	plan := &Plan{base: base}
	byPath := map[string]*filePlan{}
	// Anchors the caller named per path, so the new-file preamble pass below
	// does not stage a second copy of one they asked for themselves.
	named := map[string]map[string]bool{}

	// sess is created lazily, on the first symbol target: a pathspec-only
	// commit never resolves an anchor, so it never needs a language server.
	// lsp.Session's own Dial and Close are both nil-receiver safe, so a
	// plan that never assigns sess still cleans up correctly, and a dial
	// failure partway through a multi-target plan still closes whatever
	// was already cached before returning.
	var sess *lsp.Session
	// A closure, not defer sess.Close(): the latter binds the receiver at
	// this defer statement, which is nil here -- a symbol target reassigns
	// sess below, and the deferred call must see that assignment.
	defer func() { sess.Close() }()
	// The trees are needed only while resolving; apply works from the byte
	// offsets and text the plan already holds.
	defer func() {
		for _, fp := range plan.files {
			fp.close()
		}
	}()

	reads := prefetchPlanReads(ctx, repo, targets, base)
	for _, t := range targets {
		if t.Pathspec != "" {
			if err := plan.planPathspec(ctx, repo, root, t, reads); err != nil {
				return nil, err
			}
			continue
		}

		fp, err := plan.symbolFile(ctx, repo, root, t.Symbol.Path, byPath, reads)
		if err != nil {
			return nil, err
		}
		if sess == nil {
			sess = lsp.NewSession()
		}
		if err := plan.planSymbol(fp, t, named); err != nil {
			return nil, err
		}
	}

	if err := plan.finishFiles(ctx, named, sess, root); err != nil {
		return nil, err
	}

	plan.countFreshFileSeparators()
	if err := plan.markNormalizedUnchanged(ctx, repo); err != nil {
		return nil, err
	}
	sortResults(plan.Results)
	return plan, nil
}

// freshInsertKey orders the top-level inserts that build a file with no base
// blob (0 means the op is not one; keys are offset by one to keep 0 free).
func freshInsertKey(fp *filePlan, op editOp) uint {
	if op.kind != editInsert || op.member || len(fp.headSrc) > 0 {
		return 0
	}
	if op.wend != 0 {
		return op.wstart + 1
	}
	return uint(op.seq) + 1
}

// countFreshFileSeparators gives every top-level insert into a file with no base
// blob except the first the blank line spliceInsert writes before it, which is
// the line `rgit diff` attributes to that symbol.
func (p *Plan) countFreshFileSeparators() {
	first := map[string]uint{}
	for _, r := range p.Results {
		if r.sepKey != 0 && (first[r.Path] == 0 || r.sepKey < first[r.Path]) {
			first[r.Path] = r.sepKey
		}
	}
	for i := range p.Results {
		if r := &p.Results[i]; r.sepKey != 0 && r.sepKey != first[r.Path] {
			r.Added++
		}
	}
}

// markNormalizedUnchanged turns a file's results into Unchanged when its
// synthesized blob, once git's clean filters ran (eol=crlf, autocrlf), is the
// base blob: the worktree differs from it only in line endings.
func (p *Plan) markNormalizedUnchanged(ctx context.Context, repo *gitx.Repo) error {
	for _, fp := range p.files {
		if !fp.headExists || !fp.worktreeExists {
			continue
		}
		content := inheritEOF(fp, applyEdits(fp.headSrc, fp.ops))
		if bytes.Equal(content, fp.headSrc) || !bytes.Contains(content, []byte{'\r'}) {
			continue
		}
		got, err := repo.HashObject(ctx, fp.path, content)
		if err != nil {
			return err
		}
		want, err := repo.HashObject(ctx, fp.path, fp.headSrc)
		if err != nil {
			return err
		}
		if got != want {
			continue
		}
		for i := range p.Results {
			if r := &p.Results[i]; r.Target.Symbol.Path == fp.path {
				r.Outcome, r.Added, r.Deleted = Unchanged, 0, 0
			}
		}
	}
	return nil
}

// warnDirtySubmodule says where the changes of an unchanged submodule target
// are: uncommitted in its own worktree, which only a commit inside it stages.
func (p *Plan) warnDirtySubmodule(ctx context.Context, repo *gitx.Repo, root, path, gitSpec string) {
	if _, err := os.Lstat(filepath.Join(root, path, ".git")); err != nil {
		return
	}
	if dirty, _ := repo.DiffNumstat(ctx, "--", gitSpec); len(dirty) > 0 {
		p.CountingWarnings = append(p.CountingWarnings,
			fmt.Sprintf("%s: submodule has uncommitted changes; commit inside %s", path, path))
	}
}

func (p *Plan) planPathspec(ctx context.Context, repo *gitx.Repo, root string, t Target, reads *planReads) error {
	// Pathspec magic (leading ":") is a pattern, not a path --
	// check-ignore does not accept the same magic forms `git add`
	// does (e.g. ":(glob)**/*.txt" is not a valid check-ignore
	// argument), and git add itself does not refuse a glob or
	// magic pathspec up front the way it refuses a literal
	// gitignored path. The refusal in docs/ANCHORS.md is about a
	// caller naming one concrete path, so it only applies there.
	if !strings.HasPrefix(t.Pathspec, ":") {
		if err := cmp.Or(checkBelowSubmodule(ctx, repo, t.Pathspec), checkGitignoreRefusal(ctx, repo, t.Pathspec, reads)); err != nil {
			return err
		}
	}
	literal := isLiteralFile(root, t.Pathspec)
	// An existing path is literal whatever characters it holds: the magic keeps
	// app/[id]/page.tsx from also reading as a glob over app/i and app/d.
	gitSpec := repo.LiteralPathspec(ctx, t.Pathspec)
	if literal {
		p.pathspecs = append(p.pathspecs, gitSpec)
	} else {
		p.trackedSpecs = append(p.trackedSpecs, gitSpec)
	}

	// A literal path or directory that exists but changes nothing is
	// Unchanged (warning, exit 11 when every target is); a path that
	// does not exist and matches no tracked file is git add's fatal
	// "did not match any files", raised here so a dry run agrees with
	// the real run. Globs and magic pathspecs are left to git add.
	// One row per file, not one per pathspec: naming a directory
	// stages every file under it, and a single summed total says
	// nothing about which. `rgit diff` already breaks the same
	// change down this way, and the two are supposed to agree.
	files, warnings := pathspecFileCounts(ctx, repo, root, gitSpec, literal, reads)
	p.CountingWarnings = append(p.CountingWarnings, warnings...)
	if p.base == "" {
		var err error
		if files, err = withIndexDiff(ctx, repo, gitSpec, files); err != nil {
			return err
		}
	}
	switch quiet := len(files) == 0 && len(warnings) == 0; {
	case !quiet:
	case isPatternSpec(t.Pathspec, gitSpec):
		if done, err := p.skipUnchangedPattern(ctx, repo, t, gitSpec); done || err != nil {
			return err
		}
	default:
		// Skip-worktree and assume-unchanged entries hide edits from the counts; git add answers for them.
		skip, assume, unmerged, _, berr := repo.IndexState(ctx, t.Pathspec)
		if berr != nil {
			return berr
		}
		// An unmerged path has nothing to count against HEAD once resolved
		// to it, yet git add still collapses it to stage 0.
		if unmerged {
			p.Results = append(p.Results, TargetResult{Target: t, Outcome: Staged, Path: t.Pathspec})
			return nil
		}
		if _, serr := os.Lstat(filepath.Join(root, t.Pathspec)); serr == nil && !skip && !assume {
			if literal {
				p.pathspecs = p.pathspecs[:len(p.pathspecs)-1]
			} else {
				p.trackedSpecs = p.trackedSpecs[:len(p.trackedSpecs)-1]
			}
			p.Results = append(p.Results, TargetResult{Target: t, Outcome: Unchanged, Path: t.Pathspec})
			p.warnDirtySubmodule(ctx, repo, root, t.Pathspec, gitSpec)
			return nil
		}
		tracked, err := repo.LsFilesTracked(ctx, "--", gitSpec)
		if err != nil {
			return err
		}
		if len(tracked) == 0 {
			return &PathError{Code: exitcode.GitFailure, Path: t.Pathspec, Reason: "did not match any files"}
		}
	}
	if len(files) == 0 {
		p.Results = append(p.Results, TargetResult{
			Target:  t,
			Outcome: Staged,
			Path:    t.Pathspec,
		})
		return nil
	}
	for _, pf := range files {
		p.Results = append(p.Results, TargetResult{
			Target:  t,
			Outcome: Staged,
			Added:   pf.added,
			Deleted: pf.deleted,
			Path:    pf.path,
		})
	}
	return nil
}

// withIndexDiff adds the paths whose index entry differs from the worktree. Staging into the real
// index has these to stage even when the worktree matches HEAD: a change undone or a conflict
// resolved mid-rebase.
func withIndexDiff(ctx context.Context, repo *gitx.Repo, gitSpec string, files []pathFile) ([]pathFile, error) {
	entries, err := repo.DiffNumstat(ctx, "--no-renames", "--ignore-submodules=dirty", "--", gitSpec)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !slices.ContainsFunc(files, func(f pathFile) bool { return f.path == e.Path }) {
			a, _ := strconv.Atoi(e.Added) // "-" for binary
			d, _ := strconv.Atoi(e.Deleted)
			files = append(files, pathFile{path: e.Path, added: a, deleted: d})
		}
	}
	return files, nil
}

// isPatternSpec reports whether spec is a magic pathspec or a glob git reads
// as a pattern (gitSpec is spec after LiteralPathspec, which marks a glob-looking
// name of a real path literal).
func isPatternSpec(spec, gitSpec string) bool {
	return strings.HasPrefix(spec, ":") || gitSpec == spec && strings.ContainsAny(spec, "*?[\\")
}

// skipUnchangedPattern records t, the glob or magic pathspec just queued as
// gitSpec, as Unchanged when it has no diff and every tracked file it matches
// is an ordinary cached entry (tag H: not skip-worktree, assume-unchanged or
// unmerged). No match at all stays git add's error to raise.
func (p *Plan) skipUnchangedPattern(ctx context.Context, repo *gitx.Repo, t Target, gitSpec string) (bool, error) {
	tagged, err := repo.LsFilesTracked(ctx, "-v", "--", gitSpec)
	if err != nil || len(tagged) == 0 {
		return false, err
	}
	for _, entry := range tagged {
		if !strings.HasPrefix(entry, "H ") {
			return false, nil
		}
	}
	p.trackedSpecs = p.trackedSpecs[:len(p.trackedSpecs)-1]
	p.Results = append(p.Results, TargetResult{Target: t, Outcome: Unchanged, Path: t.Pathspec})
	return true, nil
}

// symbolFile returns the shared filePlan for path, opening it on first use.
func (p *Plan) symbolFile(ctx context.Context, repo *gitx.Repo, root, path string, byPath map[string]*filePlan, reads *planReads) (*filePlan, error) {
	if fp, ok := byPath[path]; ok {
		return fp, nil
	}
	fp, err := openFilePlanFrom(ctx, repo, root, path, p.base, reads)
	if err != nil {
		return nil, err
	}
	byPath[path] = fp
	p.files = append(p.files, fp)
	return fp, nil
}

func (p *Plan) planSymbol(fp *filePlan, t Target, named map[string]map[string]bool) error {
	// Naming the same anchor twice is one edit, not two: `git add p p`
	// stages p once, and a second op would splice the same bytes in twice at
	// one offset while reporting the row twice.
	if named[fp.path] != nil && named[fp.path][t.Symbol.Anchor] {
		return nil
	}
	op, unchanged, err := fp.classify(t.Symbol.Anchor)
	if err != nil {
		var rerr *resolve.ResolveError
		if errors.As(err, &rerr) && rerr.Path == "" {
			rerr.Path = fp.path
		}
		return err
	}
	fp.ops = append(fp.ops, op)
	if named[fp.path] == nil {
		named[fp.path] = map[string]bool{}
	}
	named[fp.path][t.Symbol.Anchor] = true
	if fp.resolvesByPosition(t.Symbol.Anchor) {
		p.Ordinals = append(p.Ordinals, fp.path+":"+t.Symbol.Anchor)
	}
	outcome := Staged
	if unchanged {
		outcome = Unchanged
	}
	added, deleted := opLineCounts(fp, op)
	p.Results = append(p.Results, TargetResult{
		Target:  t,
		Outcome: outcome,
		Added:   added,
		Deleted: deleted,
		Path:    t.Symbol.Path,
		start:   op.start,
		sepKey:  freshInsertKey(fp, op),
	})
	return nil
}

// maxConcurrentCrossChecks bounds the files whose language-server queries run
// at once; the work is round trips, not CPU.
const maxConcurrentCrossChecks = 8

// finishFiles adds every file's siblings, then runs the per-file
// language-server cross-checks concurrently (one batched query per file, not
// one per anchor), then folds the outcomes and adds each preamble in file
// order. A mismatch still aborts the whole plan before Apply runs.
func (p *Plan) finishFiles(ctx context.Context, named map[string]map[string]bool, sess *lsp.Session, root string) error {
	// Ahead of the cross-check, so a sibling pulled in here is verified
	// against the language server in the same batched query its anchor is.
	for _, fp := range p.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		siblings, err := fp.addReferencedSiblings(named[fp.path])
		if err != nil {
			return err
		}
		p.addAutoResults(fp, siblings)
		p.CountingWarnings = append(p.CountingWarnings, fp.importNotices(named[fp.path])...)
	}

	tsOnly := make([]bool, len(p.files))
	errs := make([]error, len(p.files))
	sem := make(chan struct{}, maxConcurrentCrossChecks)
	var wg sync.WaitGroup
loop:
	for i, fp := range p.files {
		select {
		case <-ctx.Done():
			break loop
		case sem <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			tsOnly[i], errs[i] = fp.crossCheckPending(ctx, sess, root)
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}

	for i, fp := range p.files {
		if errs[i] != nil {
			return errs[i]
		}
		if tsOnly[i] {
			p.TSOnly = true
		}
		p.finishFile(fp, named[fp.path])
	}
	return nil
}

// finishFile adds the preamble for one file once its cross-check passed.
// named is the anchors the caller named in it.
func (p *Plan) finishFile(fp *filePlan, named map[string]bool) {
	pseudos := fp.addPreamble(named)
	p.addAutoResults(fp, pseudos)
	if len(pseudos) > 0 {
		p.Preamble = append(p.Preamble, fp.path)
	}
	for _, e := range fp.escalated {
		p.Escalated = append(p.Escalated, fp.path+":"+e)
	}
}

// autoOp pairs one anchor staged without the caller naming it -- a new
// file's "@header"/"@imports", or a new sibling an anchored symbol
// references -- with the editOp appended for it, so the caller can report the
// same magnitude it just staged rather than a bare file name.
type autoOp struct {
	name string
	op   editOp
}

// addAutoResults turns auto-staged anchors into their own result rows.
// Rolling their line counts into whichever symbol the caller named would
// misattribute bytes to a symbol that never touched them, and docs/USAGE.md
// requires a --dry-run preview and the commit it previews to be comparable
// line for line.
func (p *Plan) addAutoResults(fp *filePlan, autos []autoOp) {
	for _, a := range autos {
		added, deleted := opLineCounts(fp, a.op)
		p.Results = append(p.Results, TargetResult{
			Target:  AnchorTarget(fp.path, a.name),
			Outcome: Staged,
			Added:   added,
			Deleted: deleted,
			Path:    fp.path,
			start:   a.op.start,
			sepKey:  freshInsertKey(fp, a.op),
		})
	}
}

// addPreamble stages @header and @imports for a file that does not exist in
// HEAD (docs/ANCHORS.md). Synthesizing only the symbols the caller named
// would write a blob holding a bare declaration with no package clause and
// no imports -- valid as an extent, but not as a file.
//
// Either region legitimately resolves to nothing: TypeScript has no header
// without a shebang, and a file need not import anything.
// docs/ANCHORS.md § Pseudo-anchors records that callers must tolerate the
// absence, so an unresolvable one is skipped rather than failing the commit.
//
// Ordering needs no special case: seq is the region's own worktree offset,
// the same rule insertionPoint uses, so the header sorts ahead of the
// imports and both ahead of every declaration by construction.
//
// The separating blank line after a pseudo-anchor is not part of its extent:
// countFreshFileSeparators gives it to the next top-level insert, as `rgit
// diff` does, so these rows sum to git's raw insertion count for a new file
// and agree with diff whether or not the pseudo-anchor was named. The
// synthesized blob is unaffected: mergeInsertTies' joinWithSeparator
// renormalizes every insert's boundary regardless.
func (fp *filePlan) addPreamble(named map[string]bool) (pairs []autoOp) {
	if fp.headExists || !fp.workExists {
		return nil
	}

	for _, pseudo := range []string{"@header", "@imports"} {
		if named[pseudo] {
			continue
		}
		res, err := fp.workFile.Resolve(pseudo)
		if err != nil {
			continue
		}
		ext := res.Extent
		op := editOp{
			kind:  editInsert,
			start: 0,
			seq:   int(res.Extent.Start),
			text:  append([]byte(nil), fp.workSrc[ext.Start:ext.End]...),
			nl:    newlineOf(fp.workSrc),
		}
		fp.ops = append(fp.ops, op)
		pairs = append(pairs, autoOp{name: pseudo, op: op})
	}
	return pairs
}

// resolvesByPosition reports whether anchor resolved through a positional
// Bare#N suffix on either side, not by a declaration whose own name ends in
// #N (an HTML tag#id).
func (fp *filePlan) resolvesByPosition(anchor string) bool {
	for _, f := range []*resolve.File{fp.workFile, fp.headFile} {
		if f == nil {
			continue
		}
		if res, err := f.Resolve(anchor); err == nil && res.IsOrdinal() {
			return true
		}
	}
	return false
}

// openFilePlanFrom performs every pure read a file's anchors need before any
// of them can be classified: the gitignore/special-path refusal checks,
// language lookup, the base blob and worktree content, and (when the worktree
// has the file) its declaration order for nearest-sibling insertion. The
// blob symbols are spliced into is read from base: a revision, or "" for the
// index's stage-0 entry. reads answers what the plan already read for every
// file at once; nil asks git per path.
func openFilePlanFrom(ctx context.Context, repo *gitx.Repo, root, path, base string, reads *planReads) (*filePlan, error) {
	if err := checkBelowSubmodule(ctx, repo, path); err != nil {
		return nil, err
	}
	if err := checkGitignoreRefusal(ctx, repo, path, reads); err != nil {
		return nil, err
	}
	ignoreCase, err := repo.IgnoreCase(ctx)
	if err != nil {
		return nil, err
	}

	kind, err := classifyPathWith(ctx, repo, root, path, reads)
	if err != nil {
		return nil, err
	}
	if err := refusalFor(path, kind); err != nil {
		return nil, err
	}

	workSrc, worktreeExists, err := util.ReadFileIfExists(root, path)
	if err != nil {
		return nil, err
	}
	headSrc, headExists, err := reads.catFile(ctx, repo, base, path)
	if err != nil {
		return nil, err
	}
	workExists := worktreeExists
	if !workExists && !headExists {
		indexSrc, indexExists, err := repo.CatFile(ctx, "", path)
		if err != nil {
			return nil, err
		}
		if indexExists {
			if len(indexSrc) == 0 {
				return nil, &PathError{
					Code:   exitcode.SpecialPathRefused,
					Path:   path,
					Reason: "worktree file is missing and the index contains an empty intent-to-add blob; restore the worktree file",
				}
			}
			workSrc, workExists = indexSrc, true
		}
	}

	ext := filepath.Ext(path)
	// Extension lookup found nothing; a worktree copy may still carry a
	// recognizable "#!" interpreter line -- the case an extensionless git
	// hook or bin/ entry is in. When that copy is absent, the shared resolver
	// samples HEAD instead, so a deleted script can still resolve its anchors.
	lang, ok, shebangSniffed, langErr := resolve.LanguageForPathFolding(root, path, ignoreCase, resolve.FirstShebangSample(
		func() ([]byte, bool, error) {
			if !workExists {
				return nil, false, nil
			}
			sample := workSrc
			if len(sample) > resolve.ShebangPeekBytes {
				sample = sample[:resolve.ShebangPeekBytes]
			}
			return sample, true, nil
		},
		func() ([]byte, bool, error) {
			return repo.CatFileSample(ctx, "HEAD", path, resolve.ShebangPeekBytes)
		},
	))
	if langErr != nil {
		return nil, langErr
	}
	if !ok {
		return nil, &PathError{Code: exitcode.UnsupportedLanguage, Path: path, Reason: unsupportedLanguageReason(path, ext, shebangSniffed)}
	}

	fp := &filePlan{
		path:           path,
		lang:           lang,
		headSrc:        headSrc,
		headExists:     headExists,
		workSrc:        workSrc,
		workExists:     workExists,
		worktreeExists: worktreeExists,
	}
	if headExists {
		if fp.headFile, err = resolve.OpenContext(ctx, lang, headSrc); err != nil {
			return nil, err
		}
	}
	if workExists {
		if fp.workFile, err = resolve.OpenContext(ctx, lang, workSrc); err != nil {
			fp.close()
			return nil, err
		}
		fp.workOrder = fp.workFile.DeclOrder()
	}
	return fp, nil
}

// planReads is what one plan reads from git once for all its symbol files
// instead of once per file. A nil field (or a nil *planReads) means that read
// was not batched, or git refused the batch, and the per-path call answers:
// one bad path then fails on its own target, as it does unbatched.
type planReads struct {
	ignored map[string]bool
	// tags is sorted by Path (setTags) so indexState can binary-search it.
	tags    []gitx.IndexTag
	hasTags bool
	rev     string
	blobs   map[string]gitx.BatchCatFileResult

	// The committable base cannot change during one plan, so the first
	// pathspec target's answer, error included, serves the rest.
	commitBase     string
	commitBaseErr  error
	commitBaseRead bool
}

func (r *planReads) committableBase(ctx context.Context, repo *gitx.Repo) (string, error) {
	if r == nil {
		return repo.CommittableBase(ctx)
	}
	if !r.commitBaseRead {
		r.commitBase, r.commitBaseErr = repo.CommittableBase(ctx)
		r.commitBaseRead = true
	}
	return r.commitBase, r.commitBaseErr
}

// maxBatchedPathArgs keeps the batched `ls-files` argument list under the
// shortest command-line limit rgit runs on (Windows, 32 KiB).
const maxBatchedPathArgs = 16 << 10

func prefetchPlanReads(ctx context.Context, repo *gitx.Repo, targets []Target, base string) *planReads {
	var paths, ignorable []string
	seen := map[string]bool{}
	size := 0
	for _, t := range targets {
		if t.Pathspec != "" {
			// Magic pathspecs are never checked: planPathspec says why.
			if !strings.HasPrefix(t.Pathspec, ":") {
				ignorable = append(ignorable, t.Pathspec)
			}
			continue
		}
		if path := t.Symbol.Path; !seen[path] {
			seen[path] = true
			paths = append(paths, path)
			ignorable = append(ignorable, path)
			size += len(path) + len(":(literal) ")
		}
	}
	reads := &planReads{rev: base}
	if ignored, err := repo.CheckIgnoreAll(ctx, ignorable); err == nil {
		reads.ignored = ignored
	}
	if len(paths) == 0 {
		return reads
	}
	if size <= maxBatchedPathArgs {
		if tags, err := repo.IndexWorktreeTags(ctx, paths); err == nil {
			reads.setTags(tags)
		}
	}
	requests := make([]gitx.BatchCatFileRequest, len(paths))
	for i, path := range paths {
		requests[i] = gitx.BatchCatFileRequest{Rev: base, Path: path}
	}
	if results, err := repo.BatchCatFile(ctx, requests); err == nil {
		reads.blobs = make(map[string]gitx.BatchCatFileResult, len(paths))
		for i, path := range paths {
			reads.blobs[path] = results[i]
		}
	}
	return reads
}

func (r *planReads) checkIgnore(ctx context.Context, repo *gitx.Repo, path string) (bool, error) {
	if r == nil || r.ignored == nil {
		return repo.CheckIgnore(ctx, path)
	}
	return r.ignored[path], nil
}

// indexState folds the prefetched tags under path; ok is false without them.
func (r *planReads) indexState(path string) (skip, assume, unmerged, found, ok bool) {
	if r == nil || !r.hasTags {
		return false, false, false, false, false
	}
	skip, assume, unmerged, found = gitx.FoldIndexTags(tagsUnder(r.tags, path))
	return skip, assume, unmerged, found, true
}

// setTags sorts tags once, before any concurrent indexState reader sees them.
func (r *planReads) setTags(tags []gitx.IndexTag) {
	slices.SortFunc(tags, func(a, b gitx.IndexTag) int { return cmp.Compare(a.Path, b.Path) })
	r.tags, r.hasTags = tags, true
}

// tagsUnder returns exact path and anything beneath it from a Path-sorted slice.
func tagsUnder(sorted []gitx.IndexTag, path string) []gitx.IndexTag {
	path = strings.TrimSuffix(path, "/")
	n := len(sorted)
	i := sort.Search(n, func(i int) bool { return sorted[i].Path >= path })
	prefix := path + "/"
	var under []gitx.IndexTag
	for i < n && sorted[i].Path == path {
		under = append(under, sorted[i])
		i++
	}
	j := sort.Search(n, func(j int) bool { return sorted[j].Path >= prefix })
	for j < n && strings.HasPrefix(sorted[j].Path, prefix) {
		under = append(under, sorted[j])
		j++
	}
	return under
}

func (r *planReads) state(ctx context.Context, repo *gitx.Repo, path string) (skip, assume, unmerged, found bool, err error) {
	if skip, assume, unmerged, found, ok := r.indexState(path); ok {
		return skip, assume, unmerged, found, nil
	}
	return repo.IndexState(ctx, path)
}

func (r *planReads) catFile(ctx context.Context, repo *gitx.Repo, rev, path string) ([]byte, bool, error) {
	if r != nil && r.blobs != nil && rev == r.rev {
		if blob, ok := r.blobs[path]; ok && !blob.TooLarge {
			return blob.Content, blob.Exists, nil
		}
	}
	return repo.CatFile(ctx, rev, path)
}

// unsupportedLanguageReason builds openFilePlan's exit-9 PathError message.
// An extensionless path (a git hook, a bin/ entry) or an unmapped shebang
// leaves ext == ""; this names the path plainly and says which of the two
// lookups actually ran.
func unsupportedLanguageReason(path, ext string, shebangSniffed bool) string {
	shebang := "no worktree file to sniff a shebang from"
	if shebangSniffed {
		shebang = "shebang unmapped"
	}
	return fmt.Sprintf("no grammar registered for %s (extension %q, %s)", path, ext, shebang)
}

// close releases both parse trees and drops resolution-only indexes so they
// do not stay live through Apply. Extents already resolved out of them are
// plain byte offsets, so anything the plan is holding stays valid.
func (fp *filePlan) close() {
	fp.headFile.Close()
	fp.workFile.Close()
	fp.headFile = nil
	fp.workFile = nil
	fp.declsByExtent = nil
	fp.pendingCrossCheck = nil
	fp.workOrder = nil
}

// Apply is the plan's only side-effecting step: pathspecs delegate to one
// `git add`, and every file's synthesized blob is written by its own
// hash-object, then all are staged by one update-index. PlanStage already resolved every
// target, so a resolution failure never reaches here.
//
// Staging is atomic at the index level. Every index write goes to a temp
// index file seeded as a byte copy of the caller's own, and the temp is
// swapped over the caller's index only after the last write succeeds -- so
// an I/O failure mid-loop (a full disk, a permission race, a worktree file
// deleted between resolution and staging) leaves the caller's index exactly
// as found instead of leaving earlier files staged. Only index entries
// move; no worktree file is ever written.
//
// A filePlan whose every op is Unchanged is not skipped, even though its
// blob is byte-identical to fp.headSrc. `git add path` re-stages path's
// current bytes unconditionally whenever a caller names it, so a
// "skip if identical" case would special-case rgit away from the tool it
// matches. It would also carve out a content-dependent exception for a path
// with different content already staged from outside this invocation: today
// naming any anchor there collapses its index entry back to
// HEAD-plus-named-anchors, the same as every other named path.
func (p *Plan) Apply(ctx context.Context, repo *gitx.Repo, root string) error {
	return p.ApplyWithSnapshot(ctx, repo, root, nil)
}

// ApplyWithSnapshot is Apply that also records, in snap, the index it swapped
// in, so snap.Restore can later undo exactly what this call staged. snap may
// be nil.
func (p *Plan) ApplyWithSnapshot(ctx context.Context, repo *gitx.Repo, root string, snap *IndexSnapshot) error {
	if len(p.pathspecs) == 0 && len(p.trackedSpecs) == 0 && len(p.files) == 0 {
		return nil
	}
	staging, err := newTempStaging(ctx, root)
	if err != nil {
		return err
	}
	defer staging.release()
	if err := p.StageInto(ctx, repo, root, staging.repo); err != nil {
		staging.abort()
		return err
	}
	return staging.swap(snap)
}

// StageInto writes the plan's entries into index's index file, reading
// modes and objects through repo. Apply wraps it with the atomic swap over
// the caller's index; `commit --only` stages into a private index instead.
func (p *Plan) StageInto(ctx context.Context, repo *gitx.Repo, root string, index *gitx.Repo) error {
	if len(p.pathspecs) > 0 {
		if err := index.Add(ctx, p.pathspecs...); err != nil {
			return err
		}
	}
	if len(p.trackedSpecs) > 0 {
		if err := index.AddTracked(ctx, p.trackedSpecs...); err != nil {
			return err
		}
		// A file only the real index tracks (a staged rename's new path) is as tracked as one in HEAD.
		args := append([]string{"--"}, p.trackedSpecs...)
		staged, err := repo.LsFilesTracked(ctx, args...)
		if err != nil {
			return err
		}
		var literals []string
		for _, path := range staged {
			// AddTracked already staged a deletion; naming the gone path again is fatal to git add.
			if _, err := os.Lstat(filepath.Join(root, path)); err == nil {
				literals = append(literals, ":(literal)"+path)
			}
		}
		if len(literals) > 0 {
			if err := index.Add(ctx, literals...); err != nil {
				return err
			}
		}
	}
	var entries []gitx.IndexEntry
	for _, fp := range p.files {
		content := inheritEOF(fp, applyEdits(fp.headSrc, fp.ops))
		if !fp.worktreeExists && len(content) == 0 {
			// Every symbol of a deleted file was named: stage the deletion, as
			// `git commit --only FILE` does, instead of an empty blob.
			if err := index.RemoveFromIndex(ctx, fp.path); err != nil {
				return err
			}
			continue
		}

		// Reads go to the caller's repo: its index is the pre-staging
		// state the temp copy was seeded from, and no write below touches
		// another path's entry, so per-path answers agree either way.
		mode, err := resolveMode(ctx, repo, root, fp.path, fp.worktreeExists)
		if err != nil {
			return err
		}
		// hash-object writes an object, never the index, so it is safe on
		// either repo; only the update-index below must target the temp.
		sha, err := repo.HashObject(ctx, fp.path, content)
		if err != nil {
			return err
		}
		entries = append(entries, gitx.IndexEntry{Mode: mode, SHA: sha, Path: fp.path})
	}
	return index.UpdateIndexEntries(ctx, entries)
}

// tempStaging is an Apply in progress: a temp index file seeded from the
// caller's own, plus a Repo pointed at it. abort discards the temp (the
// caller's index was never touched); swap moves it over the caller's index.
type tempStaging struct {
	repo  *gitx.Repo
	tmp   string
	final string
	lock  string
	// seed is the caller's index bytes as read under the index lock;
	// absent means there was no index file to read.
	seed   []byte
	absent bool
}

// newTempStaging seeds a temp index file beside the caller's own (same
// directory, so the later swap is an atomic rename) as a byte copy of it,
// and returns a Repo writing to the temp. A caller with no index file yet
// -- a fresh repository with nothing staged -- leaves the temp missing too,
// so git creates it on first write exactly as it would the real one.
func newTempStaging(ctx context.Context, root string) (*tempStaging, error) {
	final, err := callerIndexPath(ctx, root)
	if err != nil {
		return nil, err
	}
	lock, err := lockIndex(ctx, final)
	if err != nil {
		return nil, err
	}
	s, err := seedTempIndex(final)
	if err != nil {
		_ = os.Remove(lock)
		return nil, err
	}
	// Repo carries env; construction must not mutate the process.
	// callerIndexPath still reads process GIT_INDEX_FILE when the caller
	// set it -- that is git's own contract. Only the temp-index pointer
	// lives on the Repo.
	s.repo = gitx.New(root).WithIndexFile(s.tmp)
	s.lock = lock
	return s, nil
}

// lockIndex takes git's own index lock (<index>.lock, created exclusively)
// so a concurrent `git add` cannot slip an entry in between the seed copy
// and the swap and then lose it. Another holder is waited for briefly: it is
// normally a sibling git process that releases within milliseconds.
func lockIndex(ctx context.Context, index string) (string, error) {
	lock := index + ".lock"
	deadline := time.Now().Add(5 * time.Second)
	for {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // lock path is the caller's Git index path plus ".lock"
		if err == nil {
			return lock, f.Close()
		}
		if !os.IsExist(err) || time.Now().After(deadline) {
			return "", fmt.Errorf("unable to create %s: %w", lock, err)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// seedTempIndex copies index into a new temp file beside it. A missing index
// leaves the temp path unused, so git creates it on first write.
func seedTempIndex(final string) (*tempStaging, error) {
	tmpFile, err := os.CreateTemp(filepath.Dir(final), "rgit-index-p"+strconv.Itoa(os.Getpid())+"-*")
	if err != nil {
		return nil, err
	}
	tmp := tmpFile.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmp)
		}
	}()
	seed, err := os.ReadFile(filepath.Clean(final))
	switch {
	case err == nil:
		if _, err := tmpFile.Write(seed); err != nil {
			_ = tmpFile.Close()
			return nil, err
		}
		if info, serr := os.Stat(final); serr == nil {
			// Best effort: the swap below renames, which preserves the
			// temp's own mode, so matching it to the original keeps the
			// caller's index permissions stable across a stage.
			_ = tmpFile.Chmod(info.Mode())
		}
		if err := tmpFile.Close(); err != nil {
			return nil, err
		}
		// git trusts a matching stat only for entries older than the index
		// file's own mtime (racy-git). A copy stamped "now" would make an
		// edit that kept size and mtime tick read as clean, so `git add`
		// stages nothing; carrying the original mtime keeps git's check.
		if info, serr := os.Stat(final); serr == nil {
			if err := os.Chtimes(tmp, time.Time{}, info.ModTime()); err != nil {
				return nil, err
			}
		}
	case os.IsNotExist(err):
		if err := tmpFile.Close(); err != nil {
			return nil, err
		}
		if err := os.Remove(tmp); err != nil {
			return nil, err
		}
	default:
		_ = tmpFile.Close()
		return nil, err
	}
	keep = true
	return &tempStaging{tmp: tmp, final: final, seed: seed, absent: os.IsNotExist(err)}, nil
}

// swap moves the staged temp index over the caller's index and records the
// result in snap. Both live in the same directory, so a rename does it
// atomically. A temp nothing was ever written to -- e.g. Add's already-staged
// no-op path -- means the caller's index is already exactly right and there
// is nothing to move.
func (s *tempStaging) swap(snap *IndexSnapshot) error {
	data, err := os.ReadFile(filepath.Clean(s.tmp))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Rename(s.tmp, s.final); err != nil {
		return err
	}
	if snap != nil {
		snap.applied = data
		// The before-state is what this call seeded from under the index
		// lock, not an earlier unlocked read a sibling's staging can predate.
		snap.data, snap.absent = s.seed, s.absent
	}
	return nil
}

// abort discards the temp index after a staging failure. The caller's index
// was never written, so removing the temp is the whole rollback.
func (s *tempStaging) abort() {
	_ = os.Remove(s.tmp)
}

// release drops the index lock.
func (s *tempStaging) release() {
	_ = os.Remove(s.lock)
}

// callerIndexPath resolves the index file the caller's git invocations use:
// $GIT_INDEX_FILE when set (a relative value resolves against root, the
// directory every git invocation here runs from), else <gitdir>/index. The
// git directory comes from git itself rather than assuming root/.git, so
// linked worktrees, submodules, and GIT_DIR overrides all resolve to the
// file git would actually use.
func callerIndexPath(ctx context.Context, root string) (string, error) {
	return gitx.New(root).GitPath(ctx, "index")
}

// IndexSnapshot is a byte copy of the caller's index file, taken so a later
// failure (a hook rejecting the commit) can undo what ApplyWithSnapshot
// staged. absent records that there was no index file to copy, which is not
// the same answer as an empty index: indexEntries' nil data means "list the
// live index", so a nil data with no absent flag would make Restore compare
// the staged result against itself.
type IndexSnapshot struct {
	root    string
	path    string
	data    []byte
	absent  bool
	applied []byte
}

// SnapshotIndex copies the caller's current index file. Pure read: it never
// writes the index, the temp, or any worktree file.
func SnapshotIndex(ctx context.Context, root string) (*IndexSnapshot, error) {
	path, err := callerIndexPath(ctx, root)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if os.IsNotExist(err) {
		return &IndexSnapshot{root: root, path: path, absent: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &IndexSnapshot{root: root, path: path, data: data}, nil
}

// beforeEntries lists the snapshot's own pre-staging entries. An index file
// that did not exist held nothing, so it is the empty set rather than
// whatever the live index holds now.
func (s *IndexSnapshot) beforeEntries(ctx context.Context) (map[string]indexEntry, error) {
	if s.absent {
		return map[string]indexEntry{}, nil
	}
	return indexEntries(ctx, s.root, s.data)
}

// Restore reverts the entries ApplyWithSnapshot changed to their snapshot
// state, under git's index lock. An entry someone else has staged since stays
// as they left it, as does every path rgit never touched. Index-only, like
// everything else here: no worktree byte moves.
func (s *IndexSnapshot) Restore(ctx context.Context) error {
	if s == nil || s.applied == nil {
		return nil
	}
	lock, err := lockIndex(ctx, s.path)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(lock) }()

	before, err := s.beforeEntries(ctx)
	if err != nil {
		return err
	}
	applied, err := indexEntries(ctx, s.root, s.applied)
	if err != nil {
		return err
	}
	current, err := indexEntries(ctx, s.root, nil)
	if err != nil {
		return err
	}
	var info bytes.Buffer
	for key, entry := range applied {
		if before[key].line == entry.line || current[key].line != entry.line {
			continue
		}
		if old, ok := before[key]; ok {
			info.WriteString(old.line)
		} else {
			info.WriteString("0 " + strings.Repeat("0", len(entry.sha)) + " 0\t" + entry.path)
		}
		info.WriteByte(0)
	}
	for key, entry := range before {
		if _, ok := applied[key]; ok || current[key].line != "" {
			continue
		}
		info.WriteString(entry.line)
		info.WriteByte(0)
	}
	if info.Len() == 0 {
		return nil
	}

	seed, err := seedTempIndex(s.path)
	if err != nil {
		return err
	}
	// Removing after a successful rename is a no-op.
	defer func() { _ = os.Remove(seed.tmp) }()
	if err := gitx.New(s.root).WithIndexFile(seed.tmp).UpdateIndexInfo(ctx, &info); err != nil {
		return fmt.Errorf("restoring index entries: %w", err)
	}
	return os.Rename(seed.tmp, s.path)
}

type indexEntry struct {
	line string // "<mode> <sha> <stage>\t<path>", ready for update-index --index-info
	sha  string
	path string
}

// indexEntries lists an index's entries keyed by path and stage. data is the
// index file's bytes; nil lists the caller's live index instead.
func indexEntries(ctx context.Context, root string, data []byte) (map[string]indexEntry, error) {
	repo := gitx.New(root)
	if data != nil {
		f, err := os.CreateTemp("", "rgit-snapshot-*")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.Remove(f.Name()) }()
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		repo = repo.WithIndexFile(f.Name())
	}
	out, err := repo.LsFilesStageZ(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing index entries: %w", err)
	}
	entries := map[string]indexEntry{}
	for rec := range bytes.SplitSeq(out, []byte{0}) {
		meta, path, ok := strings.Cut(string(rec), "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			continue
		}
		entries[fields[2]+"\x00"+path] = indexEntry{line: meta + "\t" + path, sha: fields[1], path: path}
	}
	return entries, nil
}

// inheritEOF supplies the trailing newline for a file with no HEAD blob to
// inherit one from. AGENTS.md's rule is that EOF newline is inherited and
// never normalized; for a file that exists only in the worktree, the
// worktree file is the only thing there is to inherit from. Splicing alone
// cannot know that -- it never manufactures a trailing newline -- so a new
// file would otherwise land with git's "\ No newline at end of file" against
// a worktree that plainly has one.
func inheritEOF(fp *filePlan, content []byte) []byte {
	if fp.headExists || !fp.workExists || len(content) == 0 {
		return content
	}
	nl := newlineOf(fp.workSrc)
	if bytes.HasSuffix(fp.workSrc, nl) && !bytes.HasSuffix(content, nl) {
		return append(content, nl...)
	}
	return content
}

// resolveMode reports the git file mode the staged blob should carry: the
// worktree file's executable bit when core.fileMode trusts it, otherwise the
// index stage-0 mode, otherwise HEAD's. A deleted worktree copy has no entry
// to stat. With core.fileMode=false the bit is only a guess (Windows never
// reports one), so a path git already tracks keeps its recorded mode.
func resolveMode(ctx context.Context, repo *gitx.Repo, root, path string, worktreeExists bool) (string, error) {
	statMode := func() (string, error) {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil {
			return "", err
		}
		return util.GitFileMode(info), nil
	}
	trust := true
	if worktreeExists {
		var err error
		trust, err = repo.TrustExecBit(ctx)
		if err != nil {
			return "", err
		}
		if trust {
			return statMode()
		}
	}

	mode, found, err := repo.LsFilesStage(ctx, path)
	if err != nil {
		return "", err
	}
	if found {
		return mode, nil
	}

	entry, found, err := repo.LsTreeTolerant(ctx, "HEAD", path)
	if err != nil {
		return "", err
	}
	if found {
		return entry.Mode, nil
	}
	if worktreeExists {
		// git's create_ce_mode gives a new regular file 100644 when
		// core.fileMode does not trust the worktree bit.
		if !trust {
			return "100644", nil
		}
		return statMode()
	}
	// Defensive, and deliberately untested: reaching here means the
	// path is absent from the worktree AND from HEAD, but the only
	// caller that passes workExists=false is staging a deletion, which
	// classify only produces when the symbol resolved against HEAD --
	// so HEAD had the file. A concurrent rewrite of HEAD between
	// resolution and staging is the sole way in, which no test can
	// stage without racing the same window.
	return "", fmt.Errorf("synth: %s: no HEAD entry to derive mode for a deleted worktree file", path)
}

// opLineCounts reports how many lines one resolved edit adds and removes,
// using the same counter internal/diff renders with so a --dry-run preview
// and `rgit diff` cannot disagree about the same symbol.
//
// A whole-region insert or delete also moves the blank line separating that
// region from its neighbour -- spliceInsert pads one in, spliceExcise
// collapses one out -- so the count includes it, by the same rule
// internal/diff attributes it with. Counting the extent alone is what made
// `rgit diff` report a phantom (unanchorable) remainder for a line the
// commit was going to move anyway.
func opLineCounts(fp *filePlan, op editOp) (added, deleted int) {
	var old []byte
	switch op.kind {
	case editReplace, editDelete:
		if int(op.end) <= len(fp.headSrc) && op.start <= op.end {
			old = fp.headSrc[op.start:op.end]
		}
	case editInsert:
	}
	text := op.text
	if !bytes.Contains(fp.headSrc, []byte{'\r'}) {
		// HEAD holds LF, so a CRLF worktree is an eol/autocrlf smudge that the commit's clean filter
		// undoes; counting its bytes against the LF blob would call every line changed.
		text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
	}
	added, deleted = diff.LineCounts(old, text)

	switch op.kind {
	case editDelete:
		deleted += diff.SeparatorLines(fp.headSrc, op.start, op.end)
	case editInsert:
		added += insertSeparatorLines(fp.headSrc, op)
		if op.moved {
			_, vacated := diff.LineCounts(fp.headSrc[op.vacStart:op.vacEnd], nil)
			deleted += vacated + diff.SeparatorLines(fp.headSrc, op.vacStart, op.vacEnd)
		}
	case editReplace:
	}
	return added, deleted
}

// isLiteralFile is true for a plain path naming an existing file, submodule or directory below the root:
// the pathspecs that add untracked files, as `git add` does (ignored files stay out). Magic pathspecs and
// the root itself stay tracked-only; a glob that names no existing path does too.
func isLiteralFile(root, spec string) bool {
	if strings.HasPrefix(spec, ":") {
		return false
	}
	p := filepath.Join(root, spec)
	if _, err := os.Lstat(p); err != nil {
		return false
	}
	return filepath.Clean(p) != filepath.Clean(root)
}

// pathFile is one file a pathspec stages, with its own line counts.
type pathFile struct {
	path           string
	added, deleted int
}

// pathspecFileCounts reports every file a pathspec stages and what each one
// changes, so a listing breaks the pathspec down the way `rgit diff` does
// instead of collapsing it to one total. Scoped to HEAD rather than the
// index because that is what rgit commit picks up: staged and unstaged
// together.
//
// A numstat against HEAD says nothing about a file git does not track yet,
// so untracked files are collected separately and counted as pure additions
// -- which is how `rgit diff` reports an UNTRACKED row. Both are included:
// a directory can hold tracked edits and brand new files at once, and
// `git add` stages both.
//
// A binary file is listed with zero counts rather than omitted. It is being
// staged, so leaving it out of the listing would be the more misleading of
// the two answers; git writes "-" for its numstat counts and there are no
// lines to report.
//
// warnings holds one message per query that failed outright -- neither
// query's failure changes what gets staged or committed: Apply stages the
// pathspec via plain `git add`, and --only hands git the pathspec itself to
// expand against the index, so this listing is never the commit list. But a
// preview built on a partial answer must say so rather than presenting an
// understated total as if it were exact.
func pathspecFileCounts(ctx context.Context, repo *gitx.Repo, root, pathspec string, withUntracked bool, reads *planReads) (out []pathFile, warnings []string) {
	seen := map[string]bool{}

	base, err := reads.committableBase(ctx, repo)
	var entries []gitx.NumstatEntry
	if err == nil {
		// --no-renames: a rename inside the pathspec is listed as the
		// deletion and the addition it stages, not one row naming the new path.
		// --ignore-submodules=dirty: git add stages a submodule's commit, never
		// the uncommitted edits inside it.
		entries, err = repo.DiffNumstat(ctx, "--no-renames", "--ignore-submodules=dirty", base, "--", pathspec)
	}
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("%s: tracked line counts unavailable: %v", pathspec, err))
	}
	for _, e := range entries {
		if seen[e.Path] {
			continue
		}
		seen[e.Path] = true
		a, aerr := strconv.Atoi(e.Added)
		d, derr := strconv.Atoi(e.Deleted)
		if aerr != nil || derr != nil {
			a, d = 0, 0 // binary: git wrote "-" for both
		}
		out = append(out, pathFile{path: e.Path, added: a, deleted: d})
	}

	if !withUntracked {
		return out, warnings
	}
	others, err := repo.LsFilesOthers(ctx, "--", pathspec)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("%s: untracked file counts unavailable: %v", pathspec, err))
		return out, warnings
	}
	for _, rel := range others {
		if seen[rel] {
			continue
		}
		seen[rel] = true
		content, exists, rerr := util.ReadUntracked(root, rel)
		if rerr != nil || !exists {
			// A transient read failure (permissions, a race with something
			// else removing the file) would otherwise understate the
			// preview's total with no sign that anything was skipped --
			// exactly the silent gap the numstat/ls-files failures above
			// already warn about.
			if rerr == nil {
				rerr = os.ErrNotExist
			}
			warnings = append(warnings, fmt.Sprintf("%s: line counts unavailable: %v", rel, rerr))
			continue
		}
		added, deleted := diff.LineCounts(nil, content)
		out = append(out, pathFile{path: rel, added: added, deleted: deleted})
	}
	return out, warnings
}

// sortResults orders targets alphabetically by file, then ascending by
// position within that file, with the anchor name as a final tiebreak so the
// order is total and every run of an unchanged tree prints the same thing.
func sortResults(results []TargetResult) {
	slices.SortStableFunc(results, func(a, b TargetResult) int {
		return cmp.Or(
			cmp.Compare(a.Path, b.Path),
			cmp.Compare(a.start, b.start),
			cmp.Compare(a.Target.Symbol.Anchor, b.Target.Symbol.Anchor),
		)
	})
}

// FileBlob is one symbol-targeted file as the plan would stage it: the base
// blob and the synthesized one, byte for byte what Apply writes.
type FileBlob struct {
	Path     string
	Old, New []byte
	// Created is true when the base has no such file; Deleted when the
	// synthesized result removes it.
	Created, Deleted bool
}

// Blobs reports the base and synthesized content of every file a symbol
// target touched, in plan order. Pathspec targets stage through git add and
// have no synthesized blob, so they are absent.
func (p *Plan) Blobs() []FileBlob {
	out := make([]FileBlob, 0, len(p.files))
	for _, fp := range p.files {
		content := inheritEOF(fp, applyEdits(fp.headSrc, fp.ops))
		out = append(out, FileBlob{
			Path:    fp.path,
			Old:     fp.headSrc,
			New:     content,
			Created: !fp.headExists,
			Deleted: !fp.worktreeExists && len(content) == 0,
		})
	}
	return out
}
