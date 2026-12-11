package diff

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// Run resolves opts' scope, enumerates every changed file within it, builds
// each file's report, applies --sym/--file filtering, and returns the
// result in a stable order ready for RenderText or RenderPorcelain.
func Run(ctx context.Context, repo *gitx.Repo, root string, opts Options) (*Report, error) {
	scope, err := ResolveScope(ctx, repo, opts)
	if err != nil {
		return nil, err
	}

	canonicalSyms, ordinals, err := validateSyms(ctx, repo, root, scope, opts.Syms)
	if err != nil {
		return nil, err
	}

	// git's own "<blob> <blob>" two-argument form (RevPaths' own NumstatArgs)
	// takes no trailing pathspec at all -- unlike every other diff form,
	// its usage string has no "[--] <path>" tail -- and there is nothing
	// to further scope anyway: the two blob refs already name the one file
	// completely. --sym still narrows rendering afterward (applyFilters);
	// only the git-level pathspec is skipped here.
	var pathspecs []string
	if len(opts.RevPaths) != 2 {
		pathspecs = effectivePathspecs(ctx, repo, opts, scope)
	}

	// One argument list for the numstat and the patch, so both cover the
	// identical comparison and pathspec filter. ExtraDiffArgs are options
	// rgit built itself, so they sit before withPathspecs' separator.
	diffArgs := slices.Concat(opts.ExtraDiffArgs, withPathspecs(scope.NumstatArgs, pathspecs))
	entries, err := repo.DiffRawNumstat(ctx, diffArgs...)
	if err != nil {
		return nil, err
	}

	report := &Report{Ordinals: ordinals}
	if opts.Patch {
		patchArgs := slices.Concat(opts.PatchArgs, diffArgs)
		report.writePatch = func(w io.Writer) error {
			return repo.DiffPatchTo(ctx, w, patchArgs...)
		}
		if opts.SymPatch != nil {
			report.writePatch = opts.SymPatch
		}
	}
	// A container-escalation notice is only worth printing when --sym is
	// narrowing the listing: with no filter every sibling member already
	// has its own row, so the notice would just repeat what is already
	// visible instead of surfacing something a filtered view would hide.
	symFiltered := len(canonicalSyms) > 0

	unmerged, err := unmergedFor(ctx, repo, scope)
	if err != nil {
		return nil, err
	}
	// Blobs are fetched a window of files at a time and dropped before the
	// next, so memory follows the window and not the size of the diff.
	windows, err := blobWindows(ctx, repo, scope, entries, prefetchBudget)
	if err != nil {
		return nil, err
	}
	var trackedFiles []FileReport
	var trackedWarnings []string
	for _, window := range windows {
		cache, err := prefetchBlobs(ctx, repo, scope, unmerged, window)
		if err != nil {
			return nil, err
		}
		files, warnings, err := parallelFileReports(ctx, len(window), func(i int) (*FileReport, []string, error) {
			return buildFileReport(ctx, repo, root, scope, window[i], symFiltered, spaceMode(opts.ExtraDiffArgs), cache)
		})
		if err != nil {
			return nil, err
		}
		trackedFiles = append(trackedFiles, files...)
		trackedWarnings = append(trackedWarnings, warnings...)
	}
	renamedFrom := map[string]string{}
	for _, e := range entries {
		if e.OldPath != "" {
			renamedFrom[e.Path] = e.OldPath
		}
	}
	for i := range trackedFiles {
		trackedFiles[i].OldPath = renamedFrom[trackedFiles[i].Path]
	}
	// git's numstat lists a conflicted path once per side.
	seenUnmerged := map[string]bool{}
	trackedFiles = slices.DeleteFunc(trackedFiles, func(f FileReport) bool {
		if len(f.Rows) != 1 || f.Rows[0].Status != StatusUnmerged {
			return false
		}
		dup := seenUnmerged[f.Path]
		seenUnmerged[f.Path] = true
		return dup
	})
	report.Files = append(report.Files, trackedFiles...)
	report.Warnings = append(report.Warnings, trackedWarnings...)

	if scope.IncludeUntracked {
		untracked, uerr := repo.LsFilesOthers(ctx, withPathspecs(nil, pathspecs)...)
		if uerr != nil {
			return nil, uerr
		}
		untrackedFiles, untrackedWarnings, uerr := parallelFileReports(ctx, len(untracked), func(i int) (*FileReport, []string, error) {
			return buildUntrackedReport(ctx, repo, root, untracked[i], symFiltered)
		})
		if uerr != nil {
			return nil, uerr
		}
		report.Files = append(report.Files, untrackedFiles...)
		report.Warnings = append(report.Warnings, untrackedWarnings...)
	}

	applyFilters(report, canonicalSyms)
	sortReport(report)
	return report, nil
}

// spaceMode is the whitespace flag among git's diff args, "" when none.
func spaceMode(args []string) string {
	for _, a := range []string{"-w", "-b"} {
		if slices.Contains(args, a) {
			return a
		}
	}
	return ""
}

// maxConcurrentFileReports bounds how many buildFileReport/buildUntrackedReport
// calls parallelFileReports runs at once, so a commit touching hundreds of
// files does not start hundreds of parses at once.
const maxConcurrentFileReports = 8

// prefetchBudget is how many bytes of blobs are held at once. Each window
// costs one `git cat-file --batch` process. A variable so a test can shrink it.
var prefetchBudget int64 = 256 << 20

var openForReport = resolve.OpenContext

func parseStopped(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}

// parallelFileReports runs build(0)..build(n-1) with bounded concurrency and
// merges their results in index order, so the caller's own report ordering
// never depends on which goroutine happened to finish first --
// docs/CODES.md's output-record ordering guarantee is upheld by sortReport
// downstream regardless, but merging in order here keeps this function's own
// behaviour deterministic and its error the same one a sequential loop would
// have returned first.
//
// build's own callees -- resolve.Open (internal/resolve/resolver.go's
// parserCacheMu) and the cached blobCache (read-only once prefetchBlobs
// returns) -- are each already safe for concurrent use; this function does not gain
// any synchronization from being the caller, it exists only to bound
// fan-out and merge results back into one, ordered set of return values.
func parallelFileReports(ctx context.Context, n int, build func(i int) (*FileReport, []string, error)) ([]FileReport, []string, error) {
	if n == 0 {
		return nil, nil, nil
	}

	type result struct {
		fr       *FileReport
		warnings []string
		err      error
	}
	results := make([]result, n)

	sem := make(chan struct{}, maxConcurrentFileReports)
	var wg sync.WaitGroup
loop:
	for i := range n {
		select {
		case <-ctx.Done():
			break loop
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			fr, warnings, err := build(i)
			results[i] = result{fr: fr, warnings: warnings, err: err}
		}(i)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	var files []FileReport
	var warnings []string
	for _, r := range results {
		if r.err != nil {
			return nil, nil, r.err
		}
		if r.fr != nil {
			files = append(files, *r.fr)
		}
		warnings = append(warnings, r.warnings...)
	}
	return files, warnings, nil
}

// buildFileReport classifies one changed path and dispatches to the right
// row shape: BINARY and MODE short-circuit before any grammar lookup (a
// mode-only change has zero content diff to attribute, and a binary file
// has none to attempt); an unsupported language falls back to the file's
// numstat total under StatusNoSymbols; everything else parses each side
// exactly once and goes through attributeSymbolsOpen,
// sharing that one parse of newSrc between them instead of each opening
// its own -- the held-parse gain, applied
// here the same way internal/synth already holds one *resolve.File per
// side across every anchor it resolves.
//
// warnings are returned rather than written into a shared
// *Report directly: parallelFileReports runs many of these concurrently, and
// a shared Report's Warnings slice would be a data race under
// that fan-out (the sequential loop this replaced could get away with it,
// concurrent callers cannot) -- the caller merges every call's own return
// values back into the one Report once all of them have finished.
func buildFileReport(ctx context.Context, repo *gitx.Repo, root string, scope Scope, e gitx.NumstatEntry, symFiltered bool, ignoreSpace string, cache *blobCache) (fr *FileReport, warnings []string, err error) {
	oldPath, newPath := entryPaths(e)
	addedStr, deletedStr := e.Added, e.Deleted
	// The worktree copy of a conflicted path is conflict markers, not code.
	if cache != nil && cache.unmerged[newPath] {
		return &FileReport{Path: newPath, Rows: []Row{{Status: StatusUnmerged, Added: "0", Deleted: "0"}}}, nil, nil
	}
	if addedStr == "-" && deletedStr == "-" {
		return &FileReport{Path: newPath, Rows: []Row{{Status: StatusBinary, Added: "-", Deleted: "-"}}}, nil, nil
	}

	added, err := strconv.Atoi(addedStr)
	if err != nil {
		return nil, nil, fmt.Errorf("diff: malformed numstat added count %q for %s", addedStr, newPath)
	}
	deleted, err := strconv.Atoi(deletedStr)
	if err != nil {
		return nil, nil, fmt.Errorf("diff: malformed numstat deleted count %q for %s", deletedStr, newPath)
	}

	if added == 0 && deleted == 0 {
		fr, merr := zeroCountReport(ctx, repo, root, scope, oldPath, newPath, e)
		return fr, nil, merr
	}

	ignoreCase, err := repo.IgnoreCase(ctx)
	if err != nil {
		return nil, nil, err
	}

	// Grammar follows the same sides the rest of this report reads: New
	// first (worktree / index / revision), then Old so a deleted
	// extensionless script still keeps the interpreter that blob carried.
	lang, ok, _, langErr := resolve.LanguageForPathFolding(root, newPath, ignoreCase, resolve.FirstShebangSample(
		shebangSample(ctx, repo, root, newPath, scope.New, cache),
		shebangSample(ctx, repo, root, oldPath, scope.Old, cache),
	))
	if langErr != nil {
		return nil, nil, langErr
	}
	if !ok {
		return &FileReport{Path: newPath, Rows: []Row{{Status: StatusNoSymbols, Added: addedStr, Deleted: deletedStr}}}, nil, nil
	}

	// A symlink's content is its target text, not the target's source: git's
	// counts are the whole answer, and reading through the link can escape
	// the repo or hit a directory.
	if link, lerr := eitherSideIsLink(ctx, repo, root, scope, oldPath, newPath, e); lerr != nil || link {
		return noSymbolsReport(newPath, addedStr, deletedStr), nil, lerr
	}

	oldSrc, _, oldTooLarge, err := scope.Old.readBounded(ctx, repo, root, oldPath, cache)
	if err != nil {
		return nil, nil, err
	}
	newSrc, _, newTooLarge, err := scope.New.readBounded(ctx, repo, root, newPath, cache)
	if err != nil {
		return nil, nil, err
	}
	if oldTooLarge || newTooLarge {
		// Too big for the batched read: there is no per-symbol answer to give
		// without holding the whole blob, and git already reported the change
		// at file level. Reading it anyway was the whole cost this cap exists
		// to avoid, so the file reports as one unsymbolic row with git's own
		// counts.
		return &FileReport{Path: newPath, Rows: []Row{{Status: StatusNoSymbols, Added: addedStr, Deleted: deletedStr}}}, nil, nil
	}

	oldFile, err := openForReport(ctx, lang, oldSrc)
	if err != nil {
		if parseStopped(err) {
			return noSymbolsReport(newPath, addedStr, deletedStr), []string{newPath + ": " + err.Error()}, nil
		}
		return nil, nil, err
	}
	defer oldFile.Close()
	newFile, err := openForReport(ctx, lang, newSrc)
	if err != nil {
		if parseStopped(err) {
			return noSymbolsReport(newPath, addedStr, deletedStr), []string{newPath + ": " + err.Error()}, nil
		}
		return nil, nil, err
	}
	defer newFile.Close()

	rows, notices := attributeSymbolsOpen(lang, oldSrc, newSrc, oldFile, newFile, added, deleted, ignoreSpace, symFiltered)
	if symFiltered {
		for _, n := range notices {
			warnings = append(warnings, newPath+": "+n)
		}
	}
	if len(rows) == 0 {
		return nil, warnings, nil
	}
	return &FileReport{Path: newPath, Rows: collapseStructured(lang, rows, symFiltered), lang: lang.Name(), structured: resolve.IsStructuredData(lang)}, warnings, nil
}

// collapseStructured folds a JSON/YAML/TOML file's per-key rows to the one
// path-only row rendering would reduce them to anyway (rowsForRender), so a
// report never holds a row per key of a multi-megabyte data file. --sym keeps
// the rows: applyFilters matches them by key.
func collapseStructured(lang resolve.Language, rows []Row, symFiltered bool) []Row {
	if symFiltered || !resolve.IsStructuredData(lang) || len(rows) == 0 || (len(rows) == 1 && rows[0].Symbol == "") {
		return rows
	}
	return []Row{pathOnlyRow(rows)}
}

// buildUntrackedReport attributes a file git does not track at all by
// symbol, the same MOD/(unanchorable) rows a brand-new tracked file gets
// (buildFileReport's oldSrc==nil path): there is no HEAD blob to diff
// against, so every declared symbol's own extent is wholly new, exactly
// what attributeSymbolsOpen already computes when the old side is empty.
// Counted directly from the worktree file rather than via `git diff
// --no-index`, whose exit-1-on-differences convention (unlike every other
// `git diff` invocation this package makes) would otherwise have to be
// special-cased.
//
// A binary file or one whose language has no grammar keeps the single
// collapsed StatusUntracked row -- there is nothing to split out, and for
// an unsupported language HintSymbol still points a caller at --sym/--file.
//
// warnings are returned rather than written into a shared
// *Report, the same reason buildFileReport's own signature does -- see its
// doc comment.
func buildUntrackedReport(ctx context.Context, repo *gitx.Repo, root, path string, symFiltered bool) (fr *FileReport, warnings []string, err error) {
	// ls-files --others named this path a moment ago, so a failure to read
	// it now means it changed underneath the listing -- removed, or made
	// unreadable, in between. Skipping it with a warning is what the same
	// race on the same listing already does in synth's preview counts;
	// returning the error instead let one vanished temp file fail the whole
	// report, every other file included.
	content, exists, err := util.ReadUntracked(root, path)
	if !exists {
		reason := "no longer present"
		if err != nil {
			reason = err.Error()
		}
		return nil, []string{fmt.Sprintf("%s: untracked file skipped: %s", path, reason)}, nil
	}
	if fi, lerr := os.Lstat(filepath.Join(root, path)); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		// The row counts the link's target text, as commit does; the target's own symbols are not the link's.
		return &FileReport{Path: path, Rows: []Row{{Status: StatusUntracked, Added: strconv.Itoa(countLines(content)), Deleted: "0"}}}, nil, nil
	}
	if util.LooksBinary(content) {
		return &FileReport{Path: path, Rows: []Row{{Status: StatusUntracked, Added: "-", Deleted: "-"}}}, nil, nil
	}

	ignoreCase, err := repo.IgnoreCase(ctx)
	if err != nil {
		return nil, nil, err
	}

	// content is already fully read above (needed for the binary check and
	// line count regardless), so ForPath's shebang fallback costs nothing
	// extra here -- unlike the other two call sites, there is no separate
	// bounded peek to reason about.
	lang, ok := resolve.ForPathFolding(path, content, ignoreCase)
	if !ok {
		return &FileReport{Path: path, Rows: []Row{{Status: StatusUntracked, Added: strconv.Itoa(countLines(content)), Deleted: "0"}}}, nil, nil
	}

	newFile, err := openForReport(ctx, lang, content)
	if err != nil {
		if parseStopped(err) {
			return &FileReport{Path: path, Rows: []Row{{Status: StatusUntracked, Added: strconv.Itoa(countLines(content)), Deleted: "0"}}}, []string{path + ": " + err.Error()}, nil
		}
		return nil, nil, err
	}
	defer newFile.Close()
	oldFile, err := openForReport(ctx, lang, nil)
	if err != nil {
		if parseStopped(err) {
			return &FileReport{Path: path, Rows: []Row{{Status: StatusUntracked, Added: strconv.Itoa(countLines(content)), Deleted: "0"}}}, []string{path + ": " + err.Error()}, nil
		}
		return nil, nil, err
	}
	defer oldFile.Close()

	rows, notices := attributeSymbolsOpen(lang, nil, content, oldFile, newFile, countLines(content), 0, "", symFiltered)
	if symFiltered {
		for _, n := range notices {
			warnings = append(warnings, path+": "+n)
		}
	}
	if len(rows) == 0 {
		// No declarations to attribute (an empty file): fall back to the
		// collapsed row rather than an empty Rows slice.
		return &FileReport{Path: path, Rows: []Row{{Status: StatusUntracked, Added: strconv.Itoa(countLines(content)), Deleted: "0"}}}, warnings, nil
	}
	return &FileReport{Path: path, Rows: collapseStructured(lang, rows, symFiltered), lang: lang.Name(), structured: resolve.IsStructuredData(lang)}, warnings, nil
}

// formatModeNote renders "644->755"-shaped mode notes from git's full
// 6-digit modes, using "?" for a side that has no entry at all — reachable
// only if a mode-only numstat row somehow named a path absent from both
// sides, which git itself would not produce.
func formatModeNote(oldMode string, oldFound bool, newMode string, newFound bool) string {
	trim := func(m string) string {
		if len(m) > 3 {
			return m[len(m)-3:]
		}
		return m
	}
	o, n := "?", "?"
	if oldFound {
		o = trim(oldMode)
	}
	if newFound {
		n = trim(newMode)
	}
	return o + "->" + n
}

// effectivePathspecs unions --file/bare-pathspec targets with --sym/bare-
// anchor targets' own files, so the git-level query only ever has to look
// at files that could possibly appear in the filtered output.
func effectivePathspecs(ctx context.Context, repo *gitx.Repo, opts Options, scope Scope) []string {
	var revs []string
	for _, side := range []contentSide{scope.Old, scope.New} {
		if side.kind == sideRev {
			revs = append(revs, side.rev)
		}
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, f := range opts.Files {
		add(repo.LiteralPathspec(ctx, f, revs...))
	}
	for _, s := range opts.Syms {
		add(s.File)
	}
	return out
}

// withPathspecs builds the final argument list both diff readers are given:
// the scope's own git options first, then --end-of-options, then its
// revisions, then -- and the pathspecs.
//
// --end-of-options is what stops a revision from being read as another of
// git diff's own options: several of those write files (--output=<path>) or
// run a configured external command (--ext-diff), and a read-only report
// must never reach either through a value the caller supplied. ResolveScope
// refuses a dash-leading range before this point; the separator is the same
// guarantee for every other revision spelling. Only --staged is ever an
// option in args (the staged scope), so everything else is left behind the
// separator, including a revision that happens to begin with "-".
func withPathspecs(args, pathspecs []string) []string {
	options := 0
	for options < len(args) && args[options] == "--staged" {
		options++
	}
	out := make([]string, 0, len(args)+2+len(pathspecs))
	out = append(out, args[:options]...)
	out = append(out, "--end-of-options")
	out = append(out, args[options:]...)
	if len(pathspecs) == 0 {
		return out
	}
	out = append(out, "--")
	out = append(out, pathspecs...)
	return out
}

// validateSyms confirms every --sym/bare-anchor filter opts named actually
// resolves against the applicable side of scope, before any rendering
// happens, and returns each one rewritten to the canonical anchor it
// resolved to. Without the resolve step, a typo in a --sym value was
// indistinguishable from "that symbol is clean": applyFilters only ever
// drops rows that do not match, so a name nothing resolves to and a name
// whose symbol has simply not changed both rendered as the same empty,
// exit-0 output -- inverting the check-before-commit workflow rgit diff
// exists to serve.
//
// The rewrite exists because applyFilters matches against Row.Symbol, which
// is always the canonical spelling rgit itself emits (resolve.DeclOrder) --
// never gopls's "(*A).Get" receiver spelling or a Markdown heading's raw
// text, both of which resolve.Resolve accepts on input but never produces on
// output (docs/ANCHORS.md). Filtering on the caller's literal string left
// those two accepted-on-input spellings resolving successfully (this
// function returns no error) while silently matching zero rows -- the exact
// hazard this function already exists to prevent, just one step later in
// the pipeline.
//
// This applies only to --sym/bare-anchor (rgit's own invention, where git
// has no opinion): a --file/bare-pathspec naming a file that does not exist
// keeps matching plain `git diff -- nosuch.py`'s own silent exit 0
// (AGENTS.md's one invariant).
func validateSyms(ctx context.Context, repo *gitx.Repo, root string, scope Scope, syms []SymRef) ([]SymRef, []SymRef, error) {
	canonical := make([]SymRef, len(syms))
	var ordinals []SymRef
	// One read and one parse per file, however many of its symbols are named.
	sources := map[string]*symSource{}
	defer func() {
		for _, src := range sources {
			src.close()
		}
	}()
	for i, s := range syms {
		src := sources[s.File]
		if src == nil {
			var err error
			if src, err = openSymSource(ctx, repo, root, scope, s.File); err != nil {
				return nil, nil, err
			}
			sources[s.File] = src
		}
		res, err := src.resolve(s)
		if err != nil {
			return nil, nil, err
		}
		canonical[i] = SymRef{File: s.File, Name: res.Anchor}
		if res.IsOrdinal() {
			ordinals = append(ordinals, s)
		}
	}
	return canonical, ordinals, nil
}

// validateSym resolves one anchor against whichever side of scope actually
// has the file, preferring New (the side a caller is normally asking "what
// changed" about) and falling back to Old for an anchor that only exists on
// a since-deleted side, and returns its resolution. A
// file present on neither side reads the same as an empty source: resolving
// any name against it fails exactly the way a real but absent symbol would,
// with the identical "unresolved" message rgit commit already produces for
// the same anchor (internal/resolve.ResolveError), so a missing file and a
// missing symbol need no separate message shape.
func validateSym(ctx context.Context, repo *gitx.Repo, root string, scope Scope, s SymRef) (*resolve.Resolution, error) {
	src, err := openSymSource(ctx, repo, root, scope, s.File)
	if err != nil {
		return nil, err
	}
	defer src.close()
	return src.resolve(s)
}

// symSource is one --sym file, read and parsed once for every anchor named
// in it. f is nil for a file with no grammar.
type symSource struct {
	lang resolve.Language
	src  []byte
	f    *resolve.File
}

// openSymSource is validateSym's read of file.
func openSymSource(ctx context.Context, repo *gitx.Repo, root string, scope Scope, file string) (*symSource, error) {
	s := SymRef{File: file}
	ignoreCase, err := repo.IgnoreCase(ctx)
	if err != nil {
		return nil, err
	}

	lang, ok, _, langErr := resolve.LanguageForPathFolding(root, s.File, ignoreCase, resolve.FirstShebangSample(
		shebangSample(ctx, repo, root, s.File, scope.New, nil),
		shebangSample(ctx, repo, root, s.File, scope.Old, nil),
	))
	if langErr != nil {
		return nil, langErr
	}
	if !ok {
		return &symSource{}, nil
	}

	// Unbatched: this validates the (typically few) explicit --sym targets
	// before the main file loop even runs, not once per changed file, so
	// there is nothing here worth batching the way buildFileReport's own
	// loop is (prefetchBlobs, above).
	// A symlink has no symbols of its own, and reading it would follow the
	// target: treat it as empty source so the anchor reports unresolved.
	readSrc := func(side contentSide) ([]byte, bool, error) {
		if link, err := side.isLink(ctx, repo, root, s.File, ""); err != nil || link {
			return nil, link, err
		}
		return side.read(ctx, repo, root, s.File, nil)
	}
	src, exists, err := readSrc(scope.New)
	if err != nil {
		return nil, err
	}
	if !exists {
		src, _, err = readSrc(scope.Old)
		if err != nil {
			return nil, err
		}
	}

	f, err := resolve.OpenContext(ctx, lang, src)
	if err != nil {
		return nil, err
	}
	return &symSource{lang: lang, src: src, f: f}, nil
}

func (o *symSource) close() {
	if o.f != nil {
		o.f.Close()
	}
}

// resolve is validateSym's answer for one anchor of the opened file.
func (o *symSource) resolve(s SymRef) (*resolve.Resolution, error) {
	if o.f == nil {
		// No grammar to resolve against at all -- rgit commit's own exit 9
		// ("unsupported language for a symbol anchor") is the closer match
		// than pretending the name might resolve. Path is set here (and
		// below) so runDiff (internal/app/diff.go) can recover the failed
		// anchor's own file straight from the error, rather than matching
		// ResolveError.Anchor's bare name back against its own --sym list --
		// the fragile lookup that broke whenever two files shared a bare
		// symbol name (resolve.ResolveError's own doc comment).
		return nil, &resolve.ResolveError{Code: exitcode.UnsupportedLanguage, Anchor: s.Name, Path: s.File}
	}
	lang, src, f := o.lang, o.src, o.f
	res, err := f.Resolve(s.Name)
	if err != nil {
		// resolve.Resolve's own *ResolveError construction sites have no
		// path argument to attach one from; validateSym is the one place
		// that path is in scope for this particular failure, so it is
		// filled in here rather than left for every caller of Resolve to
		// do without.
		if rerr, ok := resolve.AsResolveError(err); ok {
			rerr.Path = s.File
		}
		return nil, err
	}
	if !res.Pseudo && (lang.Name() == "css" || lang.Name() == "scss" || lang.Name() == "typescript" || lang.Name() == "tsx") {
		regions := resolveRegions(lang, src, f)
		for _, r := range regions {
			if r.ext == res.Extent {
				res.Anchor = r.name
				break
			}
		}
	}
	return res, nil
}

// applyFilters implements docs/USAGE.md's "--sym and --file filter output
// to specific targets; when filtered by --sym, (unanchorable) hunks in
// that file are omitted." A --file-only filter needs no Go-side pass at
// all: it already scoped the git-level query, so every row of every
// surviving file is shown, unanchorable included.
//
// syms must already be canonical (validateSyms' return value, never
// opts.Syms directly): Row.Symbol is always rgit's own emitted spelling, and
// matching it against a caller's raw input would silently drop every row for
// an accepted-on-input alias (docs/ANCHORS.md's gopls and Markdown
// raw-heading spellings).
func applyFilters(report *Report, syms []SymRef) {
	if len(syms) == 0 {
		return
	}
	want := map[string]map[string]bool{}
	for _, s := range syms {
		if want[s.File] == nil {
			want[s.File] = map[string]bool{}
		}
		want[s.File][s.Name] = true
	}

	kept := report.Files[:0]
	for _, f := range report.Files {
		names, ok := want[f.Path]
		if !ok {
			continue
		}
		var rows []Row
		for _, r := range f.Rows {
			if r.Symbol != "" && names[r.Symbol] {
				rows = append(rows, r)
			}
		}
		if len(rows) > 0 {
			f.Rows = rows
			kept = append(kept, f)
		}
	}
	report.Files = kept
}

// sortReport orders files by path, the "stable ordering" docs/USAGE.md §
// Output promises for --porcelain. Tracked and untracked files are
// discovered via two independent git calls with no shared ordering
// guarantee, so this is the one place that ordering is actually decided.
func sortReport(report *Report) {
	slices.SortFunc(report.Files, func(a, b FileReport) int { return cmp.Compare(a.Path, b.Path) })
}

// shebangSample is the first bytes of path on side, taken from cache when the
// blob is already held there (cache may be nil).
func shebangSample(ctx context.Context, repo *gitx.Repo, root, path string, side contentSide, cache *blobCache) resolve.HeadShebangSample {
	switch side.kind {
	case sideWorktree:
		return resolve.WorktreeShebangSample(root, path)
	case sideIndex, sideRev:
		// rev is "" for the index side, which is how CatFile names it too.
		return func() ([]byte, bool, error) {
			if res, ok := cache.lookup(side.rev, path); ok && !res.TooLarge {
				return res.Content[:min(len(res.Content), resolve.ShebangPeekBytes)], res.Exists, nil
			}
			return repo.CatFileSample(ctx, side.rev, path, resolve.ShebangPeekBytes)
		}
	default:
		return nil
	}
}
