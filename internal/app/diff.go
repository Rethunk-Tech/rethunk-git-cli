// Package app implements the `rgit diff` command surface: flag parsing, validation, and dispatch
// into internal/diff. Flags and exit codes are specified in docs/USAGE.md.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/cli"
	diffpkg "github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

// diffCommittable is docs/USAGE.md § Flags' --exit-code/--quiet value:
// "exit 1 when anything is committable, 0 when clean". It mirrors git's own
// --exit-code convention and is deliberately not in exitcode's named table
// — unlike every other exit status there, its meaning is conditional on a
// flag rather than fixed.
const diffCommittable exitcode.Code = 1

// diffFlags mirrors the `rgit diff` flag surface in docs/USAGE.md § Flags.
type diffFlags struct {
	unstaged     bool
	staged       bool
	rangeFlag    string
	porcelain    bool
	asJSON       bool
	exitCode     bool
	quiet        bool
	patch        bool
	pathspecFile string
	pathspecNUL  bool
	stat         bool
	nameOnly     bool
	nameStatus   bool
	ignoreSpace  bool
	unified      int
	unifiedSet   bool
	ignoreSpaceB bool
	ignoreBlank  bool
	noColor      bool
	color        string
	syms         []string
	files        []string
}

func runDiff(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	var f diffFlags
	fs := newTargetFlagSet("diff", &f.syms, &f.files)
	registerDiffFlags(fs, &f)

	help := "usage: rgit diff [flags] [target...]\n\n" +
		"Show what is committable -- staged, unstaged, and untracked -- broken\n" +
		"down by symbol. Filter with a FILE:NAME anchor or a pathspec.\n\n" +
		fs.FlagUsages() +
		"\nFull reference: docs/USAGE.md\n"
	if code, done := parseFlagsOrHelp(fs, args, stdout, stderr, help); done {
		return code
	}

	patchTyped := f.patch
	f.unifiedSet = fs.Changed("unified")
	if f.unifiedSet {
		if f.unified < 0 {
			fmt.Fprintln(stderr, "rgit: -U takes a non-negative line count")
			return exitcode.InvalidUsage
		}
		// As in git, asking for context lines asks for the patch.
		f.patch = true
	}
	if f.staged && f.rangeFlag != "" {
		fmt.Fprintln(stderr, "rgit: --staged and --range are mutually exclusive")
		return exitcode.InvalidUsage
	}
	if f.staged && f.unstaged {
		fmt.Fprintln(stderr, "rgit: --staged and --unstaged are mutually exclusive")
		return exitcode.InvalidUsage
	}
	asJSON := jsonFlag(ctx) || f.asJSON
	if refuseUnifiedFormat(&f, patchTyped, asJSON, stderr) {
		return exitcode.InvalidUsage
	}
	if code := refuseDiffFormatConflict(f.porcelain, asJSON, f.patch, f.quiet, stderr); code != exitcode.Success {
		return code
	}
	if (f.nameOnly || f.nameStatus) && (f.nameOnly && f.nameStatus || f.porcelain || asJSON || f.patch) {
		fmt.Fprintln(stderr, "rgit: --name-only and --name-status are exclusive with each other and with --porcelain, --json and --patch")
		return exitcode.InvalidUsage
	}
	if f.pathspecNUL && f.pathspecFile == "" {
		fmt.Fprintln(stderr, "rgit: --pathspec-file-nul requires --pathspec-from-file")
		return exitcode.InvalidUsage
	}

	positionals := restoreDoubleDash(fs)
	if f.pathspecFile != "" {
		pathspecs, err := readPathspecFile(dir, f.pathspecFile, f.pathspecNUL)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: reading pathspec file: %v\n", err)
			return exitcode.GitFailure
		}
		positionals = append(positionals, pathspecs...)
	}

	root, prefix, repo, code := openRepo(ctx, dir, stderr)
	if code != exitcode.Success {
		hintRepoForTargets(ctx, stderr, "diff", dir, slices.Concat(positionals, f.syms, f.files))
		return code
	}

	opts, code := buildDiffOptions(ctx, &f, positionals, root, prefix, repo, stderr)
	if code != exitcode.Success {
		return code
	}

	report, err := diffpkg.Run(ctx, repo, root, opts)
	if err != nil {
		fold, _ := repo.IgnoreCase(ctx)
		return diffRunFailure(err, stderr, fold)
	}

	// Reported, never fatal: the identical disagreement is exit 6 at commit
	// time, and the point of saying so here is that the caller finds out
	// while reading the diff rather than mid-commit.
	for _, w := range report.Warnings {
		fmt.Fprintf(stderr, "[warning] %s\n", w)
	}
	// diffpkg.Run above already resolved every entry in allSyms successfully
	// (a failure returned above instead), so any that is ordinal-shaped is
	// commit's own advisory, surfaced here too rather than only at stage time.
	for _, s := range report.Ordinals {
		warnOrdinalAnchor(stderr, s.File, s.Name)
	}

	dirty := report.Dirty()
	if code := writeDiffReport(&f, asJSON, report, stdout, stderr); code != exitcode.Success {
		return code
	}

	if (f.quiet || f.exitCode) && dirty {
		return diffCommittable
	}
	return exitcode.Success
}

func registerDiffFlags(fs *pflag.FlagSet, f *diffFlags) {
	fs.BoolVar(&f.unstaged, "unstaged", false, "worktree vs index (git's bare diff)")
	fs.BoolVar(&f.staged, "staged", false, "index vs HEAD")
	fs.BoolVar(&f.staged, "cached", false, "alias for --staged")
	fs.StringVar(&f.rangeFlag, "range", "", "explicit form of a positional revision range")
	fs.BoolVar(&f.porcelain, "porcelain", false, "stable tab-separated records")
	fs.BoolVar(&f.asJSON, "json", false, "one JSON object of the porcelain rows")
	fs.BoolVar(&f.exitCode, "exit-code", false, "exit 1 when anything is committable")
	fs.BoolVar(&f.quiet, "quiet", false, "implies --exit-code and suppresses output")
	fs.BoolVarP(&f.patch, "patch", "p", false, "include the real patch body")
	fs.BoolVar(&f.stat, "stat", false, "accepted; rows already carry +N/-M")
	fs.BoolVar(&f.nameOnly, "name-only", false, "one line per changed file")
	fs.BoolVar(&f.nameStatus, "name-status", false, "FILE<TAB>STATUS, one line per status a file's rows carry")
	fs.BoolVarP(&f.ignoreSpace, "ignore-all-space", "w", false, "ignore whitespace in file totals and the patch")
	fs.BoolVarP(&f.ignoreSpaceB, "ignore-space-change", "b", false, "ignore changes in the amount of whitespace in file totals and the patch")
	fs.BoolVar(&f.ignoreBlank, "ignore-blank-lines", false, "ignore blank-line-only changes in file totals and the patch")
	fs.BoolVar(&f.noColor, "no-color", false, "never colour the patch")
	fs.StringVar(&f.color, "color", "", "colour the patch: `when` is always, never or auto")
	fs.Lookup("color").NoOptDefVal = "always"
	fs.IntVarP(&f.unified, "unified", "U", 0, "patch with `n` lines of context")
	fs.StringVar(&f.pathspecFile, "pathspec-from-file", "", "read targets from a file, or - for stdin")
	fs.BoolVar(&f.pathspecNUL, "pathspec-file-nul", false, "separate pathspec-file targets with NUL")
}

// buildDiffOptions classifies the positionals and flags into diff options,
// resolving every path against the invocation prefix.
func buildDiffOptions(ctx context.Context, f *diffFlags, positionals []string, root, prefix string, repo *gitx.Repo, stderr io.Writer) (diffpkg.Options, exitcode.Code) {
	checker := cli.GitPathChecker{Root: root, Prefix: prefix, Repo: repo}

	if f.rangeFlag != "" {
		checker.ExtraRevs = diffpkg.RangeEnds(f.rangeFlag)
	}
	// Revisions named as separate positionals are range ends too, and must be
	// known before a ".."-bearing path is tested against them.
	revs := cli.GitRevisionResolver{Repo: repo, Memo: map[string]bool{}}
	positionals = expandParentShorthand(ctx, positionals, &checker, revs)
	for _, a := range positionals {
		if a == "--" {
			break
		}
		if strings.Contains(a, "..") || strings.Contains(a, ":") {
			continue
		}
		ok, err := revs.ResolvesAsRevision(ctx, a)
		if err != nil {
			return diffpkg.Options{}, printClassifyError(stderr, err)
		}
		if ok {
			checker.ExtraRevs = append(checker.ExtraRevs, a)
		}
	}
	// Extends checker.ExtraRevs with the positional range's ends.
	rangeToken, rest, err := diffpkg.ExtractRangeToken(ctx, positionals, &checker)
	if err != nil {
		return diffpkg.Options{}, printClassifyError(stderr, err)
	}
	// ResolveScope refuses this before any of its own git calls. Surfaced
	// here, as soon as both sides are known, so classification does not
	// run first.
	if f.rangeFlag != "" && rangeToken != "" {
		_, err = diffpkg.ResolveScope(ctx, repo, diffpkg.Options{RangeFlag: f.rangeFlag, PositionalRange: rangeToken})
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return diffpkg.Options{}, exitcode.InvalidUsage
	}

	classified, err := cli.ClassifyArgs(ctx, rest, true, &checker, revs)
	if err != nil {
		return diffpkg.Options{}, printClassifyError(stderr, err)
	}

	revisions, files, syms, revPaths, err := diffpkg.BucketClassified(classified)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return diffpkg.Options{}, exitcode.InvalidUsage
	}
	// Same refusal as ResolveScope, which returns it before its git calls.
	// --staged and --range are already caught above with no repo call at
	// all; this is the rest -- --unstaged, and either flag against a bare
	// revision positional -- which cannot be known until classification
	// has resolved what the positionals are.
	if (f.staged || f.unstaged) && (f.rangeFlag != "" || rangeToken != "" || len(revisions) > 0) {
		_, err = diffpkg.ResolveScope(ctx, repo, diffpkg.Options{
			Staged:          f.staged,
			Unstaged:        f.unstaged,
			RangeFlag:       f.rangeFlag,
			PositionalRange: rangeToken,
			Revisions:       revisions,
		})
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return diffpkg.Options{}, exitcode.InvalidUsage
	}

	symFlags, err := symRefsFromFlag(ctx, f.syms, &checker)
	if err != nil {
		return diffpkg.Options{}, printClassifyError(stderr, err)
	}

	allFiles := slices.Concat(files, f.files)
	allSyms := slices.Concat(syms, symFlags)
	for i, p := range allFiles {
		resolved, err := repoPath(root, prefix, p)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return diffpkg.Options{}, exitcode.InvalidUsage
		}
		allFiles[i] = resolved
	}
	for i, s := range allSyms {
		resolved, err := repoPath(root, prefix, s.File)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return diffpkg.Options{}, exitcode.InvalidUsage
		}
		s.File = resolved
		allSyms[i] = s
	}

	// Same rule and same point in the flow as rgit commit: positionals and
	// flags have merged and every path carries the invocation prefix, so the
	// two spellings of the same contradiction are caught identically.
	anchorFiles := make([]string, 0, len(allSyms))
	for _, s := range allSyms {
		anchorFiles = append(anchorFiles, s.File)
	}
	if code := pathAnchorContradiction(ctx, repo, allFiles, anchorFiles, stderr); code != exitcode.Success {
		return diffpkg.Options{}, code
	}

	opts := diffpkg.Options{
		Staged:          f.staged,
		Unstaged:        f.unstaged,
		RangeFlag:       f.rangeFlag,
		PositionalRange: rangeToken,
		Revisions:       revisions,
		Files:           allFiles,
		Syms:            allSyms,
		RevPaths:        revPaths,
		// Skip fetching the patch entirely when output is suppressed by
		// --quiet: nothing would ever read it, so there is no reason to pay
		// for the extra `git diff` invocation.
		Patch: f.patch && !f.quiet,
	}
	f.forwardGitFlags(ctx, repo, root, &opts)
	return opts, exitcode.Success
}

// forwardGitFlags sets the options git diff itself implements.
func (f *diffFlags) forwardGitFlags(ctx context.Context, repo *gitx.Repo, root string, opts *diffpkg.Options) {
	if opts.Patch {
		opts.SymPatch = f.symPatchWriter(ctx, repo, root, *opts)
	}
	if f.ignoreSpace {
		opts.ExtraDiffArgs = append(opts.ExtraDiffArgs, "-w")
	}
	if f.ignoreSpaceB {
		opts.ExtraDiffArgs = append(opts.ExtraDiffArgs, "-b")
	}
	if f.ignoreBlank {
		opts.ExtraDiffArgs = append(opts.ExtraDiffArgs, "--ignore-blank-lines")
	}
	if f.unifiedSet {
		opts.PatchArgs = append(opts.PatchArgs, fmt.Sprintf("-U%d", f.unified))
	}
	// Colour only shapes the patch body; the numstat parse must stay plain.
	if f.noColor {
		opts.PatchArgs = append(opts.PatchArgs, "--no-color")
	}
	if f.color != "" {
		opts.PatchArgs = append(opts.PatchArgs, "--color="+f.color)
	}
}

// diffRunFailure maps an error from diffpkg.Run to its exit code.
func diffRunFailure(err error, stderr io.Writer, fold bool) exitcode.Code {
	if uerr, ok := errors.AsType[*diffpkg.UsageError](err); ok {
		fmt.Fprintf(stderr, "rgit: %v\n", uerr)
		return exitcode.InvalidUsage
	}
	if rerr, ok := errors.AsType[*diffpkg.RangeError](err); ok {
		fmt.Fprintf(stderr, "rgit: %v\n", rerr)
		return exitcode.GitFailure
	}
	// A --sym/bare-anchor value that does not resolve (internal/diff's
	// validateSyms): the same *resolve.ResolveError rgit commit produces
	// for the identical anchor, mapped through its own Code field rather
	// than a second table of what each code means (mapStageError in
	// internal/app/commit.go does the equivalent dispatch for commit).
	code, msg := resolveFailure(err, fold)
	fmt.Fprintf(stderr, "rgit: %s\n", msg)
	return code
}

func writeDiffReport(f *diffFlags, asJSON bool, report *diffpkg.Report, stdout, stderr io.Writer) exitcode.Code {
	if !f.quiet {
		switch {
		case asJSON:
			if err := writeDiffJSON(stdout, diffpkg.RenderPorcelain(report)); err != nil {
				fmt.Fprintf(stderr, "rgit: diff: %v\n", err)
				return exitcode.GitFailure
			}
		case f.nameOnly, f.nameStatus:
			writeDiffNames(stdout, diffpkg.RenderPorcelain(report), f.nameStatus)
		case f.porcelain:
			fmt.Fprint(stdout, diffpkg.RenderPorcelain(report))
		default:
			fmt.Fprint(stdout, diffpkg.RenderText(report))
			if f.patch {
				// Verbatim: the flag promises git's own patch body, and a
				// source line holding a form feed or an ESC is still that
				// patch's bytes -- stripping it would print a patch git
				// never produced, and one that would not apply.
				if err := writeVerbatimTo(stdout, report.WritePatch); err != nil {
					fmt.Fprintf(stderr, "rgit: cannot write: %v\n", err)
					return exitcode.GitFailure
				}
			}
		}
	}
	return exitcode.Success
}

// writeDiffNames prints the porcelain rows' FILE column once per file, or
// once per distinct FILE and STATUS pair. The status is the rows' own
// vocabulary: a file has no single git status letter here, since its rows
// are symbols.
func writeDiffNames(w io.Writer, porcelain string, withStatus bool) {
	seen := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimRight(porcelain, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 5 {
			continue
		}
		rec := fields[0]
		if withStatus {
			rec += "\t" + fields[2]
		}
		if !seen[rec] {
			seen[rec] = true
			fmt.Fprintln(w, rec)
		}
	}
}

// expandParentShorthand rewrites git's REV^! (the commit against its first
// parent) to the range REV^..REV, which the range rules already handle. A
// token it cannot check is left as typed: classification asks git the same
// questions next and reports the failure.
func expandParentShorthand(ctx context.Context, positionals []string, checker *cli.GitPathChecker, revs cli.GitRevisionResolver) []string {
	out := slices.Clone(positionals)
	for i, a := range out {
		if a == "--" {
			break
		}
		rev, ok := strings.CutSuffix(a, "^!")
		if !ok || rev == "" {
			continue
		}
		if exists, err := checker.ExistsInWorktreeOrHEAD(ctx, a); err != nil || exists {
			continue
		}
		if ok, err := revs.ResolvesAsRevision(ctx, rev+"^"); err == nil && ok {
			out[i] = rev + "^.." + rev
		}
	}
	return out
}

func refuseDiffFormatConflict(porcelain, asJSON, patch, quiet bool, stderr io.Writer) exitcode.Code {
	if refuseFormatConflict(stderr, porcelain, asJSON, patch, quiet) {
		return exitcode.InvalidUsage
	}
	return exitcode.Success
}

type diffJSONRow struct {
	File    string `json:"file"`
	Symbol  string `json:"symbol"`
	Status  string `json:"status"`
	Added   string `json:"added"`
	Deleted string `json:"deleted"`
}

type diffJSONReport struct {
	Schema int           `json:"schema"`
	Diffs  []diffJSONRow `json:"diffs"`
}

func writeDiffJSON(w io.Writer, porcelain string) error {
	rows := make([]diffJSONRow, 0)
	body := strings.TrimRight(porcelain, "\n")
	if body != "" {
		for line := range strings.SplitSeq(body, "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) != 5 {
				return fmt.Errorf("malformed diff record %q", line)
			}
			rows = append(rows, diffJSONRow{
				File:    diffpkg.UnquotePath(fields[0]),
				Symbol:  fields[1],
				Status:  fields[2],
				Added:   fields[3],
				Deleted: fields[4],
			})
		}
	}
	return encodeJSON(w, diffJSONReport{Schema: jsonSchema, Diffs: rows})
}

// symRefsFromFlag parses --sym's repeatable FILE:NAME values. A malformed
// value is rejected rather than skipped: silently dropping it would leave
// the caller looking at an unfiltered diff believing it was filtered, and
// rgit commit already refuses the same value with the same message.
func symRefsFromFlag(ctx context.Context, syms []string, paths *cli.GitPathChecker) ([]diffpkg.SymRef, error) {
	out := make([]diffpkg.SymRef, 0, len(syms))
	for _, s := range syms {
		file, name, ok, err := splitAnchor(ctx, s, paths)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("malformed --sym value %q", s)
		}
		out = append(out, diffpkg.SymRef{File: file, Name: name})
	}
	return out, nil
}

// refuseUnifiedFormat refuses -U beside a structured format, naming -U rather
// than the --patch it implies when --patch was not typed.
func refuseUnifiedFormat(f *diffFlags, patchTyped, asJSON bool, stderr io.Writer) bool {
	if !f.unifiedSet || patchTyped || (!f.porcelain && !asJSON) {
		return false
	}
	format := "--porcelain"
	if !f.porcelain {
		format = "--json"
	}
	fmt.Fprintf(stderr, "rgit: -U/--unified implies --patch, which is mutually exclusive with %s\n", format)
	return true
}
