package resolve

import (
	"bytes"
	"cmp"
	"slices"

	ts "github.com/tree-sitter/go-tree-sitter"
)

type siblingPair struct {
	prev *ts.Node
	next *ts.Node
}

type siblingIndex map[uintptr]siblingPair

// declSpan is a node some declaration is looked up by: its Node or its Lead.
type declSpan struct {
	start, end uint
	id         uintptr
}

// indexSiblings records the named siblings of every node an extent is asked
// about: root's children, and the level each declaration sits on. It descends
// only into a node that holds a declaration, so a function body, which is
// most of a file's nodes, is never walked.
func indexSiblings(root *ts.Node, decls []Declaration) siblingIndex {
	spans := make([]declSpan, 0, len(decls))
	for _, d := range decls {
		for _, n := range []*ts.Node{d.Node, d.Lead} {
			if n != nil {
				spans = append(spans, declSpan{start: n.StartByte(), end: n.EndByte(), id: n.Id()})
			}
		}
	}
	slices.SortFunc(spans, func(a, b declSpan) int { return cmp.Compare(a.start, b.start) })
	holdsDecl := func(n *ts.Node) bool {
		start, end, id := n.StartByte(), n.EndByte(), n.Id()
		i, _ := slices.BinarySearchFunc(spans, start, func(s declSpan, at uint) int { return cmp.Compare(s.start, at) })
		for ; i < len(spans) && spans[i].start < end; i++ {
			if spans[i].end <= end && spans[i].id != id {
				return true
			}
		}
		return false
	}

	index := make(siblingIndex)
	cursor := root.Walk()
	defer cursor.Close()
	var previous []*ts.Node
	depth := 0
	for {
		node := cursor.Node()
		if len(previous) <= depth {
			previous = append(previous, make([]*ts.Node, depth-len(previous)+1)...)
		}
		if node.IsNamed() {
			pair := siblingPair{prev: previous[depth]}
			if pair.prev != nil {
				prevPair := index[pair.prev.Id()]
				prevPair.next = node
				index[pair.prev.Id()] = prevPair
			}
			index[node.Id()] = pair
			previous[depth] = node
		}
		if (depth == 0 || holdsDecl(node)) && cursor.GotoFirstChild() {
			previous = previous[:depth+1]
			depth++
			continue
		}
		for !cursor.GotoNextSibling() {
			if !cursor.GotoParent() {
				return index
			}
			depth--
		}
		previous = previous[:depth+1]
	}
}

// docStart walks backward through named siblings, attaching comments until
// the gap between a comment and the current start contains more than one newline.
// The blank-line rule: a comment block directly
// above a symbol with no intervening blank line belongs to it; a blank line
// breaks the association (docs/ANCHORS.md).
func docStart(lang Language, src []byte, node *ts.Node, siblings siblingIndex) uint {
	attaches := func(string) bool { return false }
	if a, ok := lang.(prefixAttacher); ok {
		attaches = a.attachesPrefix
	}
	binds := func(*ts.Node) bool { return true }
	if b, ok := lang.(commentBinder); ok {
		binds = func(c *ts.Node) bool { return b.commentBindsToNext(src, c) }
	}

	start := node.StartByte()
	prev := siblings[node.Id()].prev
	for prev != nil {
		switch {
		case attaches(prev.Kind()):
			// No blank-line rule: an attribute binds to its item as a
			// matter of syntax, not layout, so a blank line between them
			// does not break the association the way it does for a
			// comment.
		case lang.IsComment(prev.Kind()):
			if !binds(prev) {
				return start
			}
			// A shebang is @header, not a doc comment of the first
			// declaration. Attaching it here emptied @header (headerExtent
			// stops at toplevel start) and made a commit of that symbol
			// drop the shebang from the blob.
			if prev.StartByte() == 0 && len(src) >= 2 && src[0] == '#' && src[1] == '!' {
				return start
			}
			// A trailing comment on the previous code line documents that
			// line, not the symbol below.
			ls := prev.StartByte()
			for ls > 0 && src[ls-1] != '\n' {
				ls--
			}
			if len(bytes.TrimSpace(src[ls:prev.StartByte()])) > 0 {
				return start
			}
			// A line comment node may end after its own newline (Rust's does),
			// which would hide the blank line from the count below.
			end := prev.EndByte()
			for end > prev.StartByte() && (src[end-1] == '\n' || src[end-1] == '\r') {
				end--
			}
			gap := src[end:start]
			if bytes.Count(gap, []byte{'\n'}) > 1 {
				return start
			}
		default:
			return start
		}
		start = prev.StartByte()
		prev = siblings[prev.Id()].prev
	}
	return start
}

// commentBinder is an optional refinement of Language for a grammar with a
// comment form that documents the enclosing scope rather than the item below
// it. lang_rust.go is the only implementer: "//!" and "/*!" describe the
// module or file they open, so rust-analyzer starts the first item after
// one at the item itself, and folding the comment into that item's extent
// made deleting the item delete the file's own documentation.
type commentBinder interface {
	commentBindsToNext(src []byte, comment *ts.Node) bool
}

// fullExtentCrossChecker is an optional refinement of Language for a server
// whose documentSymbol range covers the declaration together with its own
// doc comment and attributes, rather than the declaration alone.
// declOnlyExtent exists because gopls and most others exclude a doc comment;
// rust-analyzer includes it, so comparing Rust against the declaration-only
// extent reported a disagreement on every documented item -- measured, 64 of
// 183 symbols across three real files, every one differing only in where it
// started.
type fullExtentCrossChecker interface {
	crossCheckUsesFullExtent() bool
}

// prefixAttacher is an optional refinement of Language for a grammar whose
// declaration is preceded by sibling nodes that belong to it without being
// comments. lang_rust.go is the only implementer: Rust's outer attributes
// ("#[test]", "#[derive(Debug)]") are siblings of the item they annotate,
// not children of it and not a wrapper around it the way Python's
// decorated_definition wraps its decorators.
//
// Without this the extent starts after the attribute, so deleting an item
// left its attribute orphaned -- measured, deleting one #[test] function
// from a mod committed a file with two consecutive #[test] lines above the
// surviving one, which does not compile.
type prefixAttacher interface {
	attachesPrefix(kind string) bool
}

// fullExtent is [docStart, extentEnd) — the symbol together with any leading
// comments attributed to it.
func fullExtent(lang Language, src []byte, node *ts.Node, siblings siblingIndex) Extent {
	return Extent{Start: docStart(lang, src, node, siblings), End: sameLineComment(lang, src, node, extentEnd(lang, src, node), siblings)}
}

// sameLineComment grows end over a comment that follows the node on its last line, so a diff
// that assigns that line to the symbol and a commit of the symbol take the same bytes.
func sameLineComment(lang Language, src []byte, node *ts.Node, end uint, siblings siblingIndex) uint {
	if _, ok := lang.(trailingCommentTrimmer); ok {
		return end
	}
	next := siblings[node.Id()].next
	if next == nil || !lang.IsComment(next.Kind()) || next.StartByte() < end || bytes.IndexByte(src[end:next.StartByte()], '\n') >= 0 {
		return end
	}
	ce := next.EndByte()
	for ce > next.StartByte() && (src[ce-1] == '\n' || src[ce-1] == '\r') {
		ce--
	}
	return ce
}

// trailingCommentTrimmer is an optional refinement of Language for a grammar
// whose external scanner grafts a comment onto the wrong node's trailing
// edge. lang_yaml.go and lang_toml.go implement it: a comment before a shallower
// sibling becomes the trailing child of whatever block was still open when
// the scanner consumed it, regardless of its written column, because the
// scanner decides whether to dedent from the next real line -- which it has
// not looked ahead to when it emits the comment token.
//
// extentEnd consults this when a Language implements it, falling back to
// node.EndByte() otherwise.
type trailingCommentTrimmer interface {
	trimTrailingComment(src []byte, node *ts.Node) uint
}

func extentEnd(lang Language, src []byte, node *ts.Node) uint {
	if t, ok := lang.(trailingCommentTrimmer); ok {
		return t.trimTrailingComment(src, node)
	}
	if e, ok := lang.(separatorExtender); ok {
		return e.extendThroughSeparator(src, node)
	}
	return node.EndByte()
}

// separatorExtender is an optional refinement of Language for a grammar
// that ends a list member before its own separator. lang_rust.go is the only
// implementer: a struct field's and an enum variant's node stops at
// "pub name: String", leaving the "," a sibling token of the list rather
// than part of the member.
//
// Deleting such a member is what makes that a defect rather than a detail --
// measured, removing one field from a struct committed a file with a bare
// "," on its own line, which does not compile. Excising the separator along
// with the member is what git's own diff of the same edit does.
//
// Mutually exclusive with trailingCommentTrimmer above, which no grammar
// needs both of: one shrinks an over-wide extent, this one grows an
// under-wide one.
type separatorExtender interface {
	extendThroughSeparator(src []byte, node *ts.Node) uint
}

// extentThroughComma returns the end of the comma that follows end after any
// spaces or tabs, or end itself when something else (a newline included) comes
// first.
func extentThroughComma(src []byte, end uint) uint {
	for i := end; i < uint(len(src)); i++ {
		switch src[i] {
		case ' ', '\t':
		case ',':
			return i + 1
		default:
			return end
		}
	}
	return end
}

// extentThroughSemicolon is the same scan for ';' — a TypeScript class field
// and an SQL statement stop before their terminator the way a list member
// stops before its comma.
func extentThroughSemicolon(src []byte, end uint) uint {
	for i := end; i < uint(len(src)); i++ {
		switch src[i] {
		case ' ', '\t':
		case ';':
			return i + 1
		default:
			return end
		}
	}
	return end
}

// declOnlyEndTrimmer is declOnlyExtent's optional refinement, separate from
// trailingCommentTrimmer because the two fix unrelated defects (YAML's
// scanner misattaching a comment vs. HTML's node absorbing a void element's
// trailing content) and neither should force the other's fix. lang_html.go
// and lang_yaml.go implement it.
//
// Unlike trailingCommentTrimmer, which extentEnd consults for the full
// staged extent, this affects only the declaration-only extent the LSP
// cross-check compares against -- the void-element absorption stays in what
// actually gets staged.
type declOnlyEndTrimmer interface {
	trimDeclOnlyEnd(src []byte, node *ts.Node) uint
}

// declOnlyExtent is the declaration node's own range, excluding any
// attributed doc comment. It exists solely for the later LSP cross-check:
// LSP symbol ranges exclude doc comments, so comparing unnormalized extents
// would hard-fail every documented symbol — ValidateToken is L5..L14 raw
// but L9..L14 via gopls.
func declOnlyExtent(lang Language, src []byte, d Declaration) Extent {
	node := d.Node
	end := node.EndByte()
	if t, ok := lang.(declOnlyEndTrimmer); ok {
		end = t.trimDeclOnlyEnd(src, node)
	}
	start := node.StartByte()
	if d.NameNode != nil {
		start = d.NameNode.StartByte()
	}
	return Extent{Start: start, End: end}
}
