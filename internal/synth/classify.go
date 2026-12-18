package synth

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/diff"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsp"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

// resolveSides resolves anchor in the worktree and HEAD copies that exist.
func (fp *filePlan) resolveSides(anchor string) (workRes *resolve.Resolution, workErr error, headRes *resolve.Resolution, headErr error) {
	if fp.workExists {
		workRes, workErr = fp.workFile.Resolve(anchor)
	}
	if !fp.headExists {
		return workRes, workErr, nil, nil
	}
	// HEAD's miss is only reported when the worktree file is gone, so only
	// then does it need did-you-mean candidates.
	if fp.workExists {
		headRes, headErr = fp.headFile.Probe(anchor)
	} else {
		headRes, headErr = fp.headFile.Resolve(anchor)
	}
	return workRes, workErr, headRes, headErr
}

// classify resolves one anchor against a file's already-loaded HEAD and
// worktree content and reports what to do about it. It performs no
// mutating I/O and no LSP round trip of its own -- a symbol that needs
// verifying against a live language server is only queued onto
// fp.pendingCrossCheck here; crossCheckPending below is what actually
// dials, once per file rather than once per anchor, in one query instead of
// paying one documentSymbol round trip per anchor.
// Deferring the dial rather than dropping it keeps this a pure read:
// a failure surfaces once crossCheckPending runs, still before
// PlanStage returns a plan Apply could act on, so AGENTS.md's "resolve
// every target before staging any" still holds.
//
// unchanged reports whether the resolved extent is byte-identical between
// HEAD and the worktree -- docs/USAGE.md's "target has no uncommitted
// changes" warning, which the caller (not classify) turns into a message
// and folds into the exit-11 rule.
func (fp *filePlan) classify(anchor string) (op editOp, unchanged bool, err error) {
	workRes, workErr, headRes, headErr := fp.resolveSides(anchor)

	// A non-ResolveError means tree-sitter or the language adapter
	// itself failed (e.g. SetLanguage), not "anchor not found" -- that
	// is a hard failure, not grounds to guess this is a new symbol.
	if _, ok := resolve.AsResolveError(workErr); workErr != nil && !ok {
		return editOp{}, false, workErr
	}
	if _, ok := resolve.AsResolveError(headErr); headErr != nil && !ok {
		return editOp{}, false, headErr
	}
	if amb, ok := resolve.AsAmbiguous(workErr); ok {
		return editOp{}, false, amb
	}
	if amb, ok := resolve.AsAmbiguous(headErr); ok {
		return editOp{}, false, amb
	}

	// Only Go's multi-name specs: a CSS selector list or a TypeScript destructuring
	// legitimately shares one extent, and committing it whole is the documented answer.
	if fp.lang.Name() == "go" {
		for _, side := range []struct {
			f   *resolve.File
			res *resolve.Resolution
		}{{fp.workFile, workRes}, {fp.headFile, headRes}} {
			if names := fp.sharedExtentNames(side.f, side.res); len(names) > 0 {
				return editOp{}, false, &resolve.ResolveError{
					Code:   exitcode.AnchorAmbiguous,
					Anchor: anchor,
					Detail: "shares one declaration with " + strings.Join(names, ", ") + "; commit the whole file",
				}
			}
		}
	}

	switch {
	case workRes != nil && headRes != nil:
		if bare, _, ok := resolve.ParseOrdinal(anchor); ok && workRes.IsOrdinal() && sameNameCount(fp.headFile, bare) != sameNameCount(fp.workFile, bare) {
			return editOp{}, false, &resolve.ResolveError{
				Code:   exitcode.AnchorAmbiguous,
				Anchor: anchor,
				Detail: "the count of " + bare + " differs between HEAD and the worktree, so the ordinal moved; commit the whole file",
			}
		}
		fp.deferCrossCheck(workRes)
		return fp.classifyPresent(workRes, headRes)

	case workRes != nil && headRes == nil:
		workRes, isNestedMember, escErr := fp.escalateToContainer(workRes)
		if escErr != nil {
			return editOp{}, false, escErr
		}
		pos, seq := fp.insertionPoint(workRes)
		fp.deferCrossCheck(workRes)
		op = editOp{
			kind:     editInsert,
			start:    pos,
			seq:      seq,
			text:     insertionText(fp.workSrc, workRes.Extent),
			leadGap:  leadingGap(fp.workSrc, lineStart(fp.workSrc, workRes.Extent.Start)),
			trailGap: trailingGap(fp.workSrc, workRes.Extent.End),
			wstart:   workRes.Extent.Start,
			wend:     workRes.Extent.End,
			nl:       newlineOf(fp.workSrc),
			// A structurally nested member only sits flush against its
			// siblings when the language's own convention keeps it that
			// way (Language.MembersSitFlush) -- Python requires a blank line
			// between class methods even though they are just as nested as
			// a Go struct field or a TypeScript class method.
			member: isNestedMember && fp.lang.MembersSitFlush(),
		}
		return op, false, nil

	case workRes == nil && headRes != nil:
		// Error recovery can swallow every declaration after a syntax error,
		// so absence from a worktree that does not parse is not a deletion.
		if line := fp.workFile.ParseErrorLine(); line > 0 {
			return editOp{}, false, &resolve.ResolveError{
				Code:   exitcode.AnchorUnresolvable,
				Anchor: anchor,
				Path:   fp.path,
				Detail: fmt.Sprintf("%s does not parse near line %d; fix the syntax or name the path", fp.path, line),
			}
		}
		// Deletion: never cross-checked. The symbol exists only in HEAD,
		// outside a language server's worktree view -- both
		// docs/ANCHORS.md's cross-check exemptions and
		// resolve.CrossCheckExtents' own doc comment ("callers must not
		// invoke this for deletions") are explicit that this is the
		// caller's job to skip, not something the exempted function
		// itself is trusted to catch every time.
		// Excise the extent's own indentation with it. spliceExcise collapses
		// the gap the removal leaves by joining what precedes to what
		// follows, which assumes the cut begins at a line boundary -- true
		// for a top-level declaration in column zero, and false for a class
		// member, where the leading whitespace would be left behind to run
		// into the next member's own indentation.
		return editOp{
			kind:  editDelete,
			start: lineStart(fp.headSrc, headRes.Extent.Start),
			end:   headRes.Extent.End,
		}, false, nil

	default:
		// Both sides came back nil, which can only be an AnchorUnresolvable
		// ResolveError -- a hard error or an ambiguity would already have
		// returned above. workErr carries the "did you mean" Candidates
		// idx.suggest computed; a fresh ResolveError here would silently
		// drop them, leaving the caller with a bare exit 3.
		if rerr, ok := resolve.AsResolveError(workErr); ok {
			return editOp{}, false, rerr
		}
		if rerr, ok := resolve.AsResolveError(headErr); ok {
			return editOp{}, false, rerr
		}
		return editOp{}, false, &resolve.ResolveError{Code: exitcode.AnchorUnresolvable, Anchor: anchor}
	}
}

// movedSymbols is diff.Moves for this file, read once.
func (fp *filePlan) movedSymbols() (map[string]diff.Move, error) {
	if !fp.movesRead {
		moves, err := diff.Moves(fp.lang, fp.headSrc, fp.workSrc, fp.headFile, fp.workFile)
		if err != nil {
			return nil, err
		}
		fp.moves, fp.movesRead = moves, true
	}
	return fp.moves, nil
}

// classifyPresent is classify for a symbol both sides have: a replace of its
// HEAD extent, unless it moved.
func (fp *filePlan) classifyPresent(workRes, headRes *resolve.Resolution) (op editOp, unchanged bool, err error) {
	if op, moved, err := fp.classifyMoved(workRes, headRes); moved || err != nil {
		return op, false, err
	}
	workBytes := fp.workSrc[workRes.Extent.Start:workRes.Extent.End]
	headBytes := fp.headSrc[headRes.Extent.Start:headRes.Extent.End]
	op = editOp{
		kind:   editReplace,
		start:  headRes.Extent.Start,
		end:    headRes.Extent.End,
		text:   append([]byte(nil), workBytes...),
		wstart: workRes.Extent.Start,
		wend:   workRes.Extent.End,
	}
	return op, bytes.Equal(workBytes, headBytes), nil
}

// classifyMoved stages a symbol that changed position among its siblings as
// an insertion at its worktree position that also vacates its HEAD extent. An
// in-place replace would commit its new text where HEAD has it and leave the
// move itself to no anchor.
func (fp *filePlan) classifyMoved(workRes, headRes *resolve.Resolution) (op editOp, moved bool, err error) {
	moves, err := fp.movedSymbols()
	if err != nil {
		return editOp{}, false, err
	}
	mv, ok := moves[workRes.Anchor]
	if !ok {
		return editOp{}, false, nil
	}
	pos, ok := fp.movedTo(mv)
	if !ok {
		return editOp{}, false, nil
	}
	return editOp{
		kind:     editInsert,
		start:    pos,
		seq:      int(workRes.Extent.Start),
		text:     insertionText(fp.workSrc, workRes.Extent),
		leadGap:  leadingGap(fp.workSrc, lineStart(fp.workSrc, workRes.Extent.Start)),
		trailGap: trailingGap(fp.workSrc, workRes.Extent.End),
		wstart:   workRes.Extent.Start,
		wend:     workRes.Extent.End,
		nl:       newlineOf(fp.workSrc),
		member:   mv.Parent != "" && fp.lang.MembersSitFlush(),
		moved:    true,
		vacStart: lineStart(fp.headSrc, headRes.Extent.Start),
		vacEnd:   headRes.Extent.End,
	}, true, nil
}

// movedTo is the HEAD offset a moved symbol is spliced in at: after the
// sibling that precedes it in the worktree, else ahead of the one that
// follows. Both kept their order, so HEAD has them on the same sides.
func (fp *filePlan) movedTo(mv diff.Move) (pos uint, ok bool) {
	if mv.Prev != "" {
		if sib, err := fp.headFile.Probe(mv.Prev); err == nil {
			return sib.Extent.End, true
		}
	}
	if mv.Next != "" {
		if sib, err := fp.headFile.Probe(mv.Next); err == nil {
			return lineStartOf(fp.headSrc, sib.Extent.Start), true
		}
	}
	return 0, false
}

// sharedExtentNames lists the other declarations whose extent is res's own: a
// Go `var p, q = 1, 2` is one spec, so naming q would commit p's change too.
func (fp *filePlan) sharedExtentNames(f *resolve.File, res *resolve.Resolution) []string {
	if f == nil || res == nil {
		return nil
	}
	byExtent, ok := fp.declsByExtent[f]
	if !ok {
		byExtent = map[resolve.Extent][]string{}
		for _, d := range f.DeclExtents() {
			byExtent[d.Extent] = append(byExtent[d.Extent], d.Anchor)
		}
		if fp.declsByExtent == nil {
			fp.declsByExtent = map[*resolve.File]map[resolve.Extent][]string{}
		}
		fp.declsByExtent[f] = byExtent
	}
	var names []string
	for _, a := range byExtent[res.Extent] {
		if a != res.Anchor {
			names = append(names, a)
		}
	}
	return names
}

// sameNameCount is how many declarations in f answer to bare, as `bare` or `bare#N`.
func sameNameCount(f *resolve.File, bare string) int {
	n := 0
	for _, a := range f.DeclOrder() {
		if b, _, ok := resolve.ParseOrdinal(a); a == bare || ok && b == bare {
			n++
		}
	}
	return n
}

// deferCrossCheck queues res to be verified against a live language server
// the next time crossCheckPending runs for this file, instead of dialing
// immediately -- the batching classify and crossCheckPending together
// provide. Pseudo-anchors are
// skipped here too, proactively, even though resolve.CrossCheckExtents
// also treats a Pseudo entry as exempt internally -- docs/ANCHORS.md
// documents the exemption as the caller's rule to know, not something to
// rely on a callee catching, and there is no reason to grow the batch with
// an entry that can only ever be a no-op.
func (fp *filePlan) deferCrossCheck(res *resolve.Resolution) {
	if res.Pseudo {
		return
	}
	fp.pendingCrossCheck = append(fp.pendingCrossCheck, res)
}

// crossCheckPending verifies every resolution deferCrossCheck queued for
// this file against a live language server, in one
// resolve.CrossCheckExtents query, rather than issuing one documentSymbol round
// trip per anchor directly. Only the worktree side is ever queued
// (deferCrossCheck's callers, classify's own
// two non-deletion branches), matching CrossCheckExtents' own worktree-only
// contract.
//
// err is the first genuine range disagreement (exit 6), if any. Called once
// per file after every target naming that file has already been resolved
// and its op built (PlanStage's own final pass over plan.files), so a
// mismatch here still aborts PlanStage before it ever returns a plan Apply
// could act on -- AGENTS.md's "resolve every target before staging any"
// still holds.
func (fp *filePlan) crossCheckPending(ctx context.Context, sess *lsp.Session, root string) (tsOnly bool, err error) {
	if len(fp.pendingCrossCheck) == 0 {
		return false, nil
	}
	absPath := filepath.Join(root, fp.path)
	degraded, mismatches := resolve.CrossCheckExtents(ctx, sess, fp.lang, root, absPath, fp.workSrc, fp.pendingCrossCheck)
	if len(mismatches) > 0 {
		return degraded, mismatches[0]
	}
	return degraded, nil
}

// insertionText is the extent's own bytes prefixed with the indentation of
// the line it starts on. An extent begins at the declaration's first token,
// not at the start of its line, so splicing one in verbatim puts it at
// column zero -- which for a top-level declaration is where it belongs and
// costs nothing, but for a class member means a method landing hard against
// the left margin of a body indented one level in.
func insertionText(src []byte, ext resolve.Extent) []byte {
	indent := src[lineStart(src, ext.Start):ext.Start]

	out := make([]byte, 0, len(indent)+int(ext.End-ext.Start))
	out = append(out, indent...)
	return append(out, src[ext.Start:ext.End]...)
}

// lineStart is the offset of the start of the line holding off, when only
// whitespace separates the two, and off itself otherwise. It is what makes
// an extent's own indentation part of the extent for the two operations
// that need it: an insertion carries it, and a deletion takes it away.
//
// A top-level declaration begins in column zero, so this returns off
// unchanged.
func lineStart(src []byte, off uint) uint {
	start := uint(bytes.LastIndexByte(src[:off], '\n') + 1)
	if len(bytes.TrimLeft(src[start:off], " \t")) != 0 {
		return off // something other than whitespace precedes it on the line
	}
	return start
}

// leadingGap is the run of consecutive line breaks in src immediately
// preceding start -- the blank-line gap the worktree already has in front
// of whatever begins there. A CRLF pair counts as one break and is returned
// whole: the gap is spliced back verbatim, so half of a pair would put a
// lone carriage return in the blob. Byte-exact by construction, so a splice
// that reproduces it needs no separate "how many blank lines does this
// file's convention want" guess (widerGap, synth.go).
func leadingGap(src []byte, start uint) []byte {
	return src[len(trimTrailingLineBreaks(src[:start])):start]
}

// trailingGap is leadingGap's mirror: the run of consecutive line breaks in
// src immediately following end.
func trailingGap(src []byte, end uint) []byte {
	rest := src[end:]
	return rest[:len(rest)-len(trimLeadingLineBreaks(rest))]
}

// escalateToContainer widens a new member anchor to the container that
// encloses it when HEAD has neither. A method spliced in on its own lands at
// file scope -- `hello(): number { return 1 }` sitting beside the imports --
// which is not the file the caller has in their worktree and does not parse
// as the language it claims to be. There is no way to add a member to a
// class HEAD does not have without bringing the class.
//
// Nesting is tested structurally, by extent containment, rather than by the
// mere presence of a container name: resolve.Resolution.Container is set for
// a Go receiver method too, and a receiver is a sibling of its methods, not
// their parent -- staging `(*A).Get` must never drag in the `type A struct`
// declaration, and does not, because A's extent does not enclose Get's.
//
// isMember reports whether member names a symbol structurally nested inside
// its container -- a struct field, interface method, or class/namespace
// method, as opposed to a Go receiver method merely named with a container
// prefix while sitting beside it. Only a true nested member being spliced
// next to siblings that are already there wants spliceInsert's flush
// treatment (no blank line); a sibling method
// and a whole freshly-escalated container are both ordinary top-level
// insertions and keep their blank-line padding.
//
// err is a hard failure resolving member.Container against the worktree --
// anything other than "no such container" (exitcode.AnchorUnresolvable). In
// particular an exitcode.AnchorAmbiguous container name (two duplicate TOML
// "[[servers]]" headers is the measured case) must reach the caller as the
// same exit-4 ambiguity a direct anchor resolve would give, not be read as
// "no container, so insert the bare member" -- Resolve's own three-outcome
// contract (found / not-found / hard-failure) does not collapse just because
// this call happens to be probing for absence.
func (fp *filePlan) escalateToContainer(member *resolve.Resolution) (res *resolve.Resolution, isMember bool, err error) {
	if member.Container == "" {
		return member, false, nil
	}
	// HTML's own Declaration.Container (lang_html.go) is not an enclosing
	// ancestor's name -- it is the element's OWN tag, carried only so
	// containerQualified can build the "tag#id" anchor text this adapter
	// emits. Resolving it as if it named a real parent matches whatever
	// element elsewhere happens to share that tag as its id (a coincidence,
	// not containment), and when that accidental match is itself new, the
	// escalated branch below would splice in its entire unrelated extent in
	// place of the member actually named. There is no per-Declaration
	// ancestor chain recorded to escalate to correctly instead, and HTML's
	// addressing stays at element+id, one level, on purpose, so the only
	// sound fix is to never widen a flat-
	// container adapter's member to a "container" at all -- new nested
	// elements insert directly at their sibling position, uninvolved with
	// this mechanism. resolve.Language.FlatContainer's own doc comment is
	// the seam; matched by type assertion, the same way markdown's
	// structural difference is (toplevelExtent, pseudo.go), rather than a
	// Language.Name() string compare a future rename would silently break.
	if fp.lang.FlatContainer() {
		return member, false, nil
	}
	container := member.EnclosingName()

	outer, werr := fp.workFile.Probe(container)
	if werr != nil {
		if rerr, ok := resolve.AsResolveError(werr); ok && rerr.Code == exitcode.AnchorUnresolvable {
			return member, false, nil
		}
		return nil, false, werr
	}
	if outer.Extent.Start > member.Extent.Start || member.Extent.End > outer.Extent.End {
		return member, false, nil // a sibling, not a parent -- Go's receiver container
	}

	// Already in HEAD: the ordinary insertion path finds a sibling member
	// inside the container that is already there, and the new member sits
	// flush against it -- exactly as it already does in the worktree.
	if fp.headExists {
		if _, err := fp.headFile.Probe(container); err == nil {
			return member, true, nil
		}
	}

	// The container itself is also new: there is no way to add a member to
	// one HEAD does not have, so the whole container is staged instead --
	// a top-level insertion, not a member.
	fp.escalated = append(fp.escalated, member.Anchor+" -> "+container)
	return outer, false, nil
}

// insertionPoint implements the nearest-existing-sibling rule:
// walk backwards through the worktree's declaration order to the first
// sibling also present in HEAD and insert after it; else walk forwards
// and insert before; else append at the end of the synthesized region.
// It must work when the immediate neighbours are themselves new (W =
// [A, X_new, Y_new, C], staging Y_new inserts after A) -- which is
// exactly why this walks fp.workOrder rather than only checking adjacent
// entries.
//
// enclosesInWork reports whether the worktree extent of the declaration named
// by anchor contains res's own -- the test for "this is my container, not my
// sibling". Containment is read from the worktree because that is the tree
// both anchors were resolved against; HEAD may not have res at all.
func (fp *filePlan) enclosesInWork(anchor string, res *resolve.Resolution) bool {
	outer, err := fp.workFile.Probe(anchor)
	if err != nil {
		return false
	}
	return outer.Extent.Start <= res.Extent.Start &&
		res.Extent.End <= outer.Extent.End &&
		outer.Extent != res.Extent
}

// containerBodyEnd is the offset inside ext at which a first member belongs:
// the start of the line carrying the closing delimiter, so the member is
// spliced above it rather than after it. A language that closes a block by
// dedent rather than by a delimiter -- Python -- has no such line, and the
// end of the container is already inside it.
func containerBodyEnd(src []byte, ext resolve.Extent) uint {
	end := ext.End
	for end > ext.Start && resolve.IsSpaceByte(src[end-1]) {
		end--
	}
	if end == ext.Start {
		return ext.End
	}
	if !resolve.IsCloserByte(src[end-1]) {
		return ext.End
	}
	lineStart := end - 1
	for lineStart > ext.Start && src[lineStart-1] != '\n' {
		lineStart--
	}
	if lineStart == ext.Start {
		// Opener and closer share a line: the member goes just inside the closer.
		return end - 1
	}
	return lineStart
}

// lineStartOf is the offset of the first byte on off's own line.
func lineStartOf(src []byte, off uint) uint {
	for off > 0 && src[off-1] != '\n' {
		off--
	}
	return off
}

// seq is the anchor's own start offset in the worktree, which is what
// mergeInsertTies orders same-offset insertions by. A byte offset rather
// than a declaration index because a pseudo-anchor is not a declaration
// and has no index at all: ranking it by a missing index puts @header
// after every symbol, writing the package clause at the bottom of a new
// file. Declaration order and byte order agree, so ordinary declarations
// rank identically either way.
func (fp *filePlan) insertionPoint(res *resolve.Resolution) (pos uint, seq int) {
	seq = int(res.Extent.Start)

	idx := slices.Index(fp.workOrder, res.Anchor)
	if idx < 0 {
		// A pseudo-anchor: real position, but no entry in the declaration
		// table, so idx must be located by byte offset instead of a name
		// lookup -- the first declaration that starts after res itself,
		// i.e. where res would sit if it were in fp.workOrder. Defaulting
		// to len(fp.workOrder) (as if the pseudo-anchor sorted after every
		// real declaration) sends the backward sibling walk below starting
		// from the file's last declaration rather than from where the
		// pseudo-anchor actually is, so it can walk past declarations that
		// come after it in the worktree and land the splice at the wrong
		// sibling's boundary.
		idx = len(fp.workOrder)
		for i, name := range fp.workOrder {
			sib, err := fp.workFile.Probe(name)
			if err != nil {
				continue
			}
			if sib.Extent.Start > res.Extent.Start {
				idx = i
				break
			}
		}
	}
	if !fp.headExists {
		return 0, seq
	}
	for i := idx - 1; i >= 0; i-- {
		sib, err := fp.headFile.Probe(fp.workOrder[i])
		if err != nil {
			continue
		}
		// Source order lists a container ahead of everything it contains,
		// so this walk reaches the container before any of its members. For
		// a container HEAD already has but whose members it lacks -- an
		// empty one, or a member landing ahead of every member HEAD knows
		// -- sib is the container itself and sib.Extent.End is the byte
		// after its closing delimiter. Splicing there puts the member
		// outside the very thing it belongs to, and the blob does not
		// parse.
		if fp.enclosesInWork(fp.workOrder[i], res) {
			// Prefer a member HEAD does have, so the new one keeps its
			// worktree position relative to it.
			for j := idx + 1; j < len(fp.workOrder); j++ {
				after, aerr := fp.headFile.Probe(fp.workOrder[j])
				if aerr != nil {
					continue
				}
				if after.Extent.Start >= sib.Extent.Start && after.Extent.End <= sib.Extent.End {
					// The line start, not the extent start: a member's
					// extent opens after its indent, and splicing there
					// cuts that line in half.
					return lineStartOf(fp.headSrc, after.Extent.Start), seq
				}
				break
			}
			return containerBodyEnd(fp.headSrc, sib.Extent), seq
		}
		return sib.Extent.End, seq
	}
	for i := idx + 1; i < len(fp.workOrder); i++ {
		if sib, err := fp.headFile.Probe(fp.workOrder[i]); err == nil {
			return sib.Extent.Start, seq
		}
	}
	return uint(len(fp.headSrc)), seq
}

// referencedNewSiblings names the top-level declarations this file adds that
// op's own worktree text refers to by name. An anchored symbol whose new text
// names a sibling HEAD does not have is not committable alone: the
// synthesized blob would reference a declaration that exists nowhere in the
// tree it lands in.
//
// Direct references in this op's text, same file, declarations absent from
// HEAD. addReferencedSiblings walks newly added ops so a chain A→B→C is
// staged; scanning only the named op would leave C out of the tree. Anything
// wider would drag in edits to siblings that are already there, which is the
// one thing the anchor exists to exclude.
func (fp *filePlan) referencedNewSiblings(op editOp) []string {
	if !fp.workExists || op.wend <= op.wstart {
		return nil
	}
	text := fp.workSrc[op.wstart:op.wend]

	var out []string
	for _, name := range fp.workOrder {
		if !isIdentifier(name) || !referencesIdentifier(text, name) {
			continue
		}
		res, err := fp.workFile.Probe(name)
		if err != nil || res.Container != "" {
			continue // a member is reachable only through its container
		}
		// The anchored symbol itself, or a declaration nested inside it:
		// already carried by op's own text.
		if res.Extent.Start >= op.wstart && res.Extent.End <= op.wend {
			continue
		}
		if !fp.absentFromHead(name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

// absentFromHead reports whether name resolves to nothing at all in HEAD --
// genuinely new, as opposed to present, or present more than once, which
// comes back as an ambiguity that must not be read as absence.
func (fp *filePlan) absentFromHead(name string) bool {
	if !fp.headExists {
		return true
	}
	_, err := fp.headFile.Probe(name)
	rerr, ok := resolve.AsResolveError(err)
	return ok && rerr.Code == exitcode.AnchorUnresolvable
}

// addReferencedSiblings stages every new sibling the caller's own anchors
// refer to but did not name, then each newly added sibling's own new
// callees, to a fixpoint, and reports each one so the commit lists what it
// brought along rather than staging it silently.
func (fp *filePlan) addReferencedSiblings(named map[string]bool) ([]autoOp, error) {
	seen := maps.Clone(named)
	if seen == nil {
		seen = map[string]bool{}
	}
	var autos []autoOp
	for i := 0; i < len(fp.ops); i++ {
		for _, name := range fp.referencedNewSiblings(fp.ops[i]) {
			if seen[name] {
				continue
			}
			seen[name] = true
			op, _, err := fp.classify(name)
			if err != nil {
				return nil, err
			}
			fp.ops = append(fp.ops, op)
			autos = append(autos, autoOp{name: name, op: op})
		}
	}
	return autos, nil
}

// referencesIdentifier reports whether name occurs in text as a whole
// identifier rather than as a substring of a longer one.
func referencesIdentifier(text []byte, name string) bool {
	for off := 0; off <= len(text)-len(name); {
		i := bytes.Index(text[off:], []byte(name))
		if i < 0 {
			return false
		}
		i += off
		end := i + len(name)
		if (i == 0 || !identByte(text[i-1])) && (end == len(text) || !identByte(text[end])) {
			return true
		}
		off = i + 1
	}
	return false
}

// isIdentifier reports whether name is a plain source identifier. Anchor
// spaces built from prose or selectors -- markdown slugs, CSS selectors,
// HTML "tag#id" -- are excluded here rather than language by language: a
// textual name match in those spaces says nothing about a reference.
func isIdentifier(name string) bool {
	if name == "" || (name[0] >= '0' && name[0] <= '9') {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !identByte(name[i]) {
			return false
		}
	}
	return true
}

// identByte reports whether b can appear inside a source identifier. Every
// byte above ASCII counts: a multi-byte letter is never a word boundary.
func identByte(b byte) bool {
	return b == '_' || b == '$' || b >= 0x80 ||
		(b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}
