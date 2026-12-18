package synth

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

// Planning lists a file's declarations once, not once per anchor: the cgo
// calls an extra anchor costs stay far below one pass over the file. Not
// parallel, since the counter is process-wide.
func TestPlanStage_DropsResolutionIndexesAfterPlan(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", "package p\n\nfunc A() int { return 1 }\n", "chore: fixture")
	gittest.Write(t, dir, "a.go", "package p\n\nfunc A() int { return 2 }\n")

	plan, err := PlanStage(t.Context(), repo, dir, []Target{AnchorTarget("a.go", "A")})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(plan.files), 1))
	fp := plan.files[0]
	qt.Assert(t, qt.IsNil(fp.headFile))
	qt.Assert(t, qt.IsNil(fp.workFile))
	qt.Assert(t, qt.IsNil(fp.declsByExtent))
	qt.Assert(t, qt.IsNil(fp.pendingCrossCheck))
	qt.Assert(t, qt.IsNil(fp.workOrder))
	qt.Assert(t, qt.Equals(len(fp.ops), 1))
}

func TestPlanStage_ExtraAnchorDoesNotRelistDeclarations(t *testing.T) {
	const decls = 2000
	var head, work strings.Builder
	head.WriteString("package p\n\n")
	work.WriteString("package p\n\n")
	for i := range decls {
		fmt.Fprintf(&head, "func F%d() int { return %d }\n\n", i, i)
		fmt.Fprintf(&work, "func F%d() int { return %d }\n\n", i, i+1)
	}
	dir, repo := gittest.RepoWithFile(t.Context(), t, "big.go", head.String(), "chore: initial")
	gittest.Write(t, dir, "big.go", work.String())

	cgoCalls := func(anchors int) int64 {
		targets := make([]Target, anchors)
		for i := range targets {
			targets[i] = AnchorTarget("big.go", fmt.Sprintf("F%d", i))
		}
		before := runtime.NumCgoCall()
		_, err := PlanStage(t.Context(), repo, dir, targets)
		qt.Assert(t, qt.IsNil(err))
		return runtime.NumCgoCall() - before
	}
	perAnchor := (cgoCalls(41) - cgoCalls(1)) / 40
	if perAnchor >= decls {
		t.Errorf("an extra anchor cost %d cgo calls in a %d-declaration file; want well under one pass", perAnchor, decls)
	}
}

// TestClassify_DefersCrossCheckToOneBatchPerFile guards the batching
// contract: classify never dials a live language server itself -- it only
// queues each worktree resolution onto fp.pendingCrossCheck
// (deferCrossCheck) -- so a commit naming N symbols in one file pays a
// single documentSymbol round trip per file.
// Two anchors in the same file
// must land in the identical, shared queue, in resolution order, ready for
// crossCheckPending to drain in a single CrossCheckExtents call. No live or
// mock server is needed to prove this: the batching is decided entirely by
// what classify queues, before any dial ever happens.
func TestClassify_DefersCrossCheckToOneBatchPerFile(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", "package p\n\nfunc A() int { return 1 }\n\nfunc B() int { return 2 }\n", "chore: fixture")
	gittest.Write(t, dir, "a.go", "package p\n\nfunc A() int { return 11 }\n\nfunc B() int { return 22 }\n")

	fp, err := openFilePlan(t.Context(), repo, dir, "a.go")
	qt.Assert(t, qt.IsNil(err))
	defer fp.close()

	qt.Assert(t, qt.HasLen(fp.pendingCrossCheck, 0))

	_, _, err = fp.classify("A")
	qt.Assert(t, qt.IsNil(err))
	_, _, err = fp.classify("B")
	qt.Assert(t, qt.IsNil(err))

	qt.Assert(t, qt.HasLen(fp.pendingCrossCheck, 2))
	var anchors []string
	for _, res := range fp.pendingCrossCheck {
		anchors = append(anchors, res.Anchor)
	}
	qt.Assert(t, qt.DeepEquals(anchors, []string{"A", "B"}))
}

// TestEscalateToContainer_AmbiguousContainerPropagates pins
// escalateToContainer's handling of a new member's own container
// resolution: exitcode.AnchorAmbiguous must propagate rather than being
// treated like every other *resolve.ResolveError, so a member whose
// container name collides -- two duplicate TOML "[[servers]]" headers is
// the measured shape -- surfaces the exit-4 ambiguity a direct "servers"
// anchor resolve already gives, instead of proceeding to an ordinary
// top-level insertion.
func TestEscalateToContainer_AmbiguousContainerPropagates(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	head := "[[servers]]\nhost = \"a\"\n\n[[servers]]\nhost = \"b\"\n"
	gittest.Write(t, dir, "conf.toml", head)
	gittest.Commit(t.Context(), t, dir, "chore: initial conf.toml")

	// "port" is added only under the first table, so "servers.port" itself
	// resolves uniquely -- it is escalateToContainer's own probe of the
	// container name "servers" that is ambiguous, matching both duplicate
	// headers.
	work := "[[servers]]\nhost = \"a\"\nport = 1\n\n[[servers]]\nhost = \"b\"\n"
	gittest.Write(t, dir, "conf.toml", work)

	err := stageTargets(t.Context(), repo, dir, []Target{AnchorTarget("conf.toml", "servers.port")})

	var rerr *resolve.ResolveError
	qt.Assert(t, qt.ErrorAs(err, &rerr))
	qt.Assert(t, qt.Equals(rerr.Code, exitcode.AnchorAmbiguous))
	qt.Assert(t, qt.Equals(rerr.Anchor, "servers"))
}

// TestEscalateToContainer_HTMLNestedInsertIgnoresTagCoincidence pins the
// HTML half of the same fix. lang_html.go sets Declaration.Container to the
// element's OWN tag name (used only to build its "tag#id" qualified anchor),
// not to any real enclosing ancestor, so escalateToContainer's generic
// "resolve Container as a container name" logic can match a completely
// unrelated, coincidentally-tag-named id elsewhere in the document.
//
// Here the brand new "<em id=\"tagline\">" sits inside a brand new outer
// wrapper "<div id=\"em\">" -- chosen so the wrapper's own id text ("em")
// collides with the member's tag name. Container escalation is skipped for
// HTML outright, so only "em#tagline" itself is spliced in, at its
// ordinary nearest-sibling position after section#content.
func TestEscalateToContainer_HTMLNestedInsertIgnoresTagCoincidence(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	head := "<div id=\"app\">\n  <section id=\"content\">v1</section>\n</div>\n"
	gittest.Write(t, dir, "index.html", head)
	gittest.Commit(t.Context(), t, dir, "chore: initial index.html")

	work := "<div id=\"em\">\n<div id=\"app\">\n  <section id=\"content\">v1</section>\n  <em id=\"tagline\">Hi</em>\n</div>\n</div>\n"
	gittest.Write(t, dir, "index.html", work)

	err := stageTargets(t.Context(), repo, dir, []Target{AnchorTarget("index.html", "em#tagline")})
	qt.Assert(t, qt.IsNil(err))

	want := "<div id=\"app\">\n  <section id=\"content\">v1</section>\n  <em id=\"tagline\">Hi</em>\n</div>\n"
	qt.Assert(t, qt.Equals(gittest.StagedBlob(t, repo, "index.html"), want))
	qt.Assert(t, qt.Equals(strings.Count(want, "<div id=\"app\">"), 1))
}

// TestPlanStage_StagesNewSiblingsTheAnchorReferences pins the closure an
// anchored symbol needs to be committable on its own: a symbol whose new
// text names sibling declarations that HEAD does not have yet must bring
// those declarations with it, or HEAD lands referencing types that do not
// exist there.
//
// The unrelated pre-existing sibling edit ("seconds") is the control: it is
// exactly what the anchor exists to exclude, so widening must not sweep it in.
func TestPlanStage_StagesNewSiblingsTheAnchorReferences(t *testing.T) {
	t.Parallel()
	head := "export type VideoPromptOverride = string;\n\nexport interface Clip {\n  id: string;\n}\n"
	dir, repo := gittest.RepoWithFile(t.Context(), t, "types.ts", head, "chore: initial types.ts")

	work := "export interface SvdVideoPrompt {\n  image: string;\n}\n\n" +
		"export interface TextToVideoPrompt {\n  text: string;\n}\n\n" +
		"export type VideoPromptOverride = SvdVideoPrompt | TextToVideoPrompt;\n\n" +
		"export interface Clip {\n  id: string;\n  seconds: number;\n}\n"
	gittest.Write(t, dir, "types.ts", work)

	err := stageTargets(t.Context(), repo, dir, []Target{AnchorTarget("types.ts", "VideoPromptOverride")})
	qt.Assert(t, qt.IsNil(err))

	staged := gittest.StagedBlob(t, repo, "types.ts")
	qt.Assert(t, qt.IsTrue(strings.Contains(staged, "export interface SvdVideoPrompt")))
	qt.Assert(t, qt.IsTrue(strings.Contains(staged, "export interface TextToVideoPrompt")))
	qt.Assert(t, qt.IsTrue(strings.Contains(staged, "export type VideoPromptOverride = SvdVideoPrompt | TextToVideoPrompt;")))
	qt.Assert(t, qt.IsFalse(strings.Contains(staged, "seconds")))
}

// TestPlanStage_StagesTransitiveNewSiblings pins A→B→C: naming A must
// stage B and C, or HEAD references C with C nowhere in the tree.
func TestPlanStage_StagesTransitiveNewSiblings(t *testing.T) {
	t.Parallel()
	head := "package a\n\nfunc A() int { return 1 }\n"
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", head, "chore: initial a.go")

	work := "package a\n\nfunc A() int { return B() }\n\nfunc B() int { return C() }\n\nfunc C() int { return 3 }\n"
	gittest.Write(t, dir, "a.go", work)

	err := stageTargets(t.Context(), repo, dir, []Target{AnchorTarget("a.go", "A")})
	qt.Assert(t, qt.IsNil(err))

	staged := gittest.StagedBlob(t, repo, "a.go")
	qt.Assert(t, qt.IsTrue(strings.Contains(staged, "func B() int { return C() }")))
	qt.Assert(t, qt.IsTrue(strings.Contains(staged, "func C() int { return 3 }")))
}

// TestStage_RustFieldSitsFlush pins Rust's MembersSitFlush: a new struct
// field staged into a struct HEAD already has lands directly under its
// sibling, with no blank line invented between them.
func TestStage_RustFieldSitsFlush(t *testing.T) {
	t.Parallel()
	head := "pub struct Config {\n    pub name: String,\n}\n"
	dir, repo := gittest.RepoWithFile(t.Context(), t, "lib.rs", head, "chore: initial lib.rs")

	work := "pub struct Config {\n    pub name: String,\n    pub size: usize,\n}\n"
	gittest.Write(t, dir, "lib.rs", work)

	err := stageTargets(t.Context(), repo, dir, []Target{AnchorTarget("lib.rs", "Config::size")})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(gittest.StagedBlob(t, repo, "lib.rs"), work))
}

// TestStage_RustImplMemberSitsFlush pins that a new method staged into an impl block HEAD already
// has lands directly under its sibling, and that a method of an impl HEAD lacks brings the block.
func TestStage_RustImplMemberSitsFlush(t *testing.T) {
	t.Parallel()
	head := "pub struct Config;\n\nimpl Config {\n    pub fn new() -> Self {\n        Self\n    }\n}\n"
	dir, repo := gittest.RepoWithFile(t.Context(), t, "lib.rs", head, "chore: initial lib.rs")

	work := "pub struct Config;\n\nimpl Config {\n    pub fn new() -> Self {\n        Self\n    }\n    pub fn len(&self) -> usize {\n        0\n    }\n}\n"
	gittest.Write(t, dir, "lib.rs", work)

	err := stageTargets(t.Context(), repo, dir, []Target{AnchorTarget("lib.rs", "Config::len")})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(gittest.StagedBlob(t, repo, "lib.rs"), work))
}

// TestStage_RustMemberOfANewImplBringsTheBlock pins the escalation itself:
// a method of an impl block HEAD lacks cannot be staged as a method, so the
// block comes with it -- and the caller is told which anchor it widened, so
// the widened blob is never reported as the anchor the caller named.
func TestStage_RustMemberOfANewImplBringsTheBlock(t *testing.T) {
	t.Parallel()
	head := "pub struct Config;\n"
	dir, repo := gittest.RepoWithFile(t.Context(), t, "lib.rs", head, "chore: initial lib.rs")

	work := "pub struct Config;\n\nimpl Config {\n    pub fn len(&self) -> usize {\n        0\n    }\n}\n"
	gittest.Write(t, dir, "lib.rs", work)

	plan, err := PlanStage(t.Context(), repo, dir, []Target{AnchorTarget("lib.rs", "Config::len")})
	qt.Assert(t, qt.IsNil(err))
	if len(plan.Escalated) != 1 || !strings.Contains(plan.Escalated[0], "Config") {
		t.Errorf("Escalated = %v; want the method widened to its container", plan.Escalated)
	}
	qt.Assert(t, qt.IsNil(plan.Apply(t.Context(), repo, dir)))
	qt.Assert(t, qt.Equals(gittest.StagedBlob(t, repo, "lib.rs"), work))
}

// TestClassify_MissingAnchorKeepsDidYouMean pins the both-sides-nil path:
// an unresolvable name is the ResolveError idx.suggest already built, not a
// fresh exit-3 with the candidates dropped.
func TestClassify_MissingAnchorKeepsDidYouMean(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "a.go", "package p\n\nfunc Known() {}\n", "chore: fixture")

	fp, err := openFilePlan(t.Context(), repo, dir, "a.go")
	qt.Assert(t, qt.IsNil(err))
	defer fp.close()

	_, _, err = fp.classify("Know")
	var rerr *resolve.ResolveError
	qt.Assert(t, qt.ErrorAs(err, &rerr))
	qt.Assert(t, qt.Equals(rerr.Code, exitcode.AnchorUnresolvable))
	qt.Assert(t, qt.Equals(rerr.Anchor, "Know"))
	qt.Assert(t, qt.IsTrue(strings.Contains(strings.Join(rerr.Candidates, ","), "Known")))

	// A deleted worktree file leaves HEAD's miss as the answer, candidates included.
	qt.Assert(t, qt.IsNil(os.Remove(filepath.Join(dir, "a.go"))))
	fp2, err := openFilePlan(t.Context(), repo, dir, "a.go")
	qt.Assert(t, qt.IsNil(err))
	defer fp2.close()
	_, _, err = fp2.classify("Know")
	qt.Assert(t, qt.ErrorAs(err, &rerr))
	qt.Assert(t, qt.IsTrue(strings.Contains(strings.Join(rerr.Candidates, ","), "Known")))
}

// TestContainerBodyEndPlacesFirstMemberAboveTheCloser pins where a first
// member is spliced: a brace/paren/bracket closer is the start of that
// closer's line, a Python-style (no delimiter) container keeps the extent
// end, and an empty or whitespace-only extent does not walk off the start.
func TestContainerBodyEndPlacesFirstMemberAboveTheCloser(t *testing.T) {
	t.Parallel()

	goStruct := "type Box struct {\n}\n"
	closeAt := strings.LastIndex(goStruct, "}")
	tests := []struct {
		name string
		src  string
		ext  resolve.Extent
		want uint
	}{
		{
			name: "empty extent",
			src:  "x",
			ext:  resolve.Extent{Start: 1, End: 1},
			want: 1,
		},
		{
			name: "whitespace-only extent",
			src:  "{\n  \n}",
			ext:  resolve.Extent{Start: 1, End: 5},
			want: 5,
		},
		{
			name: "Python class has no closer, so the member lands at the extent end",
			src:  "class C:\n    x = 1\n",
			ext:  resolve.Extent{Start: 0, End: uint(len("class C:\n    x = 1\n"))},
			want: uint(len("class C:\n    x = 1\n")),
		},
		{
			name: "Go struct closer is the start of the closing-brace line",
			src:  goStruct,
			ext:  resolve.Extent{Start: 0, End: uint(closeAt + 1)},
			want: uint(closeAt),
		},
		{
			name: "bracket closer is the start of the closing-bracket line",
			src:  "[\n]\n",
			ext:  resolve.Extent{Start: 0, End: 3},
			want: 2,
		},
		{
			name: "one-line empty Go struct takes the member before its closer",
			src:  "type S struct{}\n",
			ext:  resolve.Extent{Start: 0, End: 15},
			want: 14,
		},
		{
			name: "one-line empty TS class takes the member before its closer",
			src:  "export class A {}\n",
			ext:  resolve.Extent{Start: 0, End: 17},
			want: 16,
		},
		{
			name: "paren closer is the start of the closing-paren line",
			src:  "(\n)\n",
			ext:  resolve.Extent{Start: 0, End: 3},
			want: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := containerBodyEnd([]byte(tt.src), tt.ext)
			if got != tt.want {
				t.Errorf("containerBodyEnd(%q, %+v) = %d; want %d", tt.src, tt.ext, got, tt.want)
			}
		})
	}
}

// TestReferencesIdentifierMatchesAWholeNameOnly pins the textual-name filter
// referencedNewSiblings uses: a substring of a longer identifier is not a
// reference, and selectors/slugs/empty names are not identifiers at all.
func TestReferencesIdentifierMatchesAWholeNameOnly(t *testing.T) {
	t.Parallel()

	if referencesIdentifier([]byte("FooBar"), "Foo") {
		t.Error("Foo inside FooBar counted as a reference")
	}
	if !referencesIdentifier([]byte("return Foo + 1"), "Foo") {
		t.Error("standalone Foo was not a reference")
	}
	if referencesIdentifier([]byte("bar"), "Foo") {
		t.Error("absent name counted as a reference")
	}
	if isIdentifier("") || isIdentifier("1ab") || isIdentifier("tag#id") {
		t.Error("empty, digit-leading, or selector names counted as identifiers")
	}
	if !isIdentifier("Foo_1") {
		t.Error("Foo_1 was not an identifier")
	}
}

// TestStageTargets_NewSymbolBetweenFlushLinesStaysFlush pins that a new
// symbol inserted with no blank lines around it is staged byte-identical to
// the worktree, rather than padded with top-level blank-line separators.
func TestStageTargets_NewSymbolBetweenFlushLinesStaysFlush(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "f.ts", "const a = 1\nconst b = 2\n// keep\nconst c = 3\n")
	gittest.Commit(t.Context(), t, dir, "chore: initial f.ts")

	work := "const a = 1\nconst b = 2\n// new one\nconst n = 3\n// keep\nconst c = 3\n"
	gittest.Write(t, dir, "f.ts", work)

	err := stageTargets(t.Context(), repo, dir, []Target{AnchorTarget("f.ts", "n")})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(gittest.StagedBlob(t, repo, "f.ts"), work))
}

// TestClassify_CSSIDSelectorIsNotAnOrdinal pins that `a#main` is a distinct
// anchor, not a third `a`: appending it must not move the ordinal of a#2.
func TestClassify_CSSIDSelectorIsNotAnOrdinal(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.RepoWithFile(t.Context(), t, "s.css", "a { color: red; }\n\na { color: blue; }\n", "chore: fixture")
	gittest.Write(t, dir, "s.css", "a { color: red; }\n\na { color: green; }\n\na#main { color: black; }\n")

	fp, err := openFilePlan(t.Context(), repo, dir, "s.css")
	qt.Assert(t, qt.IsNil(err))
	defer fp.close()

	_, _, err = fp.classify("a#2")
	qt.Assert(t, qt.IsNil(err))
}
