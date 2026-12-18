package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// newClassifyRepo builds a real repository for the precedence table to be
// tested against. The
// rules are defined in terms of what git itself answers -- "resolves via
// rev-parse --verify", "exists in the worktree or at HEAD" -- so a double
// here would be asserting this package's own assumptions about git back at
// itself, which is precisely the drift CONTRIBUTING warns about.
//
// Layout, chosen so every rule has something to claim:
//
//	a.go                 committed, exists at HEAD and in the worktree
//	src/notes:draft.md   a legal path that itself contains a colon
//	gone.go              committed, then deleted from the worktree
func newClassifyRepo(t *testing.T) (checker *GitPathChecker, revs GitRevisionResolver, ctx context.Context) {
	t.Helper()
	root, repo := gittest.New(t.Context(), t)

	gittest.Write(t, root, "a.go", "package a\n\nfunc A() {}\n")
	gittest.Write(t, root, "src/notes:draft.md", "# draft\n")
	gittest.Write(t, root, "gone.go", "package a\n\nfunc Gone() {}\n")
	gittest.Commit(t.Context(), t, root, "chore: fixtures")
	if err := os.Remove(filepath.Join(root, "gone.go")); err != nil {
		t.Fatal(err)
	}

	return &GitPathChecker{Root: root, Repo: repo}, GitRevisionResolver{Repo: repo}, t.Context()
}

// TestClassifyArgs_PrecedenceTable walks docs/USAGE.md § Argument shape's
// six rules in one pass. Each case names the rule it pins and why that rule
// has to win over the ones below it -- the ordering is the whole design,
// since several tokens satisfy more than one test.
func TestClassifyArgs_PrecedenceTable(t *testing.T) {
	t.Parallel()
	checker, revs, ctx := newClassifyRepo(t)

	for _, tc := range []struct {
		name           string
		args           []string
		allowRevisions bool
		want           []Classification
	}{{
		name: "rule 1: everything after -- is a pathspec, even an anchor shape",
		args: []string{"--", "a.go:A", "nosuch.go"},
		want: []Classification{
			{Kind: KindPathspec, Pathspec: "a.go:A"},
			{Kind: KindPathspec, Pathspec: "nosuch.go"},
		},
	}, {
		name: "rule 2: leading colon is magic, passed through verbatim",
		args: []string{":(exclude)docs/*", ":/src"},
		want: []Classification{
			{Kind: KindPathspec, Pathspec: ":(exclude)docs/*"},
			{Kind: KindPathspec, Pathspec: ":/src"},
		},
	}, {
		name:           "rule 3: a revision resolves before the path test",
		args:           []string{"HEAD"},
		allowRevisions: true,
		want:           []Classification{{Kind: KindRevision, Revision: "HEAD"}},
	}, {
		name:           "rule 3: rev:path becomes a blob reference, not an anchor",
		args:           []string{"HEAD:a.go"},
		allowRevisions: true,
		want:           []Classification{{Kind: KindRevPath, RevPath: RevPath{Rev: "HEAD", Path: "a.go"}}},
	}, {
		name: "rule 4: an existing path beats the colon split",
		args: []string{"src/notes:draft.md"},
		want: []Classification{{Kind: KindPathspec, Pathspec: "src/notes:draft.md"}},
	}, {
		name: "rule 4: a path present only at HEAD still claims the token",
		args: []string{"gone.go"},
		want: []Classification{{Kind: KindPathspec, Pathspec: "gone.go"}},
	}, {
		name: "rule 5: split at the LAST colon into an existing path plus a name",
		args: []string{"a.go:A"},
		want: []Classification{{Kind: KindAnchor, Anchor: Anchor{File: "a.go", Name: "A"}}},
	}, {
		name: "rule 5 reaches a file that exists only at HEAD",
		args: []string{"gone.go:Gone"},
		want: []Classification{{Kind: KindAnchor, Anchor: Anchor{File: "gone.go", Name: "Gone"}}},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ClassifyArgs(ctx, tc.args, tc.allowRevisions, checker, revs)
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.DeepEquals(got, tc.want))
		})
	}
}

// TestClassifyArgs_Rule5NameMayContainColons pins both halves of rule 5's
// scan. Starting at the last colon is what keeps a path that itself carries
// one splitting as it always did; continuing leftwards is what lets a name
// carry one, which CSS anchors do constantly ("a:hover", "*::before",
// "@media (max-width: 600px)"). Before the scan, rgit refused anchors its own
// `symbols` had printed -- 462 of 3054 across 36 of 59 surveyed stylesheets.
func TestClassifyArgs_Rule5NameMayContainColons(t *testing.T) {
	t.Parallel()
	checker, revs, ctx := newClassifyRepo(t)

	for _, tc := range []struct {
		name, arg, file, sym string
	}{
		{"name carries colons", "a.go:a:hover", "a.go", "a:hover"},
		{"name carries a doubled colon", "a.go:*::before", "a.go", "*::before"},
		{"name carries a colon and spaces", "a.go:@media (max-width: 600px)", "a.go", "@media (max-width: 600px)"},
		// The path itself contains a colon, and the last-colon split is
		// still tried first, so this resolves exactly as it did before the
		// scan existed rather than being cut at the path's own colon.
		{"path carries a colon", "src/notes:draft.md:Heading", "src/notes:draft.md", "Heading"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ClassifyArgs(ctx, []string{tc.arg}, true, checker, revs)
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.DeepEquals(got, []Classification{{
				Kind:   KindAnchor,
				Anchor: Anchor{File: tc.file, Name: tc.sym},
			}}))
		})
	}
}

// TestClassifyArgs_Rule6ListsWhatItTried is the error path: rule 6 exists to
// say why a token was rejected, so the message has to name each rule that
// was actually applied -- and only those, since rule 3 is diff-only.
func TestClassifyArgs_Rule6ListsWhatItTried(t *testing.T) {
	t.Parallel()
	checker, revs, ctx := newClassifyRepo(t)

	_, err := ClassifyArgs(ctx, []string{"nosuch.go:Nope"}, true, checker, revs)

	var uerr *UnresolvedArgError
	qt.Assert(t, qt.IsTrue(errors.As(err, &uerr)))
	qt.Assert(t, qt.Equals(uerr.Arg, "nosuch.go:Nope"))
	qt.Assert(t, qt.DeepEquals(uerr.Tried, []string{
		"pathspec magic (leading ':')",
		// M5: "or range" dropped -- a positional A..B/A...B range is peeled
		// out by diff.ExtractRangeToken before ClassifyArgs ever sees it
		// (internal/diff/scope.go), so rule 3 never actually tries one via
		// rev-parse --verify; saying it did was false.
		"revision or rev:path (git rev-parse --verify)",
		"existing path (worktree, index, or HEAD)",
		"symbol anchor (existing path + name after a ':')",
	}))
	// Error() is what a caller actually reads (internal/app relays it
	// verbatim behind "rgit: "), so its exact wording is pinned here too --
	// "rules considered", not "tried", since rule 2 above is ruled out by a
	// prefix check rather than a real attempt at resolving the token.
	qt.Assert(t, qt.Equals(uerr.Error(),
		`cannot classify "nosuch.go:Nope": rules considered: pathspec magic (leading ':'); `+
			`revision or rev:path (git rev-parse --verify); existing path (worktree, index, or HEAD); `+
			`symbol anchor (existing path + name after a ':')`))

	// Without revisions the rule-3 line must be absent rather than merely
	// unmatched: a commit invocation never consulted rev-parse at all.
	_, err = ClassifyArgs(ctx, []string{"nosuch.go:Nope"}, false, checker, revs)
	qt.Assert(t, qt.IsTrue(errors.As(err, &uerr)))
	qt.Assert(t, qt.Equals(len(uerr.Tried), 3))

	// The same token, classified both ways, is what makes rule 3 diff-only
	// observable: `rgit diff HEAD:a.go` is a blob reference, while
	// `rgit commit HEAD:a.go` cannot be one -- rule 5 splits it at the last
	// colon and finds no path named "HEAD" to anchor against, so it is
	// refused rather than quietly staging something.
	_, err = ClassifyArgs(ctx, []string{"HEAD:a.go"}, false, checker, revs)
	qt.Assert(t, qt.IsTrue(errors.As(err, &uerr)))
	qt.Assert(t, qt.Equals(uerr.Arg, "HEAD:a.go"))
}

func TestGitPathChecker_IndexOnlyPathExists(t *testing.T) {
	t.Parallel()
	root, repo := gittest.New(t.Context(), t)
	gittest.Write(t, root, "new.go", "package p\n\nfunc New() {}\n")
	gittest.Git(t.Context(), t, root, "add", "new.go")
	if err := os.Remove(filepath.Join(root, "new.go")); err != nil {
		t.Fatal(err)
	}

	checker := &GitPathChecker{Root: root, Repo: repo}
	exists, err := checker.ExistsInWorktreeOrHEAD(t.Context(), "new.go")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(exists))
}

func TestClassifyArgs_IndexOnlyPathIsAnAnchor(t *testing.T) {
	t.Parallel()
	root, repo := gittest.New(t.Context(), t)
	gittest.Write(t, root, "new.go", "package p\n\nfunc New() {}\n")
	gittest.Git(t.Context(), t, root, "add", "new.go")
	if err := os.Remove(filepath.Join(root, "new.go")); err != nil {
		t.Fatal(err)
	}

	checker := &GitPathChecker{Root: root, Repo: repo}
	revs := GitRevisionResolver{Repo: repo}
	got, err := ClassifyArgs(
		t.Context(),
		[]string{"new.go:New"},
		false,
		checker,
		revs,
	)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.DeepEquals(got, []Classification{
		{Kind: KindAnchor, Anchor: Anchor{File: "new.go", Name: "New"}},
	}))
}

func TestGitPathChecker_IntentToAddIgnoredPathExists(t *testing.T) {
	t.Parallel()
	root, repo := gittest.New(t.Context(), t)
	gittest.Write(t, root, ".gitignore", "skip-me.go\n")
	gittest.Write(t, root, "skip-me.go", "package p\n")
	gittest.Git(t.Context(), t, root, "add", ".gitignore")
	gittest.Commit(t.Context(), t, root, "chore: add ignore rule")
	gittest.Git(t.Context(), t, root, "add", "-f", "-N", "skip-me.go")

	checker := &GitPathChecker{Root: root, Repo: repo}
	exists, err := checker.ExistsInWorktreeOrHEAD(t.Context(), "skip-me.go")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(exists))
}

func TestGitPathChecker_IgnoreCaseIndexOnlyPathExists(t *testing.T) {
	t.Parallel()
	root, repo := gittest.New(t.Context(), t)
	gittest.Git(t.Context(), t, root, "config", "core.ignorecase", "true")
	gittest.Write(t, root, "Foo.go", "package p\n\nfunc Foo() {}\n")
	gittest.Git(t.Context(), t, root, "add", "Foo.go")
	if err := os.Remove(filepath.Join(root, "Foo.go")); err != nil {
		t.Fatal(err)
	}

	checker := &GitPathChecker{Root: root, Repo: repo}
	exists, err := checker.ExistsInWorktreeOrHEAD(t.Context(), "foo.go")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(exists))
}

// TestPrefixPath covers the subdirectory rule docs/USAGE.md calls out as
// git's own: a path is relative to where you stand, except for the magic
// git already defines as root-relative.
func TestRootRelativeAbsPath(t *testing.T) {
	t.Parallel()
	checker, _, ctx := newClassifyRepo(t)
	abs := filepath.Join(checker.Root, "a.go")
	exists, err := checker.ExistsInWorktreeOrHEAD(ctx, abs)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(exists))

	outside := filepath.Join(filepath.Dir(checker.Root), "outside.go")
	if err := os.WriteFile(outside, []byte("package o\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = checker.ExistsInWorktreeOrHEAD(ctx, outside)
	qt.Assert(t, qt.ErrorMatches(err, `path ".*" escapes the repository root`))
}

func TestRootRelativeSymlinkedRoot(t *testing.T) {
	t.Parallel()
	root, repo := gittest.New(t.Context(), t)
	gittest.Write(t, root, "a.go", "package a\n")
	gittest.Commit(t.Context(), t, root, "chore: a")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	checker := &GitPathChecker{Root: link, Repo: repo}
	for _, abs := range []string{filepath.Join(link, "a.go"), filepath.Join(root, "a.go")} {
		exists, err := checker.ExistsInWorktreeOrHEAD(t.Context(), abs)
		qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", abs))
		qt.Assert(t, qt.IsTrue(exists), qt.Commentf("%s", abs))
	}
}

func TestPrefixPath(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ prefix, path, want string }{
		{"", "a.go", "a.go"},
		{"", "./a.go", "a.go"},
		{"pkg/deep/", "a.go", "pkg/deep/a.go"},
		{"pkg/deep/", ":/src", ":/src"},
		{"pkg/deep/", ":(top)a.go", ":(top)a.go"},
	} {
		if got := PrefixPath(tc.prefix, tc.path); got != tc.want {
			t.Errorf("PrefixPath(%q, %q) = %q; want %q", tc.prefix, tc.path, got, tc.want)
		}
	}
}

func TestClassifyArgs_GlobMatchingTrackedPathIsPathspec(t *testing.T) {
	t.Parallel()
	checker, revs, ctx := newClassifyRepo(t)

	got, err := ClassifyArgs(ctx, []string{"*.go"}, false, checker, revs)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.DeepEquals(got, []Classification{{Kind: KindPathspec, Pathspec: "*.go"}}))

	_, err = ClassifyArgs(ctx, []string{"*.rs"}, false, checker, revs)
	var uerr *UnresolvedArgError
	qt.Assert(t, qt.IsTrue(errors.As(err, &uerr)))
	qt.Assert(t, qt.StringContains(err.Error(), ":(glob)"))
}

// TestGitPathChecker_AsksTheIndexAboutOnlyTheCandidatePath pins that ruling
// out a colon-bearing tracked path never lists the whole index.
func TestGitPathChecker_AsksTheIndexAboutOnlyTheCandidatePath(t *testing.T) {
	root, repo := gittest.New(t.Context(), t)
	gittest.Write(t, root, "a.go", "package p\n")
	gittest.Git(t.Context(), t, root, "add", "a.go")
	log := filepath.Join(t.TempDir(), "ls-files.log")
	t.Setenv("PATH", gittest.GitShim(t, `case " $* " in *" ls-files "*) printf '%s\n' "$*" >> '`+log+`' ;; esac`))

	checker := &GitPathChecker{Root: root, Repo: repo}
	exists, err := checker.ExistsInWorktreeOrHEAD(t.Context(), "a.go:Sym")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsFalse(exists))

	got, err := os.ReadFile(log) //nolint:gosec // fixture path under t.TempDir
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.StringContains(string(got), "-- :(literal)a.go:Sym"))
}

// TestGitPathChecker_OneSpawnCoversIndexAndHEAD pins that a path the worktree
// lacks is looked up in the index and at HEAD by one git call, not two.
func TestGitPathChecker_OneSpawnCoversIndexAndHEAD(t *testing.T) {
	checker, _, ctx := newClassifyRepo(t)
	gittest.Git(ctx, t, checker.Root, "rm", "--cached", "-q", "gone.go")
	bin, countFile := gittest.CountingGit(t, "")
	t.Setenv("PATH", bin)

	exists, err := checker.ExistsInWorktreeOrHEAD(ctx, "gone.go")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(exists), qt.Commentf("a path only HEAD holds"))
	exists, err = checker.ExistsInWorktreeOrHEAD(ctx, "a.go:Nope")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsFalse(exists))

	info, err := os.Stat(countFile)
	qt.Assert(t, qt.IsNil(err))
	// core.ignorecase once, then one listing per path.
	qt.Assert(t, qt.Equals(info.Size(), int64(3)))
}

func TestRootRelativeEscapeTable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "x.go")
	if err := os.WriteFile(outside, []byte("package o\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{name: "dotdot", path: "..", wantErr: false},
		{name: "dotdot-file", path: "../x", wantErr: false},
		{name: "nested-climb", path: "a/../../x", wantErr: false},
		{name: "abs-outside", path: outside, wantErr: true},
		{name: "symlink-escape", path: link, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := RootRelative(root, "", tt.path)
			if tt.wantErr {
				qt.Assert(t, qt.ErrorMatches(err, `path ".*" escapes the repository root`))
				return
			}
			qt.Assert(t, qt.IsNil(err))
		})
	}
}
