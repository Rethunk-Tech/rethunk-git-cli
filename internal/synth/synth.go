// Package synth constructs the blob that would exist if only the named
// symbols had changed, and stages it -- the two things AGENTS.md assigns
// this package: "blob synthesis" and, via Stage, "staging". Everything
// else (hooks, pathspec matching, credential prompting) stays git's job,
// delegated through internal/gitx.
//
// The algorithm: read HEAD and worktree content, resolve each anchor's
// extent in both, and splice,
// insert, or excise accordingly. Multiple edits in one file apply in reverse
// byte-offset order so an earlier splice cannot invalidate a later
// offset (AGENTS.md's invariant table).
package synth

import (
	"bytes"
	"cmp"
	"slices"
)

// editKind is what one resolved target does to a file's HEAD content.
type editKind int

const (
	// editReplace substitutes [start,end) in HEAD with text -- the
	// symbol exists in both HEAD and the worktree.
	editReplace editKind = iota
	// editInsert splices text in at start, with no existing extent to
	// replace -- the symbol is new in the worktree.
	editInsert
	// editDelete excises [start,end) with no replacement -- the symbol
	// existed in HEAD but is gone from the worktree.
	editDelete
)

// editOp is one resolved edit against a file's HEAD content. start/end
// are byte offsets into the ORIGINAL HEAD blob; applyEdits relies on that
// staying true across the whole batch, which is exactly what applying
// edits in descending start order guarantees (AGENTS.md).
type editOp struct {
	kind  editKind
	start uint
	end   uint
	text  []byte
	seq   int // worktree declaration order; meaningful for insertions only

	// wstart/wend are the anchor's own resolved extent in WORKTREE byte
	// space -- distinct from start/end, which are HEAD splice coordinates.
	// swallowedBy needs both: an insertion's start is a splice position
	// that can coincide with another op's HEAD boundary by pure adjacency
	// (a sibling replaced right next to one newly inserted), which is not
	// the same thing as that op's replacement text already containing the
	// insertion. Only wstart/wend answer that -- they are zero (unset,
	// meaningfully absent) for editDelete, which has no worktree extent to
	// carry.
	wstart uint
	wend   uint

	// member is true when an editInsert names a container member (a struct
	// field, interface method, or class/namespace method) rather than a
	// top-level declaration. Container members sit flush against their
	// siblings in idiomatic source -- no blank line between them -- so
	// spliceInsert must not pad one in, or the synthesized blob is
	// semantically right but never byte-identical to the worktree.
	// Zero value is false, so every
	// existing
	// top-level insertion keeps its blank-line padding unchanged.
	member bool

	// nl is the newline convention of the worktree file this op was
	// resolved against ("\n" or "\r\n"), so the structural minimum
	// separator widerGap falls back to matches the bytes around it rather
	// than writing an LF into a CRLF file. Nil means "\n".
	nl []byte

	// leadGap and trailGap are the blank-line run that already sits before
	// and after this anchor's own extent in the WORKTREE (classify.go's
	// leadingGap/trailingGap) -- the real separator a byte-identical splice
	// must reproduce when the file's own convention is wider than the
	// member/non-member minimum (Python's PEP 8 double blank line between
	// top-level defs, which a single hardcoded blank line would collapse).
	// widerGap takes whichever is longer, so these only ever grow a
	// separator past the minimum, never shrink it below. Left at the Go
	// zero value (nil, so shorter than any minimum) by addPreamble's own
	// ops, which already own their trailing separator via
	// resolve.ExtendThroughOwnedSeparator -- computing one here too would
	// double-count bytes that extent already claimed.
	leadGap  []byte
	trailGap []byte

	// moved marks an editInsert whose symbol HEAD has elsewhere in the file:
	// [vacStart,vacEnd) is the HEAD extent the move vacates.
	moved            bool
	vacStart, vacEnd uint
}

// withVacated adds, for every moved symbol, the deletion of the extent it left.
func withVacated(ops []editOp) []editOp {
	out := slices.Clip(ops)
	for _, op := range ops {
		if op.moved {
			out = append(out, editOp{kind: editDelete, start: op.vacStart, end: op.vacEnd})
		}
	}
	return out
}

// applyEdits synthesizes the final blob for one file: head with every op
// applied. Overlapping extents are coalesced first, then insertions that
// land at the identical byte offset (two brand new symbols with the same
// nearest-existing-sibling, most commonly "no sibling exists at all") are
// merged in worktree source order, so a single splice pass -- sorted
// strictly by descending start -- can apply the whole batch without one
// edit's offset invalidating another's.
func applyEdits(head []byte, ops []editOp) []byte {
	sorted := mergeInsertTies(coalesceOverlaps(withVacated(ops)))
	slices.SortStableFunc(sorted, func(a, b editOp) int { return cmp.Compare(b.start, a.start) })

	// The blob so far is pre followed by tail. Descending order means an op
	// only rewrites what follows its start, so that part moves to the front
	// of tail once and pre, a prefix of head, is never copied per op.
	pre := head
	tail := frontBuf{}
	for _, op := range sorted {
		if next, ok := spliceFront(pre, &tail, op); ok {
			pre = next
			continue
		}
		// The end-of-file rules read the whole blob; they apply to the last
		// symbols of a file only, so those splice the long way.
		out := tail.after(pre)
		switch op.kind {
		case editReplace:
			out = spliceReplace(out, op.start, op.end, op.text)
		case editDelete:
			out = spliceExcise(out, op.start, op.end)
		case editInsert:
			out = spliceInsert(out, op)
		}
		pre, tail = out, frontBuf{}
	}
	return tail.after(pre)
}

// frontBuf is a byte buffer that grows at its front.
type frontBuf struct {
	buf []byte
	pos int
}

func (f *frontBuf) bytes() []byte { return f.buf[f.pos:] }

func (f *frontBuf) prepend(b []byte) {
	if len(b) > f.pos {
		grown := make([]byte, 2*len(f.buf)+len(b))
		f.pos = len(grown) - copy(grown[len(grown)-len(f.bytes()):], f.bytes())
		f.buf = grown
	}
	f.pos -= len(b)
	copy(f.buf[f.pos:], b)
}

// keep drops everything ahead of the buffer's last n bytes.
func (f *frontBuf) keep(n int) { f.pos = len(f.buf) - n }

// after returns pre followed by the buffer, in a slice of its own.
func (f *frontBuf) after(pre []byte) []byte {
	out := make([]byte, 0, len(pre)+len(f.bytes()))
	return append(append(out, pre...), f.bytes()...)
}

// spliceFront applies op to the blob pre+tail by moving bytes to the front of
// tail, and returns the shortened pre. It is spliceReplace, spliceExcise and
// spliceInsert for every case that reads nothing but the bytes around the op:
// ok is false, with nothing changed, when the op reaches end-of-file or lies
// past pre, which an earlier end-of-file splice may have shortened.
func spliceFront(pre []byte, tail *frontBuf, op editOp) (next []byte, ok bool) {
	end := op.end
	if op.kind == editInsert {
		end = op.start
	}
	if op.start > end || end > uint(len(pre)) {
		return nil, false
	}
	// A CRLF split across the two halves would be trimmed as one break by
	// the whole-blob splice and as none here.
	if rest := tail.bytes(); len(rest) > 0 && rest[0] == '\n' && len(pre) > 0 && pre[len(pre)-1] == '\r' {
		return nil, false
	}
	if op.kind == editReplace {
		tail.prepend(pre[end:])
		tail.prepend(op.text)
		return pre[:op.start], true
	}

	// What follows the op, leading line breaks trimmed, is what both a
	// deletion and an insertion rejoin; none left means end-of-file.
	if rest := trimLeadingLineBreaks(pre[end:]); len(rest) > 0 {
		tail.prepend(rest)
	} else if rest := trimLeadingLineBreaks(tail.bytes()); len(rest) > 0 {
		tail.keep(len(rest))
	} else {
		return nil, false
	}
	if op.kind == editDelete {
		return pre[:op.start], true
	}

	before := trimTrailingLineBreaks(pre[:op.start])
	text := trimTrailingLineBreaks(trimLeadingLineBreaks(op.text))
	if len(before) > 0 || len(text) > 0 {
		tail.prepend(widerGap(op.member, op.trailGap, op.nl))
	}
	tail.prepend(text)
	if len(before) > 0 && len(text) > 0 {
		tail.prepend(widerGap(op.member, op.leadGap, op.nl))
	}
	return before, true
}

// coalesceOverlaps implements docs/ANCHORS.md's "overlapping or nested
// anchors in one file merge into a single contiguous extent before
// staging". Naming both `foo.go:@toplevel` and a symbol inside it yields
// two extents covering the same bytes, and the descending-offset splice
// pass assumes every op addresses HEAD's ORIGINAL offsets: applying the
// inner one first shifts the bytes the outer one's end still points at, so
// the second splice lands mid-token and writes a blob that does not parse.
//
// The widest extent wins because it is already the merged result -- an
// enclosing extent's replacement text is its own worktree content, which
// contains whatever the nested anchor resolved to, in its new form. Only
// extents that genuinely overlap are dropped; disjoint symbols in one file
// are the ordinary case and all survive.
//
// Extents come from tree-sitter nodes, which nest properly, so overlap here
// always means containment. Ranking by width and keeping the first
// therefore picks the container every time.
func coalesceOverlaps(ops []editOp) []editOp {
	ranked := append([]editOp(nil), ops...)
	slices.SortStableFunc(ranked, func(a, b editOp) int { return cmp.Compare(b.span(), a.span()) })

	kept := make([]editOp, 0, len(ranked))
	for _, op := range ranked {
		if !swallowedBy(kept, op) {
			kept = append(kept, op)
		}
	}
	return kept
}

// span is how many HEAD bytes an op addresses. An insertion addresses none
// -- it is a point, not a range -- so insertions sort last and never
// swallow anything.
func (o editOp) span() uint {
	if o.kind == editInsert {
		return 0
	}
	return o.end - o.start
}

// swallowedBy reports whether op is already covered by an op that survived
// ranking.
//
// A non-insertion op (editReplace or editDelete) is a genuine HEAD range, so
// two of those overlap exactly when the ordinary half-open interval test
// says so.
//
// An insertion is different: op.start is a splice POSITION into HEAD's
// bytes (AGENTS.md's descending-offset splice pass), computed as the
// nearest-existing-sibling's own HEAD boundary. That
// position can coincide exactly with another kept op's HEAD start or end by
// pure adjacency -- a sibling being replaced right next to a brand new
// symbol inserted immediately after it -- without that kept op's
// replacement text containing the insertion at all: a replaced sibling's
// text is only its own new body, never what comes after it. Only a genuine
// nesting says the kept op already carries this insertion's text: the
// insertion's own WORKTREE extent (wstart/wend) falling inside the kept
// op's own worktree extent, which is what its replacement text is actually
// drawn from. An editDelete has no worktree extent (wend stays 0), so the
// zero-value check alone is enough to say it never contains an insertion.
//
// Two insertions can also name the identical worktree extent rather than
// merely sit at the same splice position: a member of a container absent
// from HEAD widens to the whole container (escalateToContainer, classify.go),
// which resolves to the exact same Resolution a direct anchor on the
// container itself would -- same wstart, same wend, same text. That is one
// declaration named twice, not two declarations that happen to land
// together, so it must collapse to a single kept op rather than reach
// mergeInsertTies, which concatenates same-position insertions on the
// assumption that they are distinct.
func swallowedBy(kept []editOp, op editOp) bool {
	for _, k := range kept {
		if k.kind == editInsert {
			if op.kind == editInsert && op.wend > op.wstart &&
				op.wstart == k.wstart && op.wend == k.wend {
				return true
			}
			continue
		}
		if op.kind == editInsert {
			if k.kind == editReplace && op.wend > op.wstart &&
				op.wstart >= k.wstart && op.wend <= k.wend {
				return true
			}
			continue
		}
		if op.start < k.end && k.start < op.end {
			return true
		}
	}
	return false
}

// mergeInsertTies combines editInsert ops that share a start offset into
// one, concatenating their text in ascending worktree order (seq) joined
// by a blank line. Without this, two same-offset insertions applied in
// sequence would nest rather than concatenate -- the second application
// would land its text ahead of the first's, reversing worktree order.
func mergeInsertTies(ops []editOp) []editOp {
	var (
		merged []editOp
		groups = map[uint][]editOp{}
		order  []uint
	)
	for _, op := range ops {
		if op.kind != editInsert {
			merged = append(merged, op)
			continue
		}
		if _, seen := groups[op.start]; !seen {
			order = append(order, op.start)
		}
		groups[op.start] = append(groups[op.start], op)
	}
	for _, start := range order {
		group := groups[start]
		slices.SortStableFunc(group, func(a, b editOp) int { return cmp.Compare(a.seq, b.seq) })
		// Every op in one group was resolved against the same insertion
		// point in the same file, so they share one container context (or
		// lack of one) -- the first op's flag speaks for the whole group.
		member := group[0].member
		nl := group[0].nl
		text := group[0].text
		for _, g := range group[1:] {
			// The separator between two merged items is that LATER item's
			// own leading gap: the true worktree distance between the
			// previous item and this one, not a distance involving
			// whatever precedes the whole group.
			text = joinWithSeparator(text, g.text, widerGap(member, g.leadGap, nl))
		}
		merged = append(merged, editOp{
			kind:  editInsert,
			start: start,
			text:  text,
			// The merged op's own boundary gaps are the first item's real
			// leading gap and the last item's real trailing gap -- the
			// group's interior gaps were already consumed building text.
			leadGap:  group[0].leadGap,
			trailGap: group[len(group)-1].trailGap,
			member:   member,
			nl:       nl,
		})
	}
	return merged
}

// spliceReplace substitutes out[start:end] with text. No boundary padding
// is needed: the bytes on either side of [start,end) -- including
// whatever follows the last symbol in the file -- are untouched, so a
// replacement of the file's final symbol still ends on exactly whatever
// byte HEAD itself ended on (AGENTS.md: EOF newline inherited, never
// normalized).
//
// A deleted last symbol, applied earlier, takes the blank lines before it,
// and this extent may end inside them: the offsets clamp to what is left.
func spliceReplace(out []byte, start, end uint, text []byte) []byte {
	end = min(end, uint(len(out)))
	start = min(start, end)
	result := make([]byte, 0, uint(len(out))-(end-start)+uint(len(text)))
	result = append(result, out[:start]...)
	result = append(result, text...)
	result = append(result, out[end:]...)
	return result
}

// spliceExcise removes out[start:end] -- a deleted symbol's extent -- and
// collapses the blank-line gap it leaves. When the excised symbol was last
// in the file, collapsing naively would take HEAD's own trailing newline
// with the gap; the second branch restores it separately, so deletion
// never changes EOF newline-or-not.
func spliceExcise(out []byte, start, end uint) []byte {
	// Clamped for the reason spliceReplace gives.
	end = min(end, uint(len(out)))
	start = min(start, end)
	after := out[end:]
	trimmed := trimLeadingLineBreaks(after)
	if len(trimmed) != 0 {
		result := make([]byte, 0, start+uint(len(trimmed)))
		result = append(result, out[:start]...)
		result = append(result, trimmed...)
		return result
	}

	prefix := trimTrailingLineBreaks(out[:start])
	if len(prefix) == 0 {
		return prefix
	}
	if bytes.HasSuffix(out, []byte("\n")) {
		prefix = append(prefix, newlineOf(out)...)
	}
	return prefix
}

// spliceInsert splices op.text in at op.start, with no HEAD extent to
// replace. It normalizes the boundary on both sides of the insertion
// -- boundary padding normalizes newlines between spliced regions only --
// but never manufactures a trailing newline where none existed: when
// start lands at true end-of-file (out[start:] is empty), the result's own
// trailing newline mirrors out's, not a forced default.
func spliceInsert(out []byte, op editOp) []byte {
	// A deleted last symbol sharing this start has already taken the blank lines
	// before it (spliceExcise's end-of-file branch), which can leave start past
	// the end of out.
	start := min(op.start, uint(len(out)))
	before := out[:start]
	after := out[start:]

	mid := joinWithSeparator(before, op.text, widerGap(op.member, op.leadGap, op.nl))
	// Both empty and newlines-only mean end-of-file: nothing follows the
	// insertion but the file's own terminator. Appending after the last
	// symbol lands in the newlines-only case, since HEAD's trailing
	// newline sits between that symbol and EOF.
	if len(trimLeadingLineBreaks(after)) == 0 {
		mid = trimTrailingLineBreaks(mid)
		if bytes.HasSuffix(out, []byte("\n")) {
			nl := op.nl
			if len(nl) == 0 {
				nl = newlineOf(out)
			}
			mid = append(mid, nl...)
		}
		return mid
	}
	return joinWithSeparator(mid, after, widerGap(op.member, op.trailGap, op.nl))
}

// insertSeparatorLines is how many blank lines spliceInsert adds around
// op.text: the breaks it writes on each side, less the ones already at the
// insertion point and the one that ends the inserted text's own last line.
func insertSeparatorLines(head []byte, op editOp) int {
	start := min(op.start, uint(len(head)))
	before := trimTrailingLineBreaks(head[:start])
	after := trimLeadingLineBreaks(head[start:])
	had := bytes.Count(head[len(before):len(head)-len(after)], []byte{'\n'})
	written := 0
	if len(before) > 0 {
		written += bytes.Count(widerGap(op.member, op.leadGap, op.nl), []byte{'\n'})
	}
	switch {
	case len(after) > 0:
		written += bytes.Count(widerGap(op.member, op.trailGap, op.nl), []byte{'\n'})
	case bytes.HasSuffix(head, []byte("\n")):
		written++
	}
	return max(written-had-1, 0)
}

// newlineOf reports the line terminator src uses: "\r\n" when its first line
// break is a CRLF pair, "\n" otherwise (an empty source included).
func newlineOf(src []byte) []byte {
	if i := bytes.IndexByte(src, '\n'); i > 0 && src[i-1] == '\r' {
		return []byte("\r\n")
	}
	return []byte("\n")
}

// trimTrailingLineBreaks drops every line break at the end of b, CRLF pairs
// as one break: trimming only '\n' would leave the '\r' behind and splice
// stray carriage returns into a CRLF file.
func trimTrailingLineBreaks(b []byte) []byte {
	end := len(b)
	for end > 0 && b[end-1] == '\n' {
		end--
		if end > 0 && b[end-1] == '\r' {
			end--
		}
	}
	return b[:end]
}

// trimLeadingLineBreaks is trimTrailingLineBreaks' mirror.
func trimLeadingLineBreaks(b []byte) []byte {
	start := 0
	for start < len(b) {
		switch {
		case b[start] == '\r' && start+1 < len(b) && b[start+1] == '\n':
			start += 2
		case b[start] == '\n':
			start++
		default:
			return b[start:]
		}
	}
	return b[start:]
}

// widerGap picks the separator a splice should use: gap -- the real
// line-break run this anchor has on that side in the worktree -- verbatim
// when it was computed, so a symbol sitting flush against its neighbours
// stays flush. Otherwise the structural minimum (member selects which: a
// blank line between two top-level declarations, exactly one newline between
// two members of the same struct, interface, or class) built from nl, the
// file's own line terminator. gap is nil for an op that never computed one
// (addPreamble's, which already owns its trailing separator via
// resolve.ExtendThroughOwnedSeparator).
func widerGap(member bool, gap, nl []byte) []byte {
	if len(gap) > 0 {
		return gap
	}
	if len(nl) == 0 {
		nl = []byte("\n")
	}
	if member {
		return nl
	}
	return append(append([]byte(nil), nl...), nl...)
}

// joinWithSeparator concatenates a and b, trimming any line breaks a
// already trails or b already leads so repeated splices cannot accumulate
// extra blank lines, then rejoining with sep. An empty side contributes no
// separator -- joining onto nothing is not a boundary.
func joinWithSeparator(a, b, sep []byte) []byte {
	a = trimTrailingLineBreaks(a)
	b = trimLeadingLineBreaks(b)
	switch {
	case len(a) == 0:
		return append([]byte(nil), b...)
	case len(b) == 0:
		return append([]byte(nil), a...)
	default:
		out := make([]byte, 0, len(a)+len(sep)+len(b))
		out = append(out, a...)
		out = append(out, sep...)
		out = append(out, b...)
		return out
	}
}
