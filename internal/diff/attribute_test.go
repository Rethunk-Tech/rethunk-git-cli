package diff

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

// fakeDeclResolver is the double resolveRegions' own doc comment names: no
// real resolve.Language can make DeclOrder emit a name Resolve then
// rejects (the invariant is enforced inside resolve's own buildIndex,
// independent of any adapter), so this is the only way to exercise that
// branch at all. It implements exactly declResolver, nothing more --
// var _ declResolver = (*resolve.File)(nil) beside the interface is what
// would catch it drifting from the real type's signatures.
type fakeDeclResolver struct {
	names []string
	err   error
}

func (f *fakeDeclResolver) DeclOrder() []string { return f.names }

func (f *fakeDeclResolver) ParseErrorLine() int { return 0 }

func (f *fakeDeclResolver) Resolve(anchor string) (*resolve.Resolution, error) {
	return nil, f.err
}

// TestResolveRegions_DeclOrderNameRejectedByResolveIsAnError guards against
// treating this condition as a legitimate-input edge case: it is an
// internal inconsistency, so it must surface as a loud error rather than
// silently shrinking the region set.
func TestResolveRegions_DeclOrderNameRejectedByResolveIsAnError(t *testing.T) {
	t.Parallel()
	lang, ok := resolve.ForExtension(".go")
	if !ok {
		t.Fatal("resolve: no adapter registered for .go")
	}

	fake := &fakeDeclResolver{
		names: []string{"Foo"},
		err:   errors.New("boom"),
	}

	_, err := resolveRegions(lang, nil, fake)
	if err == nil {
		t.Fatal("resolveRegions: want an error when Resolve rejects a DeclOrder name, got nil")
	}
	if !strings.Contains(err.Error(), "Foo") || !strings.Contains(err.Error(), "internal inconsistency") {
		t.Errorf("resolveRegions error = %q; want it to name the anchor and call out the inconsistency", err.Error())
	}
}

func TestTopLevelComma(t *testing.T) {
	t.Parallel()
	// want is the byte index of the separating comma, or -1 for none. The
	// commas inside strings, calls, and brackets below are all decoys.
	tests := []struct {
		input string
		want  int
	}{
		{"const a = 1, b = 2", 11},
		{"const a = \"hello, world\", b = 2", 24},
		{"const a = `hello, world`, b = 2", 24},
		{"const a = 'hello, world', b = 2", 24},
		{"const a = \"hello\\\"\", b = 2", 19},
		{"const a = fn(1, 2), b = 3", 18},
		{"const a = [1, 2], b = 3", 16},
		{"const a = {x: 1, y: 2}, b = 3", 22},
		{"const a = 1", -1},
	}

	for _, tt := range tests {
		got := topLevelComma([]byte(tt.input))
		if got != tt.want {
			t.Errorf("topLevelComma(%q) = %d; want %d", tt.input, got, tt.want)
		}
	}
}

// TestAttributeSymbols_GoInlineMultiNameConstFallsBackUnanchorable guards
// the diff-layer half of lang_go.go's goSpecNameDeclarations fix: "a" and
// "b" in "const a, b = 1, 2" both resolve, sharing one extent, since
// isMultiDeclaratorLang (attribute.go) includes "go". exclusiveText's
// own containment check treats two regions with the identical extent as
// fully nested in each other, so both empty out rather than double-counting
// the line or mis-attributing the change to whichever name sorts first --
// the change must fall to (unanchorable), honoring this package's "every
// row sums to the file's true total" invariant, and neither "a" nor "b" may
// carry a row of their own.
func TestAttributeSymbols_GoInlineMultiNameConstFallsBackUnanchorable(t *testing.T) {
	t.Parallel()
	lang, ok := resolve.ForExtension(".go")
	if !ok {
		t.Fatal("resolve: no adapter registered for .go")
	}

	oldSrc := []byte("package p\n\nconst a, b = 1, 2\n")
	newSrc := []byte("package p\n\nconst a, b = 1, 3\n")

	rows, err := attributeSymbols(lang, oldSrc, newSrc, 1, 1)
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 1 || rows[0].Status != StatusUnanchorable {
		t.Fatalf("rows = %+v; want exactly one UNANCHORABLE row", rows)
	}
	if rows[0].Added != "1" || rows[0].Deleted != "1" {
		t.Errorf("UNANCHORABLE row = %+v; want Added=1 Deleted=1", rows[0])
	}
}

// A comma in a doc comment, or between TypeScript type parameters, is not a
// second declarator: only names sharing one extent are narrowed, or a change
// in the body of an ordinary function falls to (unanchorable).
func TestAttributeSymbols_CommaOutsideAMultiDeclaratorKeepsTheBody(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ ext, old, new, want string }{
		{".go", "package p\n\n// F does a, b.\nfunc F() int {\n\treturn 1\n}\n", "package p\n\n// F does a, b.\nfunc F() int {\n\treturn 2\n}\n", "F"},
		{".ts", "export function f<T, U>(x: T): T {\n  return x;\n}\n", "export function f<T, U>(x: T): T {\n  return x as T;\n}\n", "f"},
	} {
		lang, ok := resolve.ForExtension(tt.ext)
		if !ok {
			t.Fatalf("no adapter for %s", tt.ext)
		}
		rows, err := attributeSymbols(lang, []byte(tt.old), []byte(tt.new), 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Symbol != tt.want {
			t.Errorf("%s rows = %+v; want one row for %s", tt.ext, rows, tt.want)
		}
	}
}

func TestNarrowMultiDeclarator(t *testing.T) {
	t.Parallel()
	src := []byte("const a = 1, b = 2")
	ext := resolve.Extent{Start: 0, End: uint(len(src))}
	got := narrowMultiDeclarator(src, ext)
	if got.Start != 0 || got.End != 11 {
		t.Errorf("narrowMultiDeclarator got range [%d, %d]; want [0, 11]", got.Start, got.End)
	}
}

// TestAttributeSymbols_ScalesLinearlyInDeclarations guards the shape of the
// containment work, not an absolute duration: a per-region sibling rescan
// is quadratic in declaration count, so region nesting is resolved once
// (buildRegionTree). The bound is a ratio, taking the minimum of several
// runs, so a loaded machine inflating both measurements cancels out.
func TestAttributeSymbols_ScalesLinearlyInDeclarations(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-run scaling measurement (~4 s under -race); the full lane runs it")
	}
	t.Parallel()
	lang, ok := resolve.ForExtension(".go")
	if !ok {
		t.Fatal("resolve: no adapter registered for .go")
	}

	generated := func(n int) (oldSrc, newSrc []byte) {
		var oldBuf, newBuf strings.Builder
		oldBuf.WriteString("package p\n\n")
		newBuf.WriteString("package p\n\n")
		for i := range n {
			fmt.Fprintf(&oldBuf, "func F%d() int { return %d }\n\n", i, i)
			fmt.Fprintf(&newBuf, "func F%d() int { return %d }\n\n", i, i+1)
		}
		return []byte(oldBuf.String()), []byte(newBuf.String())
	}
	best := func(n int) time.Duration {
		oldSrc, newSrc := generated(n)
		shortest := time.Duration(math.MaxInt64)
		for range 3 {
			start := time.Now()
			if _, err := attributeSymbols(lang, oldSrc, newSrc, n, n); err != nil {
				t.Fatalf("attributeSymbols(%d declarations): %v", n, err)
			}
			shortest = min(shortest, time.Since(start))
		}
		return shortest
	}

	// A 4000-declaration baseline keeps fixed costs and GC noise on a busy CI
	// runner (-race, coverage, other packages in parallel) from swinging the
	// ratio; linear is about 4x, quadratic 16x.
	small := best(4000)
	large := best(16000)
	if ratio := float64(large) / float64(small); ratio > 10 {
		t.Errorf("4x the declarations took %.1fx the time (%s -> %s); want the per-region work to stay near linear", ratio, small, large)
	}
}

// TestAttributeSymbols_MarkdownSectionOwnParagraphSurvivesNestedSetext
// guards against a misattribution: a Markdown section containing a setext
// heading (which never opens its own nested section, lang_markdown.go's
// sectionDeclarations) must not vanish from the region set just because
// dropSpanningRegions sees it "span" the setext heading's own tiny
// declaration -- editing the section's own paragraph, untouched by the
// setext heading itself, must attribute to the enclosing section, not fall
// all the way to (unanchorable).
func TestAttributeSymbols_MarkdownSectionOwnParagraphSurvivesNestedSetext(t *testing.T) {
	t.Parallel()
	lang, ok := resolve.ForExtension(".md")
	if !ok {
		t.Fatal("resolve: no adapter registered for .md")
	}

	// Two "## Options" under one "# Usage": the second's own body is a
	// paragraph, then a setext heading, then another paragraph.
	oldSrc := []byte("# Usage\n\n## Options\n\nFirst options.\n\n## Options\n\n" +
		"Second options paragraph.\n\nSetext Title\n============\n\nBody after.\n")
	newSrc := []byte("# Usage\n\n## Options\n\nFirst options.\n\n## Options\n\n" +
		"Second options paragraph, edited.\n\nSetext Title\n============\n\nBody after.\n")

	rows, err := attributeSymbols(lang, oldSrc, newSrc, 1, 1)
	if err != nil {
		t.Fatal(err)
	}

	var found *Row
	for i := range rows {
		if rows[i].Symbol == "usage.options#2" {
			found = &rows[i]
		}
		if rows[i].Status == StatusUnanchorable {
			t.Errorf("editing the section's own paragraph must not fall back to (unanchorable): %+v", rows[i])
		}
	}
	if found == nil {
		t.Fatalf("want a row for usage.options#2, got %+v", rows)
	}
	if found.Added != "1" || found.Deleted != "1" {
		t.Errorf("usage.options#2 row = %+v; want Added=1 Deleted=1", found)
	}
}

// attributeSymbols opens both sides itself, for a test with nothing already
// parsed to hand in. Production always has a *resolve.File open already and
// calls attributeSymbolsOpen directly.
func attributeSymbols(lang resolve.Language, oldSrc, newSrc []byte, totalAdded, totalDeleted int) ([]Row, error) {
	oldFile, err := resolve.Open(lang, oldSrc)
	if err != nil {
		return nil, err
	}
	defer oldFile.Close()
	newFile, err := resolve.Open(lang, newSrc)
	if err != nil {
		return nil, err
	}
	defer newFile.Close()
	rows, _, err := attributeSymbolsOpen(lang, oldSrc, newSrc, oldFile, newFile, totalAdded, totalDeleted, "", true)
	return rows, err
}

// A pseudo-region (@header) carries no separator line: `commit --dry-run n.go:@header`
// reports only its own lines, and every diff row must agree with it.
func TestAttributeSymbols_HeaderCarriesNoSeparator(t *testing.T) {
	t.Parallel()
	lang, _ := resolve.ForExtension(".go")
	rows, err := attributeSymbols(lang, nil, []byte("package n\n\nfunc C() {}\n"), 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Symbol == "@header" && (r.Added != "1" || r.Deleted != "0") {
			t.Errorf("@header row = %+v; want +1/-0", r)
		}
	}
}
