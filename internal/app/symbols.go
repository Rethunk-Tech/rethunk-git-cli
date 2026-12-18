package app

import (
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

	diffpkg "github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/synth"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

const symbolsHelp = `usage: rgit symbols [--for-commit] [--with-lines] [--with-filename] [--limit N] [--match REGEX] [--source REV] [--porcelain | --json] <file>... (parsers: use --porcelain for NUL-terminated records)

List every declared symbol that can be resolved from each worktree file or its
HEAD blob. A directory expands to the tracked and untracked-not-ignored files
beneath it, skipping unsupported ones, with the FILE<TAB> prefix.
--for-commit     Omit structured-data symbols that commit refuses.
--with-lines     Emit "start,end<TAB>symbol" instead of the bare name, where
                 the range is git's own -L range for that symbol -- the same
                 range blame and log bound themselves to.
--with-filename  Prefix every line with "FILE<TAB>", using the path exactly as
                 given so it composes straight back into a FILE:SYMBOL anchor.
                 Implied by naming more than one file, the way grep prefixes
                 only when several are named; pass it so a script need not
                 special-case an argument list that happens to hold one.
--porcelain      Terminate each record with NUL instead of a newline. The
                 fields are unchanged; only the record separator moves, so a
                 symbol may contain any byte but NUL -- which source text
                 cannot, a file carrying one being binary and refused. Use it
                 wherever the listing is parsed rather than read.
--json           List each record as one JSON object: see
                 docs/CODES.md#rgit-symbols---json. The fields are the same
                 as --porcelain, including --with-lines and --with-filename.
                 Mutually exclusive with --porcelain.
--limit N        Print at most N records, after --match.
--match REGEX    Keep symbols whose name matches REGEX (Go regular expression).
--source REV     List the symbols of REV:FILE instead of the worktree, so the
                 names a show --source REV anchor can use are not guessed.
                 Files only: a directory is not expanded. Exit 128 for an
                 unknown REV or a file absent at REV.

Every file is resolved before any line is written, so an unreadable or
unsupported file anywhere in the list leaves stdout untouched rather than half
a listing.

Full reference: docs/USAGE.md
`

type symbolsOpts struct {
	forCommit, withLines, withFilename, porcelain, asJSON bool
	limit                                                 int
	source                                                string
	match                                                 *regexp.Regexp
	positionals                                           []string
}

func parseSymbolsArgs(ctx context.Context, args []string, stdout, stderr io.Writer) (opts symbolsOpts, code exitcode.Code, done bool) {
	opts.asJSON = jsonFlag(ctx)
	opts.limit = -1
	opts.positionals = make([]string, 0, 1)
	afterSeparator := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" && !afterSeparator {
			afterSeparator = true
			continue
		}
		if afterSeparator {
			opts.positionals = append(opts.positionals, arg)
			continue
		}
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(stdout, symbolsHelp)
			return opts, exitcode.Success, true
		case arg == "--for-commit":
			opts.forCommit = true
		case arg == "--with-lines":
			opts.withLines = true
		case arg == "--with-filename":
			opts.withFilename = true
		case arg == "--porcelain":
			opts.porcelain = true
		case arg == "--json":
			opts.asJSON = true
		case arg == "--limit" || strings.HasPrefix(arg, "--limit="):
			n, next, code, ok := parseCountFlag(args, i, "symbols", "--limit", symbolsHelp, stderr)
			if !ok {
				return opts, code, true
			}
			opts.limit = n
			if next {
				i++
			}
		case arg == "--source" || strings.HasPrefix(arg, "--source="):
			if !parseSymbolsSource(args, &i, &opts, stderr) {
				return opts, exitcode.InvalidUsage, true
			}
		case arg == "--match" || strings.HasPrefix(arg, "--match="):
			re, next, code, ok := parseSymbolsMatch(args, i, stderr)
			if !ok {
				return opts, code, true
			}
			opts.match = re
			if next {
				i++
			}
		case strings.HasPrefix(arg, "-") && arg != "-":
			return opts, refuseExtraArgs("symbols", []string{arg}, stderr, symbolsHelp), true
		default:
			opts.positionals = append(opts.positionals, arg)
		}
	}
	if refuseFormatConflict(stderr, opts.porcelain, opts.asJSON, false, false) {
		printUsage(stderr, symbolsHelp)
		return opts, exitcode.InvalidUsage, true
	}
	if len(opts.positionals) == 0 {
		fmt.Fprintln(stderr, "rgit: symbols requires at least one file argument")
		printUsage(stderr, symbolsHelp)
		return opts, exitcode.InvalidUsage, true
	}
	return opts, exitcode.Success, false
}

// parseSymbolsSource reads --source at args[*i] into opts and advances *i past
// a separate value.
func parseSymbolsSource(args []string, i *int, opts *symbolsOpts, stderr io.Writer) bool {
	value, next, ok := flagValue(args, *i, "--source")
	if !ok || value == "" {
		fmt.Fprintln(stderr, "rgit: --source requires a revision")
		printUsage(stderr, symbolsHelp)
		return false
	}
	opts.source = value
	if next {
		*i++
	}
	return true
}

func parseSymbolsMatch(args []string, i int, stderr io.Writer) (re *regexp.Regexp, next bool, code exitcode.Code, ok bool) {
	value, next, ok := flagValue(args, i, "--match")
	if !ok {
		fmt.Fprintln(stderr, "rgit: --match requires a regular expression")
		printUsage(stderr, symbolsHelp)
		return nil, false, exitcode.InvalidUsage, false
	}
	re, err := regexp.Compile(value)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: symbols: invalid value %q for --match: %v\n", value, err)
		printUsage(stderr, symbolsHelp)
		return nil, false, exitcode.InvalidUsage, false
	}
	return re, next, exitcode.Success, true
}

func filterSymbolRecords(records []symbolRecord, match *regexp.Regexp, limit int) []symbolRecord {
	if match != nil {
		kept := records[:0]
		for _, rec := range records {
			if match.MatchString(rec.Symbol) {
				kept = append(kept, rec)
			}
		}
		records = kept
	}
	if limit >= 0 && len(records) > limit {
		records = records[:limit]
	}
	return records
}

func runSymbols(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	opts, code, done := parseSymbolsArgs(ctx, args, stdout, stderr)
	if done {
		return code
	}

	root, prefix, repo, code := openRepo(ctx, dir, stderr)
	if code != exitcode.Success {
		hintRepoForTargets(ctx, stderr, "symbols", dir, opts.positionals)
		return code
	}
	ignoreCase, ignoreCaseCode := ignoreCaseOrFail(ctx, repo, stderr)
	if ignoreCaseCode != exitcode.Success {
		return ignoreCaseCode
	}
	if opts.source != "" && opts.source != "HEAD" {
		if _, ok, err := repo.RevParseVerify(ctx, opts.source); err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return exitcode.GitFailure
		} else if !ok {
			fmt.Fprintf(stderr, "rgit: not a valid revision: %s\n", opts.source)
			return exitcode.GitFailure
		}
	}

	// Every file is resolved before anything is written, matching show's own
	// all-or-nothing rule: a listing cut off midway reads as "that file has
	// no more symbols", which is exactly the wrong conclusion.
	names, listings, expanded, code := collectSymbolListings(ctx, dir, root, prefix, repo, ignoreCase, opts, stderr)
	if code != exitcode.Success {
		return code
	}

	showName := opts.withFilename || len(opts.positionals) > 1 || expanded
	records := symbolRecords(names, listings, showName, opts.withLines)
	records = filterSymbolRecords(records, opts.match, opts.limit)
	if opts.asJSON {
		if err := writeSymbolsJSON(stdout, records); err != nil {
			fmt.Fprintf(stderr, "rgit: symbols: %v\n", err)
			return exitcode.GitFailure
		}
		return exitcode.Success
	}
	// The record separator is the only thing --porcelain moves. Every field
	// stays where it was, and the symbol stays last, so a parser splits on
	// NUL for records and on the first tabs for fields.
	end := "\n"
	if opts.porcelain {
		end = "\x00"
	}
	for _, rec := range records {
		line := rec.Symbol
		if opts.withLines {
			line = rec.Start + "," + rec.End + "\t" + rec.Symbol
		}
		if showName {
			file := rec.File
			if opts.porcelain {
				file = diffpkg.QuotePath(file)
			}
			fmt.Fprintf(stdout, "%s\t%s%s", file, line, end)
			continue
		}
		fmt.Fprintf(stdout, "%s%s", line, end)
	}
	return exitcode.Success
}

// symbolRecord is one symbol in the machine-readable forms. Field names are
// the porcelain columns: file and the line range are present only when the
// text record would carry them.
type symbolRecord struct {
	File   string `json:"file,omitempty"`
	Start  string `json:"start,omitempty"`
	End    string `json:"end,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Symbol string `json:"symbol"`
}

// symbolItem is one resolved declaration. start, end and kind are filled only
// when the run asked for line ranges or JSON.
type symbolItem struct {
	anchor, kind string
	start, end   int
}

type symbolsReport struct {
	Schema  int            `json:"schema"`
	Symbols []symbolRecord `json:"symbols"`
}

func symbolRecords(positionals []string, listings [][]symbolItem, showName, withLines bool) []symbolRecord {
	out := make([]symbolRecord, 0)
	for i, items := range listings {
		for _, item := range items {
			rec := symbolRecord{Kind: item.kind, Symbol: item.anchor}
			if showName {
				rec.File = positionals[i]
			}
			if withLines {
				rec.Start, rec.End = strconv.Itoa(item.start), strconv.Itoa(item.end)
			}
			out = append(out, rec)
		}
	}
	return out
}

func writeSymbolsJSON(w io.Writer, records []symbolRecord) error {
	return encodeJSON(w, symbolsReport{Schema: jsonSchema, Symbols: records})
}

// flagValue reads --name VALUE or --name=VALUE at args[i]. next is true
// when the value was a separate argument.
func flagValue(args []string, i int, name string) (value string, next, ok bool) {
	arg := args[i]
	if arg == name {
		if i+1 >= len(args) {
			return "", false, false
		}
		return args[i+1], true, true
	}
	if rest, ok := strings.CutPrefix(arg, name+"="); ok {
		return rest, false, true
	}
	return "", false, false
}

// symbolLines is one file's worth of runSymbols: resolve the path, pick the
// grammar, and render either bare anchors or git's own -L ranges. Split out
// so the multi-file loop resolves every file before the first line is
// written; every refusal has already been reported to stderr when code is
// not Success.
func symbolLines(ctx context.Context, root, prefix string, repo *gitx.Repo, ignoreCase bool, classifier *synth.PathClassifier, positional string, opts symbolsOpts, stderr io.Writer) ([]symbolItem, exitcode.Code) {
	path, code := symbolsPath(root, prefix, positional, stderr)
	if code != exitcode.Success {
		return nil, code
	}

	if code := refuseSpecialForReadWith(ctx, repo, root, path, opts.source, classifier, stderr); code != exitcode.Success {
		return nil, code
	}

	var (
		src    []byte
		exists bool
		err    error
	)
	if opts.source != "" {
		src, exists, err = repo.CatFile(ctx, opts.source, path)
	} else {
		src, _, exists, err = readWorktreeOrHEAD(ctx, repo, root, path)
	}
	if err == nil && !exists {
		err = os.ErrNotExist
	}
	if err != nil {
		fmt.Fprintf(stderr, "rgit: cannot read %q: %v\n", positional, err)
		if strings.Contains(positional, ":") {
			fmt.Fprintln(stderr, "rgit: symbols takes FILE; use rgit show FILE:SYMBOL")
		}
		return nil, exitcode.GitFailure
	}

	if util.LooksBinary(src) {
		fmt.Fprintf(stderr, "rgit: %q is binary; no symbols to list\n", positional)
		return nil, exitcode.SpecialPathRefused
	}

	lang, ok, _, err := resolve.LanguageForPathFolding(root, path, ignoreCase, func() ([]byte, bool, error) {
		sample := src
		if len(sample) > resolve.ShebangPeekBytes {
			sample = sample[:resolve.ShebangPeekBytes]
		}
		return sample, true, nil
	})
	if err != nil {
		fmt.Fprintf(stderr, "rgit: cannot read %q: %v\n", positional, err)
		return nil, exitcode.GitFailure
	}
	if !ok {
		fmt.Fprintf(stderr, "rgit: unsupported language for %q%s\n", positional, unsupportedLanguageHint(filepath.Ext(path), ignoreCase))
		return nil, exitcode.UnsupportedLanguage
	}
	if opts.forCommit && resolve.IsStructuredData(lang) {
		return nil, exitcode.Success
	}

	if opts.withLines || opts.asJSON {
		decls, err := resolve.DeclExtentsContext(ctx, lang, src)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: cannot resolve symbols in %q: %v\n", positional, err)
			return nil, exitcode.GitFailure
		}
		items := make([]symbolItem, 0, len(decls))
		// The index answers as lineRange does, so blame and log turn the
		// same extent into the same range.
		index := newLineIndex(src)
		for _, decl := range decls {
			start, end := index.lineRange(decl.Extent)
			items = append(items, symbolItem{anchor: decl.Anchor, kind: shortFindKind(decl.Kind), start: start, end: end})
		}
		return items, exitcode.Success
	}

	symbols, err := resolve.DeclOrderContext(ctx, lang, src)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: cannot resolve symbols in %q: %v\n", positional, err)
		return nil, exitcode.GitFailure
	}
	items := make([]symbolItem, len(symbols))
	for i, anchor := range symbols {
		items[i] = symbolItem{anchor: anchor}
	}
	return items, exitcode.Success
}

// symbolsPath turns positional into a root-relative path, refusing one that
// escapes the worktree; the refusal is already on stderr when code is not
// Success.
func symbolsPath(root, prefix, positional string, stderr io.Writer) (string, exitcode.Code) {
	if !filepath.IsAbs(positional) {
		path := filepath.Clean(filepath.Join(prefix, positional))
		if err := checkPathEscape(root, path); err != nil {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return "", exitcode.InvalidUsage
		}
		return path, exitcode.Success
	}
	path, err := relToRoot(root, positional)
	if err == nil {
		return path, exitcode.Success
	}
	if _, ok := errors.AsType[*pathEscapeError](err); ok {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return "", exitcode.InvalidUsage
	}
	fmt.Fprintf(stderr, "rgit: cannot resolve file %q: %v\n", positional, err)
	return "", exitcode.GitFailure
}

// expandSymbolsDir lists the tracked and untracked-not-ignored files under
// positional when it is a directory, named the way the caller gave the
// directory so each composes back into a FILE:SYMBOL anchor.
func expandSymbolsDir(ctx context.Context, chdir, root string, repo *gitx.Repo, positional string, stderr io.Writer) (files []string, isDir bool, code exitcode.Code) {
	abs, err := invocationPath(chdir, positional)
	if err != nil {
		return nil, false, exitcode.Success
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() { //nolint:gosec,nolintlint // abs is the caller's positional, resolved under -C like git -C
		return nil, false, exitcode.Success
	}
	rel, err := relToRoot(root, filepath.Clean(abs))
	if err != nil {
		if _, ok := errors.AsType[*pathEscapeError](err); ok {
			fmt.Fprintf(stderr, "rgit: %v\n", err)
			return nil, true, exitcode.InvalidUsage
		}
		fmt.Fprintf(stderr, "rgit: cannot resolve dir %q: %v\n", positional, err)
		return nil, true, exitcode.GitFailure
	}
	listed, err := repo.LsFilesTrackedAndOthers(ctx, rel)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: cannot list files under %q: %v\n", positional, err)
		return nil, true, exitcode.GitFailure
	}
	for _, f := range listed {
		sub, err := filepath.Rel(rel, f)
		if err != nil {
			continue
		}
		files = append(files, filepath.Join(positional, sub))
	}
	slices.Sort(files)
	return files, true, exitcode.Success
}

func collectSymbolListings(ctx context.Context, dir, root, prefix string, repo *gitx.Repo, ignoreCase bool, opts symbolsOpts, stderr io.Writer) (names []string, listings [][]symbolItem, expanded bool, code exitcode.Code) {
	names = make([]string, 0, len(opts.positionals))
	listings = make([][]symbolItem, 0, len(opts.positionals))
	var classifier *synth.PathClassifier
	if len(opts.positionals) > 1 {
		classifier = synth.NewPathClassifier(ctx, repo, root)
	}
	for _, positional := range opts.positionals {
		files, isDir, code := []string(nil), false, exitcode.Success
		if opts.source == "" {
			files, isDir, code = expandSymbolsDir(ctx, dir, root, repo, positional, stderr)
		}
		if code != exitcode.Success {
			return nil, nil, false, code
		}
		if !isDir {
			files = []string{positional}
		}
		expanded = expanded || isDir
		for _, file := range files {
			fileErr := stderr
			if isDir {
				fileErr = io.Discard
			}
			lines, code := symbolLines(ctx, root, prefix, repo, ignoreCase, classifier, file, opts, fileErr)
			if isDir && (code == exitcode.UnsupportedLanguage || code == exitcode.SpecialPathRefused) {
				continue
			}
			if code != exitcode.Success {
				return nil, nil, false, code
			}
			names = append(names, file)
			listings = append(listings, lines)
		}
	}

	return names, listings, expanded, exitcode.Success
}
