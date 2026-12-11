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
func goFuncs(funcs, stmts int) []byte {
	var b strings.Builder
	b.WriteString("// Package p is a fixture.\npackage p\n\nimport \"fmt\"\n")
	for i := range funcs {
		fmt.Fprintf(&b, "\n// F%d prints.\nfunc F%d() {\n", i, i)
		for j := range stmts {
			fmt.Fprintf(&b, "\tfmt.Println(%d, \"x\")\n", j)
		}
		b.WriteString("}\n")
	}
	return []byte(b.String())
}

// parseAndDeclare is what any reader of src pays before it asks for an extent.
func TestResolve_PseudoAnchorsReuseSiblingIndex(t *testing.T) {
	lang, src := goLang(t), goFuncs(cgoFuncs, cgoStmts)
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
