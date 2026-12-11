package resolve

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// The tests in this file are serial on purpose: runtime.NumCgoCall counts the
// whole process, and a parallel test only starts once every serial one is done.

const (
	cgoFuncs = 50
	cgoStmts = 200
)

func cgoCalls(f func()) int64 {
	before := runtime.NumCgoCall()
	f()
	return runtime.NumCgoCall() - before
}

// goFuncs is a Go file of documented functions whose bodies hold nearly every
// node, so a walk of the whole tree costs far more than a walk of its
// declarations.
func goFuncs() []byte {
	var b strings.Builder
	b.WriteString("// Package p is a fixture.\npackage p\n\nimport \"fmt\"\n")
	for i := range cgoFuncs {
		fmt.Fprintf(&b, "\n// F%d prints.\nfunc F%d() {\n", i, i)
		for j := range cgoStmts {
			fmt.Fprintf(&b, "\tfmt.Println(%d, \"x\")\n", j)
		}
		b.WriteString("}\n")
	}
	return []byte(b.String())
}

// parseAndDeclare is what any reader of src pays before it asks for an extent.
func parseAndDeclare(t *testing.T, lang Language, src []byte) int64 {
	t.Helper()
	var calls int64
	// The second run is the measurement: the first also grows a fresh parser.
	for range 2 {
		calls = cgoCalls(func() {
			tree, err := parseSource(lang, src)
			if err != nil {
				t.Fatal(err)
			}
			defer tree.Close()
			if got := len(lang.Declarations(src, tree.RootNode())); got != cgoFuncs {
				t.Fatalf("got %d declarations, want %d", got, cgoFuncs)
			}
		})
	}
	return calls
}

func TestParse_AllocatesWithoutGoTrampolines(t *testing.T) {
	lang, src := goLang(t), goFuncs()
	var calls int64
	// The second run is the measurement: the first also grows a fresh parser.
	for range 2 {
		calls = cgoCalls(func() {
			tree, err := parseSource(lang, src)
			if err != nil {
				t.Fatal(err)
			}
			tree.Close()
		})
	}
	t.Logf("%d cgo calls", calls)
	if calls > 100 {
		t.Fatalf("a parse made %d cgo calls, want a handful: tree-sitter's allocator is calling back into Go", calls)
	}
}

func TestOpen_SiblingIndexCostFollowsDeclarations(t *testing.T) {
	lang, src := goLang(t), goFuncs()
	base := parseAndDeclare(t, lang, src)
	calls := cgoCalls(func() {
		f, err := Open(lang, src)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	})
	t.Logf("%d cgo calls", calls)
	if limit := base + 100*cgoFuncs; calls > limit {
		t.Fatalf("Open made %d cgo calls for %d declarations over %d statements, want at most %d: the index is walking function bodies", calls, cgoFuncs, cgoFuncs*cgoStmts, limit)
	}
}

func TestResolve_PseudoAnchorsReuseSiblingIndex(t *testing.T) {
	lang, src := goLang(t), goFuncs()
	f, err := Open(lang, src)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	calls := cgoCalls(func() {
		for _, anchor := range []string{"@header", "@toplevel"} {
			if _, err := f.Resolve(anchor); err != nil {
				t.Fatalf("%s: %v", anchor, err)
			}
		}
	})
	t.Logf("%d cgo calls", calls)
	if limit := int64(cgoFuncs * cgoStmts); calls > limit {
		t.Fatalf("@header and @toplevel made %d cgo calls on an open file, want at most %d: they are walking the tree again", calls, limit)
	}
}

func TestDeclExtentsWhere_RejectAllStopsAtDeclarations(t *testing.T) {
	lang, src := goLang(t), goFuncs()
	base := parseAndDeclare(t, lang, src)
	calls := cgoCalls(func() {
		got, err := DeclExtentsWhere(lang, src, func(Declared) bool { return false })
		if err != nil || len(got) != 0 {
			t.Fatalf("got %d declarations, err %v", len(got), err)
		}
	})
	t.Logf("%d cgo calls", calls)
	// One call per declaration reads its kind for keep.
	if limit := base + 2*cgoFuncs; calls > limit {
		t.Fatalf("rejecting every declaration made %d cgo calls, want at most %d (parse and declarations: %d)", calls, limit, base)
	}
}
