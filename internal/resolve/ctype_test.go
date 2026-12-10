package resolve

import (
	"strings"
	"testing"

	ts "github.com/tree-sitter/go-tree-sitter"
)

// The markdown scanner serializes 4 bytes per open block; tree-sitter aborts
// the process when that passes its 1024-byte buffer.
func TestOpen_DeepBlockquoteDoesNotAbort(t *testing.T) {
	t.Parallel()
	lang, ok := ForExtension(".md")
	if !ok {
		t.Fatal("no grammar for .md")
	}
	src := strings.Repeat("> ", 300) + "x\n"
	tree, err := parseSource(lang, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	// MAX_OPEN_BLOCKS in the vendored scanner: (1024 - 5) / sizeof(Block).
	const maxOpenBlocks = 254
	var depth func(n *ts.Node) uint
	depth = func(n *ts.Node) uint {
		var deepest uint
		for i := uint(0); i < n.ChildCount(); i++ {
			deepest = max(deepest, depth(n.Child(i)))
		}
		if n.Kind() == "block_quote" {
			deepest++
		}
		return deepest
	}
	if got := depth(tree.RootNode()); got == 0 || got > maxOpenBlocks {
		t.Errorf("block_quote depth = %d, want 1..%d", got, maxOpenBlocks)
	}
}

// The markdown, bash, and zsh external scanners hand the code point after a
// digit, '{', or '.' to C's isdigit, whose table lookup faults on a large one;
// a stray tag character in a README must not kill the process.
func TestOpen_LargeCodePointAfterDigitDoesNotCrash(t *testing.T) {
	t.Parallel()
	high := string(rune(0x10FFFF))
	for ext, src := range map[string]string{
		".md":  "# Title\n\n1" + high + "\n",
		".sh":  "#!/bin/sh\necho {" + high + " {1.." + high + "\nf() { :; }\n",
		".zsh": "echo {" + high + "\nf() { :; }\n",
	} {
		lang, ok := ForExtension(ext)
		if !ok {
			t.Fatalf("no grammar for %s", ext)
		}
		decls, err := DeclExtents(lang, []byte(src))
		if err != nil {
			t.Fatalf("%s: %v", ext, err)
		}
		if len(decls) == 0 {
			t.Errorf("%s: no declarations found in %q", ext, src)
		}
	}
}
