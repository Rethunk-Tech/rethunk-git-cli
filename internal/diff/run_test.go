package diff

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/cli"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

func TestCollapseStructured(t *testing.T) {
	t.Parallel()
	rows := []Row{{Symbol: "a", Status: StatusMod, Added: "1", Deleted: "0"}, {Symbol: "b", Status: StatusMod, Added: "2", Deleted: "1"}}
	js, _ := resolve.ForPathFolding("x.json", nil, false)
	goLang, _ := resolve.ForPathFolding("x.go", nil, false)
	got := collapseStructured(js, rows, false)
	if len(got) != 1 || got[0].Symbol != "" || got[0].Added != "3" || got[0].Deleted != "1" {
		t.Fatalf("json rows = %+v, want one path-only row 3/1", got)
	}
	if got := collapseStructured(js, rows, true); len(got) != 2 {
		t.Fatalf("--sym must keep per-key rows, got %+v", got)
	}
	if got := collapseStructured(goLang, rows, false); len(got) != 2 {
		t.Fatalf("code rows must stay, got %+v", got)
	}
}

func TestParallelFileReportsCancellationStopsRemaining(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{}, maxConcurrentFileReports)
	release := make(chan struct{})
	done := make(chan error, 1)
	var calls atomic.Int32
	go func() {
		_, _, err := parallelFileReports(ctx, 100, func(int) (*FileReport, []string, error) {
			calls.Add(1)
			started <- struct{}{}
			<-release
			return nil, nil, nil
		})
		done <- err
	}()
	for range maxConcurrentFileReports {
		<-started
	}
	cancel()
	close(release)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v; want context.Canceled", err)
	}
	if got := calls.Load(); got != maxConcurrentFileReports {
		t.Errorf("started %d builds; want %d", got, maxConcurrentFileReports)
	}
}

func TestRun_ParseTimeoutKeepsOtherFiles(t *testing.T) {
	original := openForReport
	openForReport = func(ctx context.Context, lang resolve.Language, src []byte) (*resolve.File, error) {
		if strings.Contains(string(src), "timeout_marker") {
			return nil, fmt.Errorf("parse: %w", os.ErrDeadlineExceeded)
		}
		return original(ctx, lang, src)
	}
	defer func() { openForReport = original }()

	for _, tc := range []struct {
		name, old, updated string
		untracked          bool
	}{
		{"old side", "def timeout_marker():\n    pass\n", "def changed():\n    pass\n", false},
		{"new side", "def changed():\n    pass\n", "def timeout_marker():\n    pass\n", false},
		{"untracked", "", "def timeout_marker():\n    pass\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, repo := gittest.RepoWithFile(t.Context(), t, "other.txt", "before\n", "chore: base")
			if !tc.untracked {
				gittest.Write(t, dir, "bad.py", tc.old)
				gittest.Commit(t.Context(), t, dir, "chore: add file")
			}
			gittest.Write(t, dir, "bad.py", tc.updated)
			gittest.Write(t, dir, "other.txt", "after\n")
			report, err := Run(t.Context(), repo, dir, Options{})
			if err != nil {
				t.Fatal(err)
			}
			file, ok := findFile(report.Files, "bad.py")
			status := StatusNoSymbols
			added := "1"
			if tc.untracked {
				status = StatusUntracked
				added = "2"
			}
			if !ok || len(file.Rows) != 1 || file.Rows[0].Status != status || file.Rows[0].Added != added {
				t.Fatalf("bad.py report = %+v; want %d and count %s", file, status, added)
			}
			if _, ok := findFile(report.Files, "other.txt"); !ok || len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "bad.py") {
				t.Errorf("report = %+v; want other.txt and a warning", report)
			}
		})
	}
}

// newDiffTestRepo is a temp repo with one committed file, "b.py", holding
// a real Python symbol so an anchor can resolve against it either at HEAD
// or in the worktree.
func newDiffTestRepo(t *testing.T) (dir string, repo *gitx.Repo) {
	t.Helper()
	return gittest.RepoWithFile(t.Context(), t, "b.py", "def existing():\n    return 1\n", "chore: initial b.py")
}

func TestRun_WrappedCSSNames(t *testing.T) {
	for _, ext := range []string{"css", "scss"} {
		t.Run(ext, func(t *testing.T) {
			path := "n." + ext
			before := ".c\n  .d { x: red; }\n@media screen and\n  (min-width: 1px) { .a { x: red; } }\n"
			dir, repo := gittest.RepoWithFile(t.Context(), t, path, before, "chore: fixture")
			gittest.Write(t, dir, path, strings.ReplaceAll(before, "red", "blue"))
			report, err := Run(t.Context(), repo, dir, Options{})
			if err != nil {
				t.Fatal(err)
			}
			want := path + "\t.c .d\tMOD\t1\t1\n" + path + "\t@media screen and (min-width: 1px)\tMOD\t1\t1\n"
			if got := RenderPorcelain(report); got != want {
				t.Errorf("porcelain = %q; want %q", got, want)
			}
		})
	}
}

// A syntax error above a symbol hides it from the new side's parse; that is
// not evidence the symbol was deleted.
func TestRun_SymbolHiddenBySyntaxErrorIsUnparsedNotDeleted(t *testing.T) {
	dir, repo := gittest.RepoWithFile(t.Context(), t, "g.go", "package g\n\nfunc First() int {\n\treturn 1\n}\n\nfunc Second() int {\n\treturn 2\n}\n", "chore: fixture")
	gittest.Write(t, dir, "g.go", "package g\n\nfunc First() int {\n\tif x {\n\treturn 1\n}\n\nfunc Second() int {\n\treturn 22\n}\n")
	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := RenderPorcelain(report)
	if !strings.Contains(got, "g.go\tSecond\tUNPARSED\t0\t0\n") || strings.Contains(got, "DELETED") {
		t.Errorf("porcelain = %q; want Second UNPARSED and nothing DELETED", got)
	}
}

func TestRun_SharedExtentNames(t *testing.T) {
	for _, tt := range []struct {
		path, before, after, primary, alias string
	}{
		{"a.ts", "export const X = memo(function TurnView() {\n  return 1\n})\n", "export const X = memo(function TurnView() {\n  return 2\n})\n", "X", "TurnView"},
		{"a.tsx", "export const X = memo(function TurnView() {\n  return 1\n})\n", "export const X = memo(function TurnView() {\n  return 2\n})\n", "X", "TurnView"},
		{"a.css", ".a, .b { color: red; }\n", ".a, .b { color: blue; }\n", ".a", ".b"},
		{"a.scss", ".a, .b { color: red; }\n", ".a, .b { color: blue; }\n", ".a", ".b"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			dir, repo := gittest.RepoWithFile(t.Context(), t, tt.path, tt.before, "chore: fixture")
			gittest.Write(t, dir, tt.path, tt.after)
			for _, name := range []string{"", tt.primary, tt.alias} {
				opts := Options{}
				if name != "" {
					opts.Syms = []SymRef{{File: tt.path, Name: name}}
				}
				report, err := Run(t.Context(), repo, dir, opts)
				if err != nil {
					t.Fatal(err)
				}
				want := tt.path + "\t" + tt.primary + "\tMOD\t1\t1\n"
				if got := RenderPorcelain(report); got != want {
					t.Errorf("filter %q: porcelain = %q; want %q", name, got, want)
				}
			}
		})
	}
}

// assertUnresolvable is the shape every --sym failure in this file shares:
// a typed *resolve.ResolveError carrying exit 3, never a bare error and
// never a silently clean report. It returns the error so a caller can go
// on to assert the message text.
func assertUnresolvable(t *testing.T, err error) *resolve.ResolveError {
	t.Helper()
	var rerr *resolve.ResolveError
	if !errors.As(err, &rerr) {
		t.Fatalf("Run error = %v (%T); want *resolve.ResolveError", err, err)
	}
	if rerr.Code != exitcode.AnchorUnresolvable {
		t.Errorf("Code = %v; want %v", rerr.Code, exitcode.AnchorUnresolvable)
	}
	return rerr
}

// TestRun_UnresolvableSymReturnsResolveError asserts that an unresolvable
// --sym request fails loudly: exit 3 via a typed *resolve.ResolveError,
// never a silent exit 0 with empty output that would be indistinguishable
// from "that symbol is clean" -- a typo must not silently invert the
// check-before-commit workflow rgit diff exists to serve.
// `rgit commit --dry-run` already refuses the identical value with a typed
// *resolve.ResolveError; Run must produce the same error, unfiltered by
// whether the named file happens to have any uncommitted changes at all.
func TestRun_UnresolvableSymReturnsResolveError(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	// b.py has an uncommitted change, so a silent empty result would be
	// easy to mistake for success.
	gittest.Write(t, dir, "b.py", "def existing():\n    return 2\n")

	_, err := Run(t.Context(), repo, dir, Options{
		Syms: []SymRef{{File: "b.py", Name: "doesNotExist"}},
	})

	rerr := assertUnresolvable(t, err)
	if got, want := rerr.Error(), `resolve: "b.py:doesNotExist": unresolved`; got != want {
		t.Errorf("Error() = %q; want %q", got, want)
	}
}

// TestRun_SymOnNonexistentFileReturnsResolveError covers the second half of
// the same hazard: a --sym naming a file absent from every side of the
// scope must fail the identical way a bad symbol name does, not silently
// report nothing the way a --file pathspec would (git's own `git diff --
// nosuch.py` convention, which --file deliberately keeps matching).
func TestRun_SymOnNonexistentFileReturnsResolveError(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)

	_, err := Run(t.Context(), repo, dir, Options{
		Syms: []SymRef{{File: "nosuch.py", Name: "foo"}},
	})

	// validateSym's own doc comment promises a missing file reads as an
	// empty source and fails exactly the way a real but absent symbol
	// would -- "no separate message shape". Asserting the message here,
	// not just the code, is what actually pins that promise: the two
	// failure modes must produce the identical string, not merely the
	// identical exit code.
	rerr := assertUnresolvable(t, err)
	if got, want := rerr.Error(), `resolve: "nosuch.py:foo": unresolved`; got != want {
		t.Errorf("Error() = %q; want %q", got, want)
	}
}

// TestRun_SymResolvesButUnchangedIsNotAnError asserts the distinction that
// must hold: a symbol that genuinely exists but has no uncommitted changes
// is still a clean, exit-0 result with no row for it -- only an anchor
// that does not resolve at all is an error.
func TestRun_SymResolvesButUnchangedIsNotAnError(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	// No worktree edits at all: "existing" resolves against HEAD, and there
	// is nothing uncommitted anywhere in the repo.

	report, err := Run(t.Context(), repo, dir, Options{
		Syms: []SymRef{{File: "b.py", Name: "existing"}},
	})
	if err != nil {
		t.Fatalf("Run error = %v; want nil", err)
	}
	if report.Dirty() {
		t.Errorf("report.Dirty() = true; want false (nothing changed)")
	}
	if len(report.Files) != 0 {
		t.Errorf("report.Files = %+v; want empty", report.Files)
	}
}

func TestRun_IgnoreSpaceDropsWhitespaceOnlySymbolRows(t *testing.T) {
	before := "def a():\n    return 1\n\n\ndef b():\n    return 2\n"
	dir, repo := gittest.RepoWithFile(t.Context(), t, "w.py", before, "chore: fixture")
	gittest.Write(t, dir, "w.py", "def a():\n        return 1\n\n\ndef b():\n    return 3\n")
	report, err := Run(t.Context(), repo, dir, Options{ExtraDiffArgs: []string{"-w"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := RenderPorcelain(report), "w.py\tb\tMOD\t1\t1\n"; got != want {
		t.Errorf("porcelain = %q; want %q", got, want)
	}
}

// TestRun_PatchPopulatesReportPatch pins Options.Patch against the default
// scope: opting in populates Report.Patch with a real patch body covering
// the same file the symbol-attributed report already names, and leaving it
// unset (the zero value, Options{}'s own default) leaves Report.Patch nil --
// the "purely additive, gated entirely behind Patch" requirement Run's own
// implementation promises.
func TestRun_PatchPopulatesReportPatch(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	gittest.Write(t, dir, "b.py", "def existing():\n    return 2\n")

	withPatch, err := Run(t.Context(), repo, dir, Options{Patch: true})
	if err != nil {
		t.Fatalf("Run error = %v; want nil", err)
	}
	var patch bytes.Buffer
	if err := withPatch.WritePatch(&patch); err != nil {
		t.Fatalf("WritePatch: %v", err)
	}
	if !strings.Contains(patch.String(), "diff --git") {
		t.Errorf("WritePatch = %q; want a real patch body", patch.String())
	}
	if !strings.Contains(patch.String(), "return 2") {
		t.Errorf("WritePatch = %q; want the actual changed content", patch.String())
	}

	withoutPatch, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run error = %v; want nil", err)
	}
	if withoutPatch.Patch != nil {
		t.Errorf("Report.Patch = %q; want nil when Options.Patch is false", withoutPatch.Patch)
	}
}

func TestRun_UnmergedPathUsesWorktreeConflictContent(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.ConflictedFile(t, "conflict.txt")

	report, err := Run(t.Context(), repo, dir, Options{
		Files: []string{"conflict.txt"},
		Patch: true,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	file, ok := findFile(report.Files, "conflict.txt")
	if !ok || len(file.Rows) != 1 || file.Rows[0].Status != StatusUnmerged || file.Rows[0].Symbol != "" {
		t.Fatalf("report.Files = %+v; want conflict.txt as one UNMERGED row", report.Files)
	}
	if got := RenderPorcelain(report); got != "conflict.txt\t\tUNMERGED\t0\t0\n" {
		t.Errorf("porcelain = %q", got)
	}
	var patch bytes.Buffer
	if err := report.WritePatch(&patch); err != nil {
		t.Fatalf("WritePatch: %v", err)
	}
	if !strings.Contains(patch.String(), "<<<<<<< ours") || !strings.Contains(patch.String(), "worktree") {
		t.Errorf("WritePatch = %q; want worktree conflict content", patch.String())
	}
}

func TestRun_PatchDoesNotRetainAfterWrite(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	gittest.Write(t, dir, "b.py", "def existing():\n    return 2\n")

	report, err := Run(t.Context(), repo, dir, Options{Patch: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var first bytes.Buffer
	if err := report.WritePatch(&first); err != nil {
		t.Fatalf("WritePatch: %v", err)
	}
	if first.Len() == 0 {
		t.Fatal("WritePatch wrote nothing")
	}
	if report.Patch != nil {
		t.Errorf("Report.Patch still holds %d bytes after write", len(report.Patch))
	}
	var second bytes.Buffer
	if err := report.WritePatch(&second); err != nil {
		t.Fatalf("second WritePatch: %v", err)
	}
	if second.Len() != 0 {
		t.Errorf("second WritePatch = %q; want empty after the body was already written", second.String())
	}
}

// TestValidateSym_PrefersNewSideThenFallsBackToOld exercises validateSym
// directly against every side-availability combination applyFilters'
// hazard rests on: resolving on the New side when present, falling back to
// Old when the file was deleted from the worktree, and failing when the
// name exists on neither.
func TestValidateSym_PrefersNewSideThenFallsBackToOld(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	ctx := t.Context()
	scope, err := ResolveScope(ctx, repo, Options{})
	if err != nil {
		t.Fatalf("ResolveScope: %v", err)
	}

	// New (worktree) has the file and the symbol: resolves clean, to its own
	// canonical spelling since "existing" is already canonical.
	if name, err := validateSym(ctx, repo, dir, scope, SymRef{File: "b.py", Name: "existing"}); err != nil {
		t.Errorf("worktree resolution: %v", err)
	} else if name.Anchor != "existing" {
		t.Errorf("canonical anchor = %q; want %q", name.Anchor, "existing")
	}

	// Delete the worktree file but keep it in HEAD: New has nothing, Old
	// (HEAD, the default scope's base) still resolves it.
	if err := os.Remove(filepath.Join(dir, "b.py")); err != nil {
		t.Fatal(err)
	}
	if _, err := validateSym(ctx, repo, dir, scope, SymRef{File: "b.py", Name: "existing"}); err != nil {
		t.Errorf("HEAD fallback resolution after worktree deletion: %v", err)
	}

	// Neither side has it: unresolvable.
	var rerr *resolve.ResolveError
	_, err = validateSym(ctx, repo, dir, scope, SymRef{File: "b.py", Name: "neverExisted"})
	if !errors.As(err, &rerr) || rerr.Code != exitcode.AnchorUnresolvable {
		t.Errorf("validateSym = %v; want *resolve.ResolveError{Code: AnchorUnresolvable}", err)
	}
}

// TestRun_ExtensionlessShebangEnumeratesSymbols closes the loop
// resolve.ForPath opened for rgit commit: rgit diff must reveal the same
// anchors a symbol-granular commit already accepts, or the documented
// read-diff-copy-anchor-commit workflow can never discover them for a
// git-hook-style script with no extension at all.
func TestRun_ExtensionlessShebangEnumeratesSymbols(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	gittest.Write(t, dir, "pre-commit", "#!/usr/bin/env bash\n\nfoo() {\n  echo v1\n}\n\nbar() {\n  echo bar\n}\n")
	gittest.Git(t.Context(), t, dir, "add", "pre-commit")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "add pre-commit")

	// Edit foo only; bar stays clean and must not appear as a row.
	gittest.Write(t, dir, "pre-commit", "#!/usr/bin/env bash\n\nfoo() {\n  echo v2\n}\n\nbar() {\n  echo bar\n}\n")

	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got *FileReport
	for i := range report.Files {
		if report.Files[i].Path == "pre-commit" {
			got = &report.Files[i]
		}
	}
	if got == nil {
		t.Fatalf("no report for pre-commit; report.Files = %+v", report.Files)
	}
	if len(got.Rows) != 1 || got.Rows[0].Symbol != "foo" {
		t.Fatalf("pre-commit rows = %+v; want exactly one row named foo", got.Rows)
	}

	// The anchor Run just printed must be exactly what validateSym (and so
	// rgit commit) accepts back -- the property the whole loop rests on.
	scope, err := ResolveScope(t.Context(), repo, Options{})
	if err != nil {
		t.Fatalf("ResolveScope: %v", err)
	}
	canonical, err := validateSym(t.Context(), repo, dir, scope, SymRef{File: "pre-commit", Name: got.Rows[0].Symbol})
	if err != nil {
		t.Fatalf("validateSym(%q): %v", got.Rows[0].Symbol, err)
	}
	if canonical.Anchor != "foo" {
		t.Errorf("canonical anchor = %q; want %q", canonical.Anchor, "foo")
	}

	// A deleted extensionless script has no worktree copy left to peek, so the
	// resolver samples HEAD and keeps the script's grammar.
	if err := os.Remove(filepath.Join(dir, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	report, err = Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run after deletion: %v", err)
	}
	got = nil
	for i := range report.Files {
		if report.Files[i].Path == "pre-commit" {
			got = &report.Files[i]
		}
	}
	if got == nil {
		t.Fatalf("no report for deleted pre-commit; report.Files = %+v", report.Files)
	}
	wantSymbols := []string{"@header", "foo", "bar"}
	if len(got.Rows) != len(wantSymbols) {
		t.Fatalf("deleted pre-commit rows = %+v; want symbols %v", got.Rows, wantSymbols)
	}
	for i, want := range wantSymbols {
		if got.Rows[i].Symbol != want || got.Rows[i].Status != StatusDeleted {
			t.Errorf("deleted pre-commit row %d = %+v; want deleted %q", i, got.Rows[i], want)
		}
	}
}

// TestRun_RevisionDiffUsesThatSideShebang pins that a two-revision diff of
// an extensionless script sniffs each selected blob, not a worktree copy
// whose interpreter no longer matches history.
func TestRun_RevisionDiffUsesThatSideShebang(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	gittest.Write(t, dir, "tool", "#!/usr/bin/env python3\n\ndef greet():\n    return 1\n")
	gittest.Git(t.Context(), t, dir, "add", "tool")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "add python tool")
	gittest.Write(t, dir, "tool", "#!/usr/bin/env bash\n\nfoo() {\n  echo hi\n}\n")
	gittest.Git(t.Context(), t, dir, "add", "tool")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "switch to bash")
	gittest.Write(t, dir, "tool", "#!/usr/bin/perl\nprint 1;\n")

	report, err := Run(t.Context(), repo, dir, Options{Revisions: []string{"HEAD~1", "HEAD"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got *FileReport
	for i := range report.Files {
		if report.Files[i].Path == "tool" {
			got = &report.Files[i]
		}
	}
	if got == nil {
		t.Fatalf("no report for tool; report.Files = %+v", report.Files)
	}
	if len(got.Rows) == 0 || got.Rows[0].Status == StatusNoSymbols {
		t.Fatalf("tool rows = %+v; want symbols from the selected revisions, not worktree perl", got.Rows)
	}
	scope, err := ResolveScope(t.Context(), repo, Options{Revisions: []string{"HEAD~1", "HEAD"}})
	if err != nil {
		t.Fatalf("ResolveScope: %v", err)
	}
	if _, err := validateSym(t.Context(), repo, dir, scope, SymRef{File: "tool", Name: "foo"}); err != nil {
		t.Fatalf("validateSym(foo) at HEAD: %v", err)
	}
}

// TestRun_SymFilterMatchesAnyAcceptedAliasSpelling guards against a
// silent-empty-diff hazard identical in shape to the one
// TestRun_UnresolvableSymReturnsResolveError already covers: applyFilters
// must match a --sym request against any spelling resolve.Resolve accepts
// on input, not only Row.Symbol's canonical, emitted spelling
// (resolve.DeclOrder) -- gopls's "(*A).Get" receiver form, or a Markdown
// heading's raw text (docs/ANCHORS.md), must match the same row the
// canonical name matches, not silently filter to zero rows, which would be
// indistinguishable from "that symbol is clean" -- the same false-negative
// this package's validateSyms already exists to prevent for a name that
// does not resolve at all.
//
// One fixture covers every aliasing shape at once rather than one test per
// language: a canonical name (must keep working), gopls's receiver spelling,
// and a Markdown heading's raw text.
func TestRun_SymFilterMatchesAnyAcceptedAliasSpelling(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)

	gittest.Write(t, dir, "a.go", "package p\n\ntype A struct{}\n\nfunc (a *A) Get() int { return 1 }\n")
	gittest.Write(t, dir, "doc.md", "# Diff Scope\n\nOriginal.\n")
	gittest.Git(t.Context(), t, dir, "add", "a.go", "doc.md")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "chore: add a.go and doc.md")

	gittest.Write(t, dir, "a.go", "package p\n\ntype A struct{}\n\nfunc (a *A) Get() int { return 2 }\n")
	gittest.Write(t, dir, "doc.md", "# Diff Scope\n\nEdited.\n")

	for _, tt := range []struct {
		name string
		sym  SymRef
	}{
		{"canonical Go receiver", SymRef{File: "a.go", Name: "A.Get"}},
		{"gopls receiver spelling", SymRef{File: "a.go", Name: "(*A).Get"}},
		{"Markdown raw heading text", SymRef{File: "doc.md", Name: "Diff Scope"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			report, err := Run(t.Context(), repo, dir, Options{Syms: []SymRef{tt.sym}})
			if err != nil {
				t.Fatalf("Run(%+v): %v", tt.sym, err)
			}
			if len(report.Files) != 1 || len(report.Files[0].Rows) != 1 {
				t.Fatalf("Run(%+v) report = %+v; want exactly one row", tt.sym, report)
			}
		})
	}
}

// TestApplyFilters_KeepsOnlyNamedSymbolsAcrossFiles is a direct, repo-free
// unit test of applyFilters' own branches: a row matching a requested
// anchor survives, a row in a file the caller did not name is dropped
// wholesale, and a named file with no surviving rows drops out of the
// report entirely rather than leaving an empty FileReport behind.
func TestApplyFilters_KeepsOnlyNamedSymbolsAcrossFiles(t *testing.T) {
	t.Parallel()
	report := &Report{
		Files: []FileReport{
			{Path: "a.go", Rows: []Row{
				{Symbol: "A", Status: StatusMod, Added: "1", Deleted: "0"},
				{Symbol: "B", Status: StatusMod, Added: "2", Deleted: "0"},
			}},
			{Path: "b.go", Rows: []Row{
				{Symbol: "C", Status: StatusMod, Added: "3", Deleted: "0"},
			}},
			{Path: "c.go", Rows: []Row{
				// A file-level row with no Symbol never matches a --sym
				// filter, whatever name is requested against its file.
				{Status: StatusUnanchorable, Added: "4", Deleted: "0"},
			}},
		},
	}

	applyFilters(report, []SymRef{
		{File: "a.go", Name: "A"},
		{File: "c.go", Name: "AnythingAtAll"},
	})

	if len(report.Files) != 1 {
		t.Fatalf("report.Files = %+v; want exactly a.go", report.Files)
	}
	f := report.Files[0]
	if f.Path != "a.go" {
		t.Errorf("Path = %q; want a.go", f.Path)
	}
	if len(f.Rows) != 1 || f.Rows[0].Symbol != "A" {
		t.Errorf("Rows = %+v; want exactly the A row", f.Rows)
	}
}

// TestApplyFilters_NoSymsIsANoOp pins the fast path applyFilters' own doc
// comment describes: a --file-only invocation needs no Go-side filtering at
// all, since the git-level query already scoped it.
func TestApplyFilters_NoSymsIsANoOp(t *testing.T) {
	t.Parallel()
	report := &Report{Files: []FileReport{
		{Path: "a.go", Rows: []Row{{Status: StatusUnanchorable, Added: "1", Deleted: "0"}}},
	}}
	applyFilters(report, nil)
	if len(report.Files) != 1 {
		t.Errorf("report.Files = %+v; want unchanged", report.Files)
	}
}

// TestRun_BatchesGitCatFileAcrossManyChangedFiles is the measured half of
// the batching claim: buildFileReport's own read of each side, for N
// changed files each with a real content edit against a rev (not the
// worktree, which never shells out to cat-file at all), costs two `git
// cat-file` subprocesses total, regardless of N: blobWindows' one size check
// and the one BatchCatFile for the single window the blobs fit in.
func TestRun_BatchesGitCatFileAcrossManyChangedFiles(t *testing.T) {
	// cannot Parallel because t.Setenv below
	dir, repo := gittest.New(t.Context(), t)
	const fileCount = 12
	for i := range fileCount {
		gittest.Write(t, dir, fmt.Sprintf("f%d.go", i), fmt.Sprintf("package p\n\nfunc F%d() int { return %d }\n", i, i))
	}
	// No extension: its grammar is decided by sniffing a shebang from the blob.
	gittest.Write(t, dir, "Makefile", "all:\n\ttrue\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	for i := range fileCount {
		gittest.Write(t, dir, fmt.Sprintf("f%d.go", i), fmt.Sprintf("package p\n\nfunc F%d() int { return %d }\n", i, i+100))
	}
	gittest.Write(t, dir, "Makefile", "all:\n\tfalse\n")
	// One file deleted and one added: each has a side with no blob.
	if err := os.Remove(filepath.Join(dir, "f0.go")); err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, dir, "f0b.go", "package p\n\nfunc F0b() int { return 0 }\n")
	gittest.Commit(t.Context(), t, dir, "chore: edit all")

	bin, countFile := gittest.CountingGit(t, "cat-file")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Created after the first shim is on PATH, so this one wraps it.
	lsBin, lsTreeCount := gittest.CountingGit(t, "ls-tree")
	t.Setenv("PATH", lsBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// A rev-to-rev comparison: both sides are git-backed (sideRev), so
	// every file's read would have gone through cat-file under the old,
	// unbatched path -- the case the batching exists for.
	report, err := Run(t.Context(), repo, dir, Options{Revisions: []string{"HEAD~1", "HEAD"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.Files) != fileCount+2 {
		t.Fatalf("len(report.Files) = %d; want %d", len(report.Files), fileCount+2)
	}
	// Modes and added/deleted status come from the one raw diff record per
	// file, so no file costs a tree lookup.
	if n, rerr := os.ReadFile(filepath.Clean(lsTreeCount)); rerr == nil {
		t.Errorf("ls-tree ran %d time(s) for %d files; want none", len(n), fileCount+2)
	} else if !os.IsNotExist(rerr) {
		t.Fatal(rerr)
	}

	countBytes, err := os.ReadFile(filepath.Clean(countFile))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// Exactly two, not merely "fewer than fileCount", which a smaller but
	// still per-file improvement would also satisfy.
	if count := len(countBytes); count != 2 {
		t.Errorf("cat-file invoked %d times for %d files; want exactly 2 (one size check, one batched read)", count, fileCount)
	}
}

// TestRun_DirtySubmoduleIsOneSubmoduleRow: a submodule still at its recorded
// commit, with an uncommitted edit inside, is not a mode change the parent
// can commit.
func TestRun_DirtySubmoduleIsOneSubmoduleRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sub, _ := gittest.RepoWithFile(ctx, t, "m.go", "package m\n", "chore: initial")
	dir, repo := gittest.RepoWithFile(ctx, t, "keep.go", "package p\n", "chore: initial")
	gittest.Git(ctx, t, dir, "-c", "protocol.file.allow=always", "submodule", "add", sub, "vendor/sub")
	gittest.Commit(ctx, t, dir, "chore: add submodule")
	gittest.Write(t, dir, "vendor/sub/m.go", "package m\n\nfunc A() {}\n")

	report, err := Run(ctx, repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	fr, ok := findFile(report.Files, "vendor/sub")
	if !ok || len(fr.Rows) != 1 || fr.Rows[0].Status != StatusSubmodule {
		t.Fatalf("rows = %+v; want one SUBMODULE row", fr.Rows)
	}
	if got, want := RenderText(report), "vendor/sub  (submodule has uncommitted changes)    +0/-0  -> commit inside vendor/sub\n"; got != want {
		t.Errorf("RenderText = %q; want %q", got, want)
	}
}

// TestRun_FetchesBlobsWithinAByteBudget: windows are sized by the blobs'
// bytes, so no window holds more than the budget except a single file larger
// than it, and every file is still reported. Costs one size check plus one
// batch per window.
func TestRun_FetchesBlobsWithinAByteBudget(t *testing.T) {
	// cannot Parallel because t.Setenv and the prefetchBudget seam below
	dir, repo := gittest.New(t.Context(), t)
	const small = 5
	body := func(n int) string { return fmt.Sprintf("package p\n\nfunc F() int { return %d }\n", n) }
	for i := range small {
		gittest.Write(t, dir, fmt.Sprintf("f%d.go", i), body(1))
	}
	gittest.Write(t, dir, "big.go", body(1)+"// "+strings.Repeat("x", 500)+"\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	for i := range small {
		gittest.Write(t, dir, fmt.Sprintf("f%d.go", i), body(2))
	}
	gittest.Write(t, dir, "big.go", body(2)+"// "+strings.Repeat("x", 500)+"\n")
	gittest.Commit(t.Context(), t, dir, "chore: edit all")

	// Two small files, both sides, fit; a third does not.
	budget := int64(4*len(body(1)) + 1)
	prefetchBudget = budget
	t.Cleanup(func() { prefetchBudget = 256 << 20 })

	scope := Scope{Old: revSide("HEAD~1"), New: revSide("HEAD")}
	entries, err := repo.DiffRawNumstat(t.Context(), "HEAD~1", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	windows, err := blobWindows(t.Context(), repo, scope, entries, budget)
	if err != nil {
		t.Fatal(err)
	}
	// big.go sorts first and exceeds the budget alone; then 2, 2, 1.
	if len(windows) != 4 {
		t.Fatalf("len(windows) = %d; want 4", len(windows))
	}
	for i, w := range windows {
		cache, err := prefetchBlobs(t.Context(), repo, scope, nil, w)
		if err != nil {
			t.Fatal(err)
		}
		var held int64
		for _, res := range cache.byKey {
			held += int64(len(res.Content))
		}
		if held > budget && len(w) != 1 {
			t.Errorf("window %d holds %d bytes over %d files; budget %d", i, held, len(w), budget)
		}
	}

	bin, countFile := gittest.CountingGit(t, "cat-file")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	report, err := Run(t.Context(), repo, dir, Options{Revisions: []string{"HEAD~1", "HEAD"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.Files) != small+1 {
		t.Errorf("len(report.Files) = %d; want %d", len(report.Files), small+1)
	}
	count, err := os.ReadFile(filepath.Clean(countFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(count) != 5 {
		t.Errorf("cat-file ran %d time(s); want 5, one size check and one batch per window", len(count))
	}
}

// TestValidateSyms_ReadsEachFileOnce: naming more symbols of one file costs
// no further git call, since the file is read and parsed once for all of them.
func TestValidateSyms_ReadsEachFileOnce(t *testing.T) {
	// cannot Parallel because t.Setenv below
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", "package p\n\nfunc A() {}\n\nfunc B() {}\n\nfunc C() {}\n", "chore: initial")
	scope := Scope{Old: revSide("HEAD~0"), New: revSide("HEAD")}
	spawns := func(names ...string) int {
		bin, countFile := gittest.CountingGit(t, "")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		syms := make([]SymRef, len(names))
		for i, n := range names {
			syms[i] = SymRef{File: "a.go", Name: n}
		}
		canonical, _, err := validateSyms(t.Context(), repo, dir, scope, syms)
		if err != nil || len(canonical) != len(names) {
			t.Fatalf("validateSyms(%v) = %v, %v", names, canonical, err)
		}
		count, err := os.ReadFile(filepath.Clean(countFile))
		if err != nil {
			t.Fatal(err)
		}
		return len(count)
	}
	// The first call also pays the repo's one cached config read.
	spawns("A")
	one := spawns("A")
	if three := spawns("A", "B", "C"); three != one {
		t.Errorf("3 symbols of one file cost %d git calls, 1 symbol %d; want equal", three, one)
	}
}

// TestRun_DoesNotPrefetchBinarySides pins the cost side of the binary path:
// git's numstat already reports a binary file as "-"/"-", and
// buildFileReport throws the content away on seeing that, so prefetching the
// blob was pure work. Measured on a repository whose only change is a 300 MB
// binary, that read peaked RSS at 318 MB against 11 MB for a text-only
// change. No cat-file call at all is the observable form of "the blob was
// never materialized".
func TestRun_DoesNotPrefetchBinarySides(t *testing.T) {
	// cannot Parallel because t.Setenv below
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "blob.bin", "text before\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")
	// A NUL byte in the leading sample is what makes git call it binary.
	gittest.Write(t, dir, "blob.bin", "text after\x00\n")

	bin, countFile := gittest.CountingGit(t, "cat-file")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	report, err := Run(t.Context(), repo, dir, Options{Revisions: []string{"HEAD"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	fr, ok := findFile(report.Files, "blob.bin")
	if !ok || len(fr.Rows) != 1 || fr.Rows[0].Status != StatusBinary {
		t.Fatalf("rows = %+v; want one BINARY row", fr.Rows)
	}
	if count, rerr := os.ReadFile(filepath.Clean(countFile)); rerr == nil {
		t.Errorf("cat-file ran %d time(s) for a binary-only change; want none", len(count))
	} else if !os.IsNotExist(rerr) {
		t.Fatal(rerr)
	}
}

// TestRun_OversizedBlobReportsFileLevelRow pins the cap on a batched read:
// a text file past gitx.BatchCatFileMaxBlob has no per-symbol answer without
// materializing the whole blob, so the file reports at file level with git's
// own counts rather than being read anyway or reported as empty.
func TestRun_OversizedBlobReportsFileLevelRow(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "huge.go", "package p\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial")

	// One declaration past the cap, so a per-symbol answer would have to read
	// the whole blob.
	var buf strings.Builder
	buf.WriteString("package p\n\nfunc Huge() int {\n")
	for buf.Len() <= gitx.BatchCatFileMaxBlob {
		buf.WriteString("\t_ = 0\n")
	}
	buf.WriteString("\treturn 1\n}\n")
	gittest.Write(t, dir, "huge.go", buf.String())
	gittest.Commit(t.Context(), t, dir, "chore: grow huge.go")

	// A rev-to-rev scope, so both sides come from the batched git read rather
	// than the worktree.
	report, err := Run(t.Context(), repo, dir, Options{Revisions: []string{"HEAD~1", "HEAD"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	fr, ok := findFile(report.Files, "huge.go")
	if !ok || len(fr.Rows) != 1 {
		t.Fatalf("rows = %+v; want one file-level row", fr.Rows)
	}
	if fr.Rows[0].Status != StatusNoSymbols {
		t.Errorf("row = %+v; want a no-symbols file-level row for a blob past the batch cap", fr.Rows[0])
	}
	if fr.Rows[0].Added == "0" || fr.Rows[0].Added == "" {
		t.Errorf("row = %+v; want git's own added count", fr.Rows[0])
	}
}

// rowsFor runs a default-scope diff and returns the rows for one path, so a
// case can assert the exact row set a reader would see.
func rowsFor(t *testing.T, dir string, repo *gitx.Repo, path string) []Row {
	t.Helper()
	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, f := range report.Files {
		if f.Path == path {
			return f.Rows
		}
	}
	return nil
}

func describeRows(rows []Row) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "[%s %s +%s/-%s]", r.Symbol, r.Status.Porcelain(), r.Added, r.Deleted)
	}
	return b.String()
}

// TestAttribute_TopLevelSymbolOwnsOneSeparator guards against a row that
// tells the reader to do the one thing rgit exists to avoid: staging a
// whole file for a change already captured by the anchor.
//
// Adding or removing a top-level declaration also moves the blank line
// between it and its neighbour. internal/synth moves exactly one such line
// (joinWithSeparator for an insert, spliceExcise's gap collapse for a
// delete), so attribution must count that line as part of the
// declaration's own extent -- otherwise it falls to (unanchorable), a row
// carrying "-> use --file X", advising a whole-path stage that is already
// unnecessary.
//
// Python proves the rule is the whole blank run: PEP 8 writes two, synth
// inserts and removes both, so nothing is left for (unanchorable).
func TestAttribute_TopLevelSymbolOwnsOneSeparator(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, head, work string
		wantRows               string
	}{{
		name: "go insertion",
		path: "a.go",
		head: "package p\n\nfunc Keep() int {\n\treturn 1\n}\n",
		work: "package p\n\nfunc Keep() int {\n\treturn 1\n}\n\nfunc Added() int {\n\treturn 9\n}\n",
		// The separator is the symbol's, so there is no remainder at all.
		wantRows: "[Added MOD +4/-0]",
	}, {
		name:     "go deletion",
		path:     "a.go",
		head:     "package p\n\nfunc Keep() int {\n\treturn 1\n}\n\nfunc Doomed() int {\n\treturn 2\n}\n",
		work:     "package p\n\nfunc Keep() int {\n\treturn 1\n}\n",
		wantRows: "[Doomed DELETED +0/-4]",
	}, {
		name:     "typescript insertion",
		path:     "b.ts",
		head:     "export function g(): number {\n  return 1;\n}\n",
		work:     "export function g(): number {\n  return 1;\n}\n\nexport function h(): number {\n  return 2;\n}\n",
		wantRows: "[h MOD +4/-0]",
	}, {
		name:     "python insertion owns both blank lines",
		path:     "c.py",
		head:     "def g():\n    return 1\n",
		work:     "def g():\n    return 1\n\n\ndef h():\n    return 2\n",
		wantRows: "[h MOD +4/-0]",
	}, {
		name:     "python deletion owns both blank lines",
		path:     "c.py",
		head:     "def g():\n    return 1\n\n\ndef h():\n    return 2\n\n\ndef i():\n    return 3\n",
		work:     "def g():\n    return 1\n\n\ndef i():\n    return 3\n",
		wantRows: "[h DELETED +0/-4]",
	}, {
		name: "a container member owns no blank line",
		path: "d.go",
		head: "package p\n\ntype S struct {\n\tA int\n}\n",
		work: "package p\n\ntype S struct {\n\tA int\n\tB int\n}\n",
		// A member is separated by one newline, not a blank line, so
		// nothing extra is attributed and the container gains no phantom line.
		wantRows: "[S.B MOD +1/-0]",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			// Each case builds its own gittest repo under its own t.TempDir()
			// and touches no shared package state, no t.Setenv, no t.Chdir --
			// safe to run concurrently with its four siblings.
			t.Parallel()
			dir, repo := gittest.RepoWithFile(t.Context(), t, tc.path, tc.head, "chore: fixture")
			gittest.Write(t, dir, tc.path, tc.work)

			if got := describeRows(rowsFor(t, dir, repo, tc.path)); got != tc.wantRows {
				t.Errorf("rows = %s; want %s", got, tc.wantRows)
			}
		})
	}
}

// TestRun_ScopeUsageErrorsAreTyped covers the scope contradictions Run
// detects itself. They must arrive as *UsageError, because internal/app
// maps that type — and nothing else — to exit 129 rather than to the
// exit 128 a git-level failure gets; the distinction is what tells a caller
// whether they mistyped the command or whether git broke.
func TestRun_ScopeUsageErrorsAreTyped(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)

	for _, tc := range []struct {
		name string
		opts Options
		want string
	}{{
		name: "--range with a positional range",
		opts: Options{RangeFlag: "HEAD~1..HEAD", PositionalRange: "HEAD~2..HEAD"},
		want: "--range and a positional revision range are mutually exclusive",
	}, {
		name: "--staged with a revision range",
		opts: Options{Staged: true, RangeFlag: "HEAD~1..HEAD"},
		want: "--staged/--unstaged and a revision range are mutually exclusive",
	}, {
		name: "three revisions",
		opts: Options{Revisions: []string{"HEAD", "HEAD", "HEAD"}},
		want: "at most two revision arguments are accepted",
	}, {
		name: "a rev:path pair with a pathspec too",
		opts: Options{RevPaths: []cli.RevPath{{Rev: "HEAD~1", Path: "a.go"}, {Rev: "HEAD", Path: "a.go"}}, Files: []string{"a.go"}},
		want: "a two-blob \"A:f.go B:f.go\" scope is exclusive of every other scope selector and pathspec",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Run(t.Context(), repo, dir, tc.opts)

			var uerr *UsageError
			if !errors.As(err, &uerr) {
				t.Fatalf("Run error = %v (%T); want *UsageError", err, err)
			}
			if uerr.Error() != tc.want {
				t.Errorf("Error() = %q; want %q", uerr.Error(), tc.want)
			}
		})
	}
}

// TestRun_RevPathTwoBlobScope pins the "A:f.go B:f.go" scope end-to-end
// through Run: the identical path at two arbitrary revisions attributes by
// symbol exactly like any other scope, --sym filters it the same way, and
// a lone (unpaired) rev:path stays refused rather than silently becoming
// this feature by accident.
func TestRun_RevPathTwoBlobScope(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", "package p\n\nfunc Foo() int { return 1 }\n\nfunc Bar() int { return 2 }\n", "chore: v1")
	gittest.Write(t, dir, "a.go", "package p\n\nfunc Foo() int { return 11 }\n\nfunc Bar() int { return 22 }\n")
	gittest.Commit(t.Context(), t, dir, "chore: v2")
	// A third, unrelated commit -- proves the comparison is strictly
	// between the two named revisions, not "HEAD and its parent" by
	// coincidence.
	gittest.Write(t, dir, "b.go", "package p\n\nfunc Unrelated() {}\n")
	gittest.Commit(t.Context(), t, dir, "chore: unrelated change")

	report, err := Run(t.Context(), repo, dir, Options{
		RevPaths: []cli.RevPath{{Rev: "HEAD~2", Path: "a.go"}, {Rev: "HEAD~1", Path: "a.go"}},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	fr, ok := findFile(report.Files, "a.go")
	if !ok {
		t.Fatalf("Files = %+v; want a.go present", report.Files)
	}
	var symbols []string
	for _, r := range fr.Rows {
		symbols = append(symbols, r.Symbol)
	}
	if !slices.Contains(symbols, "Foo") || !slices.Contains(symbols, "Bar") {
		t.Errorf("symbols = %v; want both Foo and Bar changed between HEAD~2 and HEAD~1", symbols)
	}
	if len(report.Files) != 1 {
		t.Errorf("Files = %+v; want only a.go -- b.go belongs to a later commit than either endpoint", report.Files)
	}

	filtered, err := Run(t.Context(), repo, dir, Options{
		RevPaths: []cli.RevPath{{Rev: "HEAD~2", Path: "a.go"}, {Rev: "HEAD~1", Path: "a.go"}},
		Syms:     []SymRef{{File: "a.go", Name: "Foo"}},
	})
	if err != nil {
		t.Fatalf("Run with --sym: %v", err)
	}
	fr, ok = findFile(filtered.Files, "a.go")
	if !ok || len(fr.Rows) != 1 || fr.Rows[0].Symbol != "Foo" {
		t.Fatalf("filtered Files = %+v; want exactly one Foo row", filtered.Files)
	}
}

// TestRun_RenameWithQuotedNameAttributesBothSides is the regression for
// git's C-quoting of a name holding a quote, tab or backslash: numstat's
// newline form quotes such a name even with core.quotePath=false, so the
// path the report looked up was not the path git named. Reading numstat -z
// keeps the name literal. Git also stops abbreviating a rename as
// "old => new" here -- the two sides are separate NUL-terminated fields --
// so both sides have to keep resolving to the real content.
func TestRun_RenameWithQuotedNameAttributesBothSides(t *testing.T) {
	t.Parallel()
	const oldName = "pkg/o\"ld\tname.go"
	const newName = "pkg/n\"ew\tname.go"
	dir, repo := gittest.RepoWithFile(t.Context(), t, oldName, "package p\n\nfunc Foo() int { return 1 }\n", "chore: initial")
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o750); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t.Context(), t, dir, "mv", oldName, newName)

	report, err := Run(t.Context(), repo, dir, Options{Staged: true})
	if err != nil {
		t.Fatalf("Run --staged: %v", err)
	}
	fr, ok := findFile(report.Files, newName)
	if !ok {
		t.Fatalf("report.Files = %+v; want the rename listed under its real name %q", report.Files, newName)
	}
	if len(fr.Rows) != 1 || fr.Rows[0].Status != StatusMod {
		t.Errorf("%q rows = %+v; want one MOD row", newName, fr.Rows)
	}
}

// TestRun_FileAndRowOrderIsPathThenPosition pins docs/USAGE.md's stable
// ordering contract at the unit lane: files sorted alphabetically by path
// (sortReport), rows within a file sorted by source position, not by
// symbol name (attributeSymbols' own SortStableFunc by pos). The e2e lane
// covers this too, but a regression in either sort would pass `go test -short ./...`
// without this unit case. Two files guard the path sort; each declaring Zebra before
// Apple in source order guards the position sort against an accidental
// alphabetical one.
func TestRun_FileAndRowOrderIsPathThenPosition(t *testing.T) {
	t.Parallel()
	src := "package p\n\nfunc Zebra() int { return 1 }\n\nfunc Apple() int { return 2 }\n"
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "b.go", src)
	gittest.Write(t, dir, "a.go", src)
	gittest.Commit(t.Context(), t, dir, "chore: fixture")

	edited := strings.NewReplacer("return 1", "return 11", "return 2", "return 22").Replace(src)
	gittest.Write(t, dir, "a.go", edited)
	gittest.Write(t, dir, "b.go", edited)

	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.Files) != 2 || report.Files[0].Path != "a.go" || report.Files[1].Path != "b.go" {
		t.Fatalf("Files = %+v; want a.go before b.go", report.Files)
	}
	for _, f := range report.Files {
		if len(f.Rows) != 2 || f.Rows[0].Symbol != "Zebra" || f.Rows[1].Symbol != "Apple" {
			t.Errorf("%s rows = %+v; want Zebra before Apple (source order, not alphabetical)", f.Path, f.Rows)
		}
	}
}

// TestRun_UntrackedFileAttributesPerSymbol pins buildUntrackedReport's own
// per-symbol attribution: an untracked file with two functions emits two
// MOD rows, not one collapsed (untracked) row, and --sym filters to just
// one of them exactly like it would for a brand-new tracked file.
func TestRun_UntrackedFileAttributesPerSymbol(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "new.go", "package p\n\nfunc First() int { return 1 }\n\nfunc Second() int { return 2 }\n")
	// Deliberately never `git add`ed -- LsFilesOthers is what surfaces it.

	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	fr, ok := findFile(report.Files, "new.go")
	if !ok {
		t.Fatalf("Files = %+v; want new.go present", report.Files)
	}
	var symbols []string
	for _, r := range fr.Rows {
		if r.Status == StatusUntracked {
			t.Errorf("row %+v; want per-symbol MOD rows, not a collapsed UNTRACKED row", r)
		}
		if r.Symbol != "" {
			symbols = append(symbols, r.Symbol)
		}
	}
	if !slices.Contains(symbols, "First") || !slices.Contains(symbols, "Second") {
		t.Errorf("symbols = %v; want both First and Second", symbols)
	}

	filtered, err := Run(t.Context(), repo, dir, Options{Syms: []SymRef{{File: "new.go", Name: "Second"}}})
	if err != nil {
		t.Fatalf("Run with --sym: %v", err)
	}
	fr, ok = findFile(filtered.Files, "new.go")
	if !ok || len(fr.Rows) != 1 || fr.Rows[0].Symbol != "Second" {
		t.Fatalf("filtered Files = %+v; want exactly one Second row", filtered.Files)
	}
}

// TestRun_ContainerEscalationNoticeOnlyUnderSymFilter pins the diff-side
// half of internal/synth's own container escalation (classify.go's
// escalateToContainer): committing a member of a class new to HEAD widens
// staging to the whole class, and a --sym-filtered `rgit diff` on just that
// member would otherwise hide that its sibling is coming along too. The
// notice fires only under --sym -- the unfiltered listing already shows
// every sibling as its own row, so repeating it there would just be noise.
func TestRun_ContainerEscalationNoticeOnlyUnderSymFilter(t *testing.T) {
	// cannot Parallel because t.Setenv below
	dir, repo := gittest.New(t.Context(), t)
	t.Setenv("PATH", gittest.PathWithGitOnly(t))
	gittest.Write(t, dir, "new.ts", "class Widget {\n  foo(): number { return 1 }\n\n  bar(): number { return 2 }\n}\n")

	unfiltered, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, w := range unfiltered.Warnings {
		if strings.Contains(w, "is new; rgit commit would stage the whole container") {
			t.Errorf("unfiltered Warnings = %v; want no escalation notice with no --sym filter", unfiltered.Warnings)
		}
	}

	filtered, err := Run(t.Context(), repo, dir, Options{Syms: []SymRef{{File: "new.ts", Name: "foo"}}})
	if err != nil {
		t.Fatalf("Run with --sym: %v", err)
	}
	found := false
	for _, w := range filtered.Warnings {
		if w == "new.ts: Widget.foo: Widget is new; rgit commit would stage the whole container, not just Widget.foo" {
			found = true
		}
	}
	if !found {
		t.Errorf("filtered Warnings = %v; want the container-escalation notice for Widget", filtered.Warnings)
	}
}

func findFile(files []FileReport, path string) (FileReport, bool) {
	for _, f := range files {
		if f.Path == path {
			return f, true
		}
	}
	return FileReport{}, false
}

// TestRun_BinaryChangeReportsDashCounts pins run.go's binary short-circuit
// (buildFileReport's addedStr == "-" && deletedStr == "-" branch) at the
// unit lane: rgit_e2e_test.go's TestDiff_BinaryRowUsesDashCounts proves a
// real worktree binary change surfaces as StatusBinary with "-" counts
// end to end, but render_test.go only ever constructs StatusBinary rows by
// hand for rendering, never exercising Run's own classification of one.
func TestRun_BinaryChangeReportsDashCounts(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	binary := []byte("PNGFAKE\x00\x01binary")
	gittest.Write(t, dir, "logo.bin", string(binary))
	gittest.Git(t.Context(), t, dir, "add", "--", "logo.bin")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "add binary")

	changed := append(append([]byte(nil), binary...), 'X')
	gittest.Write(t, dir, "logo.bin", string(changed))

	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got *FileReport
	for i := range report.Files {
		if report.Files[i].Path == "logo.bin" {
			got = &report.Files[i]
		}
	}
	if got == nil || len(got.Rows) != 1 {
		t.Fatalf("report for logo.bin = %+v; want exactly one row", got)
	}
	row := got.Rows[0]
	if row.Status != StatusBinary || row.Added != "-" || row.Deleted != "-" {
		t.Errorf("logo.bin row = %+v; want StatusBinary with \"-\" counts", row)
	}
}

// An untracked binary has no countable lines, so its row carries "-" counts like a tracked one.
func TestRun_UntrackedBinaryReportsDashCounts(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "keep.go", "package p\n", "chore: initial")
	gittest.Write(t, dir, "blob.bin", "PNGFAKE\x00\x01binary")

	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	fr, ok := findFile(report.Files, "blob.bin")
	if !ok || len(fr.Rows) != 1 || fr.Rows[0].Status != StatusUntracked || fr.Rows[0].Added != "-" || fr.Rows[0].Deleted != "-" {
		t.Errorf("blob.bin = %+v; want one UNTRACKED -/- row", fr)
	}
}

// TestRun_FreeFloatingCommentIsUnanchorable pins docs/ANCHORS.md's example
// at the unit lane: a comment separated from every declaration by a blank
// line on both sides belongs to no symbol, so editing only it must surface
// as (unanchorable) and neither neighbouring function may show any change
// -- the sum-of-hunks invariant. The e2e lane exercises this path too;
// this unit case drives a Go free-floating comment through attributeSymbols/Run
// rather than setext attribution and hand-built rows.
func TestRun_FreeFloatingCommentIsUnanchorable(t *testing.T) {
	t.Parallel()
	const before = `package notes

func A() int {
	return 1
}

// free-floating note

func B() int {
	return 2
}
`
	const after = `package notes

func A() int {
	return 1
}

// free-floating note, edited

func B() int {
	return 2
}
`
	dir, repo := gittest.RepoWithFile(t.Context(), t, "notes.go", before, "chore: fixture")
	gittest.Write(t, dir, "notes.go", after)

	rows := rowsFor(t, dir, repo, "notes.go")

	var found bool
	for _, r := range rows {
		if r.Status == StatusUnanchorable {
			found = true
			if r.Added != "1" || r.Deleted != "1" {
				t.Errorf("UNANCHORABLE row = %+v; want Added=1 Deleted=1", r)
			}
		}
		if r.Symbol != "" {
			t.Errorf("neither A nor B changed; the comment edit must not be attributed to a symbol: %+v", r)
		}
	}
	if !found {
		t.Fatalf("comment-only change between two functions must surface as UNANCHORABLE: %+v", rows)
	}
}

// TestRun_UntrackedSymlinkIsOneCollapsedRowCountedFromItsTarget pins that an
// untracked symlink is reported the way commit counts it: one UNTRACKED row
// for the link's target text, never the symbols of the file it points at, and
// a dangling link is listed rather than skipped as vanished.
func TestRun_UntrackedSymlinkIsOneCollapsedRowCountedFromItsTarget(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	gittest.Write(t, dir, "real.go", "package p\n\nfunc Kept() int { return 1 }\n")
	for link, target := range map[string]string{"alias.go": "real.go", "dangling.go": "gone.go"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}

	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, link := range []string{"alias.go", "dangling.go"} {
		fr, ok := findFile(report.Files, link)
		if !ok || len(fr.Rows) != 1 || fr.Rows[0].Status != StatusUntracked || fr.Rows[0].Symbol != "" || fr.Rows[0].Added != "1" || fr.Rows[0].Deleted != "0" {
			t.Errorf("%s = %+v; want one collapsed UNTRACKED 1/0 row", link, fr)
		}
	}
	for _, w := range report.Warnings {
		if strings.Contains(w, "alias.go") || strings.Contains(w, "dangling.go") {
			t.Errorf("unexpected warning %q", w)
		}
	}
}

// TestRun_ModifiedTrackedSymlinkIsOneNoSymbolsRow pins that a retargeted
// tracked symlink with a source extension is never read through its target,
// whether that points outside the repo, at a directory or at another source
// file.
func TestRun_ModifiedTrackedSymlinkIsOneNoSymbolsRow(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	ctx := t.Context()
	gittest.Write(t, dir, "t2.go", "package p\n\nfunc A() {}\n")
	gittest.Write(t, dir, "t3.go", "package p\n\nfunc B() {}\n")
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("t2.go", filepath.Join(dir, "l.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	gittest.Git(ctx, t, dir, "add", ".")
	gittest.Commit(ctx, t, dir, "chore: link")

	for _, target := range []string{"/etc/hostname", "real", "t3.go"} {
		if err := os.Remove(filepath.Join(dir, "l.go")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "l.go")); err != nil {
			t.Fatal(err)
		}
		report, err := Run(ctx, repo, dir, Options{})
		if err != nil {
			t.Fatalf("target %s: Run: %v", target, err)
		}
		fr, ok := findFile(report.Files, "l.go")
		if !ok || len(fr.Rows) != 1 || fr.Rows[0].Status != StatusNoSymbols || fr.Rows[0].Added != "1" || fr.Rows[0].Deleted != "1" {
			t.Errorf("target %s: l.go = %+v; want one NO-SYMBOLS 1/1 row", target, fr)
		}
	}

	var rerr *resolve.ResolveError
	if _, err := validateSym(ctx, repo, dir, Scope{Old: revSide("HEAD"), New: worktreeSide()}, SymRef{File: "l.go", Name: "A"}); !errors.As(err, &rerr) {
		t.Errorf("validateSym on a symlink = %v; want an unresolved anchor, not a read through the link", err)
	}
}

// TestRun_StagedRenameAcrossDirectoryDepth pins the brace-shorthand form
// where one side is empty ("a/{ => lib/server}/f.ts"): the empty side's
// path has exactly one separator between prefix and suffix, so HEAD content
// resolves in both directions.
func TestRun_StagedRenameAcrossDirectoryDepth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, from, to string }{
		{"into new subdirectory", "a/f.ts", "a/lib/server/f.ts"},
		{"out of subdirectory", "a/lib/f.ts", "a/f.ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, repo := gittest.RepoWithFile(t.Context(), t, tc.from, "export const x = 1;\n", "chore: initial")
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(tc.to)), 0o750); err != nil {
				t.Fatal(err)
			}
			gittest.Git(t.Context(), t, dir, "mv", tc.from, tc.to)

			report, err := Run(t.Context(), repo, dir, Options{Staged: true})
			if err != nil {
				t.Fatalf("Run --staged after %s -> %s: %v", tc.from, tc.to, err)
			}
			if _, ok := findFile(report.Files, tc.to); !ok {
				t.Errorf("report.Files = %+v; want an entry for %s", report.Files, tc.to)
			}
		})
	}
}

// TestRun_ZeroCountChangeIsNotAModeRow pins the classification of a change
// git reports with 0 added / 0 deleted that is not a mode edit: a staged pure
// rename and an added empty file keep a named row, never "mode 644->644"
// (or "?->644" for the empty addition). Only a genuine mode disagreement is a
// MODE row; everything else keeps a row of its own at the path git lists it
// under.
func TestRun_ZeroCountChangeIsNotAModeRow(t *testing.T) {
	t.Parallel()

	t.Run("pure rename", func(t *testing.T) {
		t.Parallel()
		dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", "package p\n\nfunc A() int { return 1 }\n", "chore: initial")
		gittest.Git(t.Context(), t, dir, "mv", "a.go", "b.go")

		report, err := Run(t.Context(), repo, dir, Options{Staged: true})
		if err != nil {
			t.Fatalf("Run --staged: %v", err)
		}
		for _, f := range report.Files {
			for _, r := range f.Rows {
				if r.Status == StatusMode {
					t.Errorf("%s row = %+v; want no MODE row for a pure rename", f.Path, r)
				}
			}
		}
		fr, ok := findFile(report.Files, "b.go")
		if !ok {
			t.Fatalf("report.Files = %+v; want the rename listed at b.go", report.Files)
		}
		if len(fr.Rows) != 1 || fr.Rows[0].Status != StatusMod || fr.Rows[0].Added != "0" || fr.Rows[0].Deleted != "0" {
			t.Errorf("b.go rows = %+v; want one MOD 0/0 row", fr.Rows)
		}
	})

	t.Run("added empty file", func(t *testing.T) {
		t.Parallel()
		dir, repo := gittest.RepoWithFile(t.Context(), t, "keep.go", "package p\n", "chore: initial")
		gittest.Write(t, dir, "empty.go", "")
		gittest.Git(t.Context(), t, dir, "add", "empty.go")

		report, err := Run(t.Context(), repo, dir, Options{Staged: true})
		if err != nil {
			t.Fatalf("Run --staged: %v", err)
		}
		fr, ok := findFile(report.Files, "empty.go")
		if !ok {
			t.Fatalf("report.Files = %+v; want empty.go present", report.Files)
		}
		if len(fr.Rows) != 1 || fr.Rows[0].Status == StatusMode {
			t.Errorf("empty.go rows = %+v; want no MODE row for an added empty file", fr.Rows)
		}
	})

	t.Run("deleted empty file", func(t *testing.T) {
		t.Parallel()
		dir, repo := gittest.RepoWithFile(t.Context(), t, "empty.go", "", "chore: initial")
		if err := os.Remove(filepath.Join(dir, "empty.go")); err != nil {
			t.Fatal(err)
		}

		report, err := Run(t.Context(), repo, dir, Options{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		fr, ok := findFile(report.Files, "empty.go")
		if !ok || len(fr.Rows) != 1 || fr.Rows[0].Status != StatusDeleted || fr.Rows[0].Added != "0" || fr.Rows[0].Deleted != "0" {
			t.Errorf("empty.go = %+v; want one DELETED 0/0 row", fr)
		}
	})

	t.Run("a real mode change keeps its MODE row", func(t *testing.T) {
		t.Parallel()
		dir, repo := gittest.RepoWithFile(t.Context(), t, "script.sh", "#!/bin/sh\n", "chore: initial")
		if err := os.Chmod(filepath.Join(dir, "script.sh"), 0o755); err != nil { //nolint:gosec // executable mode is the behavior under test
			t.Fatal(err)
		}
		gittest.Git(t.Context(), t, dir, "add", "script.sh")

		report, err := Run(t.Context(), repo, dir, Options{Staged: true})
		if err != nil {
			t.Fatalf("Run --staged: %v", err)
		}
		fr, ok := findFile(report.Files, "script.sh")
		if !ok || len(fr.Rows) != 1 || fr.Rows[0].Status != StatusMode {
			t.Fatalf("script.sh rows = %+v; want one MODE row", fr.Rows)
		}
	})
}

// TestWithPathspecs_ClosesOptionsBeforeRevisions pins the argument shape
// both diff readers receive: the scope's own options, then
// --end-of-options, then its revisions, then the pathspecs after "--". The
// separator is the second half of the --range guard -- it is what makes a
// revision beginning with "-" a bad revision rather than another git option
// -- and it must sit before the revision, never before the pathspec
// separator (two "--" in a row is itself an error).
func TestWithPathspecs_ClosesOptionsBeforeRevisions(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		args     []string
		pathspec []string
		want     []string
	}{
		{"no args", nil, nil, []string{"--end-of-options"}},
		{"staged stays an option", []string{"--staged"}, nil, []string{"--staged", "--end-of-options"}},
		{"revision after the separator", []string{"HEAD"}, []string{"a.go"}, []string{"--end-of-options", "HEAD", "--", "a.go"}},
		{"range after the separator", []string{"HEAD~1..HEAD"}, nil, []string{"--end-of-options", "HEAD~1..HEAD"}},
		{"two revisions", []string{"HEAD~1", "HEAD"}, nil, []string{"--end-of-options", "HEAD~1", "HEAD"}},
		{"two blob refs", []string{"HEAD:a.go", ":a.go"}, nil, []string{"--end-of-options", "HEAD:a.go", ":a.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := withPathspecs(tc.args, tc.pathspec)
			if !slices.Equal(got, tc.want) {
				t.Errorf("withPathspecs(%v, %v) = %v; want %v", tc.args, tc.pathspec, got, tc.want)
			}
		})
	}
}

// A checkout that converts LF to CRLF leaves every worktree line differing
// from the blob by its CR; git diff compares the worktree's clean form, so
// only the edited symbol may show.
func TestRun_CRLFCheckoutReportsOnlyTheEditedSymbol(t *testing.T) {
	t.Parallel()
	const lf = "package p\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n\nfunc C() int {\n\treturn 3\n}\n"
	crlf := strings.ReplaceAll(strings.Replace(lf, "return 2", "return 22", 1), "\n", "\r\n")
	for name, setup := range map[string]func(dir string){
		"core.autocrlf=true": func(dir string) {
			gittest.Git(t.Context(), t, dir, "config", "core.autocrlf", "true")
		},
		"eol=crlf attribute": func(dir string) {
			gittest.Write(t, dir, ".gitattributes", "*.go text eol=crlf\n")
			gittest.Commit(t.Context(), t, dir, "chore: crlf checkout")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", lf, "chore: initial")
			setup(dir)
			gittest.Write(t, dir, "a.go", crlf)

			report, err := Run(t.Context(), repo, dir, Options{})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			file, ok := findFile(report.Files, "a.go")
			if !ok {
				t.Fatalf("report.Files = %+v; want a.go", report.Files)
			}
			var symbols []string
			for _, row := range file.Rows {
				symbols = append(symbols, row.Symbol)
			}
			if !slices.Equal(symbols, []string{"B"}) {
				t.Errorf("changed symbols = %q; want [B]", symbols)
			}
		})
	}
}

func TestRun_StructuredDataCollapsesUnderIgnoreCase(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "Config.JSON", "{\n  \"name\": \"a\",\n  \"version\": 1\n}\n", "chore: config")
	gittest.Git(t.Context(), t, dir, "config", "core.ignorecase", "true")
	gittest.Write(t, dir, "Config.JSON", "{\n  \"name\": \"b\",\n  \"version\": 2\n}\n")

	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	porcelain := RenderPorcelain(report)
	if strings.Contains(porcelain, "\tname\t") || strings.Contains(porcelain, "\tversion\t") {
		t.Errorf("RenderPorcelain = %q; want one path-only row (commit refuses FILE:key)", porcelain)
	}
}

func TestRun_UntrackedStructuredDataCollapses(t *testing.T) {
	t.Parallel()
	dir, repo := newDiffTestRepo(t)
	gittest.Git(t.Context(), t, dir, "config", "core.ignorecase", "true")
	gittest.Write(t, dir, "Config.JSON", "{\n  \"name\": \"a\",\n  \"version\": 1\n}\n")

	report, err := Run(t.Context(), repo, dir, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	porcelain := RenderPorcelain(report)
	if strings.Contains(porcelain, "\tname\t") || strings.Contains(porcelain, "\tversion\t") {
		t.Errorf("RenderPorcelain = %q; want one path-only row (commit refuses FILE:key)", porcelain)
	}
	// docs/CODES.md: an untracked file with a grammar attributes as MOD, so the collapsed row does too.
	if want := "Config.JSON\t\tMOD\t4\t0\n"; porcelain != want {
		t.Errorf("RenderPorcelain = %q; want %q", porcelain, want)
	}
}

func bracketRepo(t *testing.T) (string, *gitx.Repo) {
	t.Helper()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "app/[id]/page.py", "def A():\n    return 1\n", "chore: bracket")
	gittest.Write(t, dir, "app/i/page.py", "def A():\n    return 1\n")
	gittest.Git(t.Context(), t, dir, "add", "app/i/page.py")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "chore: sibling")
	return dir, repo
}

func assertOnlyBracketFile(t *testing.T, report *Report) {
	t.Helper()
	if len(report.Files) != 1 || report.Files[0].Path != "app/[id]/page.py" {
		t.Errorf("report.Files = %+v; want only app/[id]/page.py", report.Files)
	}
}

func TestRun_BracketFileIsNotAGlob(t *testing.T) {
	t.Parallel()
	dir, repo := bracketRepo(t)
	gittest.Write(t, dir, "app/[id]/page.py", "def A():\n    return 2\n")
	gittest.Write(t, dir, "app/i/page.py", "def A():\n    return 2\n")

	report, err := Run(t.Context(), repo, dir, Options{Files: []string{"app/[id]/page.py"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertOnlyBracketFile(t, report)
}

func TestRun_BracketFileStagedDeletionIsNotAGlob(t *testing.T) {
	t.Parallel()
	dir, repo := bracketRepo(t)
	gittest.Write(t, dir, "app/i/page.py", "def A():\n    return 2\n")
	gittest.Git(t.Context(), t, dir, "rm", "-q", ":(literal)app/[id]/page.py")

	report, err := Run(t.Context(), repo, dir, Options{Files: []string{"app/[id]/page.py"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertOnlyBracketFile(t, report)
}

func TestRun_BracketFileOnlyInRangeIsNotAGlob(t *testing.T) {
	t.Parallel()
	dir, repo := bracketRepo(t)
	gittest.Git(t.Context(), t, dir, "rm", "-q", ":(literal)app/[id]/page.py")
	gittest.Write(t, dir, "app/i/page.py", "def A():\n    return 2\n")
	gittest.Git(t.Context(), t, dir, "add", "app/i/page.py")
	gittest.Git(t.Context(), t, dir, "commit", "-q", "-m", "chore: delete bracket")

	report, err := Run(t.Context(), repo, dir, Options{RangeFlag: "HEAD~1..HEAD", Files: []string{"app/[id]/page.py"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertOnlyBracketFile(t, report)
}
