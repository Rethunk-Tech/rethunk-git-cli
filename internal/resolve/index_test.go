package resolve

import (
	"errors"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
)

// goTwoGetters is the ambiguity fixture: two methods named Get, each on its
// own receiver, so the bare name resolves to neither of them.
const goTwoGetters = `package sample

type A struct{}

func (a *A) Get() int { return 1 }

type B struct{}

func (b *B) Get() int { return 2 }
`

// TestProbe_AmbiguousMatchesResolve pins that an internal existence probe
// reports the same AnchorAmbiguous candidates Resolve does, without running
// did-you-mean on a miss.
func TestProbe_AmbiguousMatchesResolve(t *testing.T) {
	t.Parallel()
	lang := goLang(t)
	f, err := Open(lang, []byte(goTwoGetters))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	_, resolveErr := f.Resolve("Get")
	_, probeErr := f.Probe("Get")
	want, ok := AsAmbiguous(resolveErr)
	if !ok {
		t.Fatalf("Resolve(Get) error = %v; want ambiguous", resolveErr)
	}
	got, ok := AsAmbiguous(probeErr)
	if !ok {
		t.Fatalf("Probe(Get) error = %v; want ambiguous", probeErr)
	}
	if strings.Join(got.Candidates, ",") != strings.Join(want.Candidates, ",") {
		t.Errorf("Probe candidates = %q; want %q (same as Resolve)", got.Candidates, want.Candidates)
	}

	_, miss := f.Probe("noSuchSymbol")
	rerr, ok := AsResolveError(miss)
	if !ok {
		t.Fatalf("Probe(noSuchSymbol) error = %v; want *ResolveError", miss)
	}
	if rerr.Code != exitcode.AnchorUnresolvable {
		t.Errorf("Probe(noSuchSymbol) code = %v; want %v", rerr.Code, exitcode.AnchorUnresolvable)
	}
	if len(rerr.Candidates) != 0 {
		t.Errorf("Probe(noSuchSymbol) candidates = %q; want none", rerr.Candidates)
	}
}

// TestResolve_BareNameMatchingSeveralContainersIsAmbiguous pins the exit-4
// answer for a bare name that exists only inside containers. Reporting it as
// absent instead would send the caller looking for a spelling that does not
// exist, when the honest remedy is to qualify with one of the candidates.
func TestResolve_BareNameMatchingSeveralContainersIsAmbiguous(t *testing.T) {
	t.Parallel()

	lang := goLang(t)
	_, err := Resolve(lang, []byte(goTwoGetters), "Get")

	rerr, ok := AsResolveError(err)
	if !ok {
		t.Fatalf("Resolve(Get) error = %v; want *ResolveError", err)
	}
	if rerr.Code != exitcode.AnchorAmbiguous {
		t.Errorf("Resolve(Get) code = %v; want %v", rerr.Code, exitcode.AnchorAmbiguous)
	}
	if got, want := strings.Join(rerr.Candidates, ","), "A.Get,B.Get"; got != want {
		t.Errorf("Resolve(Get) candidates = %q; want %q", got, want)
	}
	if !strings.Contains(rerr.Error(), "qualify with one of: A.Get, B.Get") {
		t.Errorf("Resolve(Get) message = %q; want the qualification instruction", rerr.Error())
	}
	if _, ambiguous := AsAmbiguous(err); !ambiguous {
		t.Error("AsAmbiguous(exit-4 error) = false; want true")
	}

	// Each candidate the error names must itself resolve, or the suggested
	// remedy would be as unusable as the bare name was.
	for _, anchor := range rerr.Candidates {
		res, err := Resolve(lang, []byte(goTwoGetters), anchor)
		if err != nil {
			t.Errorf("Resolve(%q) (a suggested candidate) = %v; want success", anchor, err)
			continue
		}
		want := "func (" + strings.ToLower(anchor[:1]) + " *" + anchor[:1] + ") Get() int"
		if !strings.HasPrefix(string(srcAt([]byte(goTwoGetters), res.Extent)), want) {
			t.Errorf("Resolve(%q) extent = %q; want it to start at %q", anchor, srcAt([]byte(goTwoGetters), res.Extent), want)
		}
	}

	// A typo rather than a collision: suggest measures edit distance against
	// each symbol's bare name, so a misspelled name that exists only inside a
	// container still produces a candidate -- and the candidate it returns is
	// the container-qualified spelling, because the bare one would not
	// resolve.
	const boxSrc = "package sample\n\ntype Box struct {\n\tsizeX int\n}\n"
	_, err = Resolve(lang, []byte(boxSrc), "sizY")
	rerr, ok = AsResolveError(err)
	if !ok {
		t.Fatalf("Resolve(sizY) error = %v; want *ResolveError", err)
	}
	if rerr.Code != exitcode.AnchorUnresolvable {
		t.Errorf("Resolve(sizY) code = %v; want %v", rerr.Code, exitcode.AnchorUnresolvable)
	}
	if got, want := strings.Join(rerr.Candidates, ","), "Box.sizeX"; got != want {
		t.Errorf("Resolve(sizY) candidates = %q; want %q", got, want)
	}
	if !strings.Contains(rerr.Error(), "did you mean: Box.sizeX?") {
		t.Errorf("Resolve(sizY) message = %q; want the did-you-mean suffix", rerr.Error())
	}
	if _, err := Resolve(lang, []byte(boxSrc), "Box.sizeX"); err != nil {
		t.Errorf("Resolve(Box.sizeX) (the suggested candidate) = %v; want success", err)
	}

	// A truncated name suggests its extensions; an unrelated short name is not offered.
	const landSrc = "package sample\n\nfunc LandConflict() {}\n\nfunc LandSkipped() {}\n\nfunc Name() {}\n"
	_, err = Resolve(lang, []byte(landSrc), "Land")
	rerr, _ = AsResolveError(err)
	if rerr == nil || strings.Join(rerr.Candidates, ",") != "LandConflict,LandSkipped" {
		t.Errorf("Resolve(Land) = %v; want candidates LandConflict,LandSkipped only", err)
	}
	rerr.Path = "a.go"
	if !strings.HasPrefix(rerr.Error(), `resolve: "a.go:Land": unresolved`) {
		t.Errorf("Error() = %q; want it to name the file", rerr.Error())
	}
}

// TestResolve_RawHeadingTextResolvesOnlyForMarkdown pins the fallback's own
// gate: a heading's raw title resolves in a markdown file, and the identical
// anchor in a Go file stays unresolvable rather than being slugified into
// some unrelated declaration.
func TestResolve_RawHeadingTextResolvesOnlyForMarkdown(t *testing.T) {
	t.Parallel()

	const md = "Intro text.\n\n# Diff Scope\n\nBody.\n"
	markdown := mdLang(t)

	slug, err := Resolve(markdown, []byte(md), "diff-scope")
	if err != nil {
		t.Fatalf("Resolve(diff-scope) = %v; want the slug to resolve", err)
	}
	raw, err := Resolve(markdown, []byte(md), "Diff Scope")
	if err != nil {
		t.Fatalf("Resolve(Diff Scope) = %v; want a heading's raw text to resolve", err)
	}
	if raw.Extent != slug.Extent {
		t.Errorf("raw heading extent = %+v; want the slug's own %+v", raw.Extent, slug.Extent)
	}

	const goSrc = "package sample\n\nfunc install() {}\n"
	goLang := goLang(t)
	_, err = Resolve(goLang, []byte(goSrc), "Install")
	rerr, ok := AsResolveError(err)
	if !ok || rerr.Code != exitcode.AnchorUnresolvable {
		t.Fatalf("Resolve(Install) in Go = %v; want an unresolvable *ResolveError", err)
	}
	if _, ambiguous := AsAmbiguous(err); ambiguous {
		t.Error("AsAmbiguous(unresolvable error) = true; want false")
	}
}

// TestResolve_GoplsReceiverSpelling covers the input normalization: an
// anchor copied out of gopls's outline, "(*A).Get" or "(A).Get", names the
// same declaration rgit emits as "A.Get".
func TestResolve_GoplsReceiverSpelling(t *testing.T) {
	t.Parallel()

	lang := goLang(t)
	want, err := Resolve(lang, []byte(goTwoGetters), "A.Get")
	if err != nil {
		t.Fatalf("Resolve(A.Get) = %v", err)
	}
	for _, anchor := range []string{"(*A).Get", "(A).Get", "( A ).Get"} {
		got, err := Resolve(lang, []byte(goTwoGetters), anchor)
		if err != nil {
			t.Errorf("Resolve(%q) = %v; want the normalized A.Get", anchor, err)
			continue
		}
		if got.Extent != want.Extent {
			t.Errorf("Resolve(%q) extent = %+v; want A.Get's own %+v", anchor, got.Extent, want.Extent)
		}
	}

	// An unclosed receiver is not a gopls spelling; normalizing it must not
	// invent a name out of the dangling text.
	for _, anchor := range []string{"(A.Get", "()"} {
		if _, err := Resolve(lang, []byte(goTwoGetters), anchor); err == nil {
			t.Errorf("Resolve(%q) = nil error; want unresolvable", anchor)
		}
	}
}

// TestResolve_OrdinalsSelectOneOfRepeatedNames pins the positional form the
// resolver emits when a repeated bare name has no container to disambiguate
// it: the bare name stays ambiguous, and each emitted ordinal resolves to
// its own declaration.
func TestResolve_OrdinalsSelectOneOfRepeatedNames(t *testing.T) {
	t.Parallel()

	const src = "package sample\n\nfunc init() {}\n\nfunc init() {}\n"
	lang := goLang(t)

	order, err := DeclOrder(lang, []byte(src))
	if err != nil {
		t.Fatalf("DeclOrder: %v", err)
	}
	if got, want := strings.Join(order, ","), "init#1,init#2"; got != want {
		t.Fatalf("DeclOrder = %q; want %q", got, want)
	}

	first, err := Resolve(lang, []byte(src), "init#1")
	if err != nil {
		t.Fatalf("Resolve(init#1) = %v", err)
	}
	second, err := Resolve(lang, []byte(src), "init#2")
	if err != nil {
		t.Fatalf("Resolve(init#2) = %v", err)
	}
	if first.Extent.Start >= second.Extent.Start {
		t.Errorf("init#1 starts at %d, init#2 at %d; want them in source order", first.Extent.Start, second.Extent.Start)
	}

	_, err = Resolve(lang, []byte(src), "init")
	rerr, ok := AsResolveError(err)
	if !ok || rerr.Code != exitcode.AnchorAmbiguous {
		t.Fatalf("Resolve(init) = %v; want ambiguous", err)
	}
}

// TestResolve_PseudoAnchors covers the graceful "nothing to claim" answer in a file that has no
// such region -- degraded, not an error for @imports, but exit 3 for an
// anchor nothing names.
func TestResolve_PseudoAnchors(t *testing.T) {
	t.Parallel()

	lang := goLang(t)

	bare := []byte("package sample\n")
	for _, anchor := range []string{"@imports", "@toplevel"} {
		_, err := Resolve(lang, bare, anchor)
		rerr, ok := AsResolveError(err)
		if !ok || rerr.Code != exitcode.AnchorUnresolvable {
			t.Errorf("Resolve(%s) of a bare package clause = %v; want an unresolvable *ResolveError", anchor, err)
		}
	}

	// @header's run stops at @imports' own start rather than at the first
	// non-comment node: a comment directly above the import block still
	// belongs to the header, while the import statement itself never does.
	bounded := []byte("package sample\n\n// stdlib\nimport \"fmt\"\n\nfunc A() {}\n")
	header, err := Resolve(lang, bounded, "@header")
	if err != nil {
		t.Fatalf("Resolve(@header) = %v", err)
	}
	if got, want := string(srcAt(bounded, header.Extent)), "package sample\n\n// stdlib"; got != want {
		t.Errorf("Resolve(@header) = %q; want %q (bounded by @imports, comment included)", got, want)
	}
}

// TestResolve_MarkdownToplevelIsTheLede pins markdown's own @toplevel: the
// content before the first heading, not the span of declarations every other
// grammar means by it.
func TestResolve_MarkdownToplevelIsTheLede(t *testing.T) {
	t.Parallel()

	const src = "Intro text.\n\n# Install\n\nBody.\n"
	markdown := mdLang(t)

	res, err := Resolve(markdown, []byte(src), "@toplevel")
	if err != nil {
		t.Fatalf("Resolve(@toplevel) = %v", err)
	}
	if got, want := string(srcAt([]byte(src), res.Extent)), "Intro text.\n\n"; got != want {
		t.Errorf("Resolve(@toplevel) extent = %q; want the lede %q", got, want)
	}
}

// TestDeclExtents_AgreesWithResolve pins the exported table against the
// one-anchor call it is meant to be equivalent to: a caller reading extents
// off DeclExtents must get the bytes Resolve would have staged for the same
// anchor.
func TestDeclExtents_AgreesWithResolve(t *testing.T) {
	t.Parallel()

	lang := goLang(t)
	declared, err := DeclExtents(lang, []byte(goTwoGetters))
	if err != nil {
		t.Fatalf("DeclExtents: %v", err)
	}
	order, err := DeclOrder(lang, []byte(goTwoGetters))
	if err != nil {
		t.Fatalf("DeclOrder: %v", err)
	}
	if len(declared) != len(order) {
		t.Fatalf("DeclExtents has %d entries; DeclOrder has %d", len(declared), len(order))
	}
	for i, d := range declared {
		if d.Anchor != order[i] {
			t.Errorf("DeclExtents[%d].Anchor = %q; DeclOrder[%d] = %q", i, d.Anchor, i, order[i])
		}
		res, err := Resolve(lang, []byte(goTwoGetters), d.Anchor)
		if err != nil {
			t.Errorf("Resolve(%q) = %v", d.Anchor, err)
			continue
		}
		if res.Extent != d.Extent {
			t.Errorf("Resolve(%q).Extent = %+v; DeclExtents says %+v", d.Anchor, res.Extent, d.Extent)
		}
	}
}

// TestResolveError_Error pins the message shapes callers print verbatim: the
// cross-check mismatch names both sides, and every other code reads as one
// resolution failure with its optional suggestion list.
func TestResolveError_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  *ResolveError
		want string
	}{
		{
			name: "extent mismatch names both ranges",
			err:  &ResolveError{Code: exitcode.ExtentMismatch, Anchor: "A", TreeSitterRange: "L1..L3", LSPRange: "L2..L3"},
			want: `resolve: "A": language-server extent mismatch (tree-sitter L1..L3, language-server L2..L3)`,
		},
		{
			name: "unsupported language",
			err:  &ResolveError{Code: exitcode.UnsupportedLanguage, Anchor: "x.rb"},
			want: `resolve: "x.rb": unsupported language`,
		},
		{
			name: "unresolvable with no suggestions",
			err:  &ResolveError{Code: exitcode.AnchorUnresolvable, Anchor: "Nope"},
			want: `resolve: "Nope": unresolved`,
		},
		{
			name: "unresolvable with a suggestion",
			err:  &ResolveError{Code: exitcode.AnchorUnresolvable, Anchor: "sizY", Candidates: []string{"Box.sizeX"}},
			want: `resolve: "sizY": unresolved (did you mean: Box.sizeX?)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q; want %q", got, tt.want)
			}
		})
	}
}

// TestAsResolveError_ReachesWrappedErrors pins the reason this reads through
// errors.As: a caller one layer away from construction cannot assume the
// error travels unwrapped.
func TestAsResolveError_ReachesWrappedErrors(t *testing.T) {
	t.Parallel()

	inner := &ResolveError{Code: exitcode.AnchorAmbiguous, Anchor: "Get", Candidates: []string{"A.Get", "B.Get"}}
	err := wrapped{inner}
	if _, ok := AsResolveError(err); !ok {
		t.Error("AsResolveError(wrapped) = false; want true")
	}
	if _, ok := AsAmbiguous(err); !ok {
		t.Error("AsAmbiguous(wrapped) = false; want true")
	}
	if _, ok := AsResolveError(errors.New("plain")); ok {
		t.Error("AsResolveError(plain error) = true; want false")
	}
}

type wrapped struct{ err error }

func (w wrapped) Error() string { return "wrapped: " + w.err.Error() }
func (w wrapped) Unwrap() error { return w.err }

// goLang and mdLang are the adapter lookups these tests share; a missing
// registration is a wiring failure, not a resolution outcome. Both return the
// concrete adapter so callers keep the whole method set the interface elides.
func goLang(t *testing.T) *goLanguage {
	t.Helper()
	lang, ok := ForExtension(".go")
	g, isGo := lang.(*goLanguage)
	if !ok || !isGo {
		t.Fatalf("ForExtension(\".go\") = %T, %v; want the Go adapter", lang, ok)
	}
	return g
}

func mdLang(t *testing.T) *mdLanguage {
	t.Helper()
	lang, ok := ForExtension(".md")
	m, isMD := lang.(*mdLanguage)
	if !ok || !isMD {
		t.Fatalf("ForExtension(\".md\") = %T, %v; want the Markdown adapter", lang, ok)
	}
	return m
}

func srcAt(src []byte, ext Extent) []byte {
	if ext.End > uint(len(src)) || ext.Start > ext.End {
		return nil
	}
	return src[ext.Start:ext.End]
}

// TestDeclExtentsWhere_AcceptedMatchDeclExtentsAndRejectedCostNoExtent pins
// that the filtered table reports, for each declaration it keeps, the anchor
// and extent DeclExtents does, and that the filter sees no extent.
func TestDeclExtentsWhere_AcceptedMatchDeclExtentsAndRejectedCostNoExtent(t *testing.T) {
	t.Parallel()

	lang := goLang(t)
	all, err := DeclExtents(lang, []byte(goTwoGetters))
	if err != nil {
		t.Fatalf("DeclExtents: %v", err)
	}
	var seen int
	got, err := DeclExtentsWhere(lang, []byte(goTwoGetters), func(d Declared) bool {
		seen++
		if d.Extent != (Extent{}) {
			t.Errorf("keep saw extent %+v for %q; want none", d.Extent, d.Anchor)
		}
		return strings.Contains(d.Anchor, "Get")
	})
	if err != nil {
		t.Fatalf("DeclExtentsWhere: %v", err)
	}
	if seen != len(all) {
		t.Errorf("keep saw %d declarations; want %d", seen, len(all))
	}
	var want []Declared
	for _, d := range all {
		if strings.Contains(d.Anchor, "Get") {
			want = append(want, d)
		}
	}
	if len(got) == 0 || len(got) != len(want) {
		t.Fatalf("got %d kept declarations; want %d (>0)", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("kept[%d] = %+v; want %+v", i, got[i], want[i])
		}
	}
}
