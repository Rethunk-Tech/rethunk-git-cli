package diff

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	udiff "github.com/aymanbagabas/go-udiff"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

// region is one named, addressable byte range in a source file: a real
// declaration from resolve.DeclOrder, or the @header/@imports pseudo-
// anchors — the two pseudo-anchors that own bytes no real declaration does
// (docs/ANCHORS.md). @toplevel is deliberately excluded: it spans every
// declaration's own extent, so including it would double-report every
// change under two names.
type region struct {
	name string
	ext  resolve.Extent
	// narrowed marks one declarator of a statement that declares several.
	narrowed bool
}

// declResolver is the subset of *resolve.File that resolveRegions needs --
// deliberately an interface rather than a concrete *resolve.File parameter,
// so attributeSymbolsOpen (below) can be handed a file buildFileReport
// (run.go) already parsed for its own LSP cross-check instead of forcing a
// second parse of the same bytes. The real implementation, *resolve.File,
// can never actually take the error path resolveRegions guards against:
// DeclOrder and Resolve are both built from the same index in the same
// call, so a name DeclOrder emits always hits Resolve's first lookup. That
// is exactly why this seam exists -- it lets a test double violate the
// invariant deliberately, something no real resolve.Language can do, to
// prove the guard fires and propagates rather than silently dropping a
// region. The assertion below is what would catch this interface drifting
// from *resolve.File's real signatures: a future rename or signature
// change on either method fails this file to compile rather than leaving
// the seam quietly stale.
type declResolver interface {
	DeclOrder() []string
	Resolve(anchor string) (*resolve.Resolution, error)
	ParseErrorLine() int
}

var _ declResolver = (*resolve.File)(nil)

// resolveRegions is attributeSymbolsOpen's own logic, factored out so a
// test can drive it against a declResolver double instead of a real parsed
// file.
//
// A resolve.Resolve failure on a name resolve.DeclOrder itself just
// produced is not something a legitimate source file can trigger, so it is
// propagated rather than swallowed. Both come from the same *resolve.File:
// DeclOrder returns exactly the Symbol.Qualified strings the index's own
// byQualified map was populated with, in the same buildIndex call, from the
// same underlying slice — Resolve's first lookup is a direct hit against
// that map for any anchor equal to one of its own keys, before byBare or
// any fallback is ever consulted (internal/resolve/index.go). A failure
// here means that invariant itself broke — a real bug in the resolver, not
// an edge case a caller's input can reach — and a silently shrunk region
// set would mis-report a file's rows with nothing to say why, which is
// worse than `rgit diff` failing loudly on the file that exposed it.
func resolveRegions(lang resolve.Language, src []byte, f declResolver) ([]region, error) {
	names := f.DeclOrder()
	regions := make([]region, 0, len(names)+2)
	for _, name := range names {
		res, rerr := f.Resolve(name)
		if rerr != nil {
			return nil, fmt.Errorf("resolve: internal inconsistency: %s DeclOrder emitted %q, which Resolve then rejected: %w", lang.Name(), name, rerr)
		}
		regions = append(regions, region{name: name, ext: res.Extent})
	}
	// Aliases and grouped selectors address the same declaration; report it
	// once, under its first name. Multi-declarator statements remain distinct.
	switch lang.Name() {
	case "typescript", "tsx", "css", "scss":
		seen := map[resolve.Extent]bool{}
		kept := regions[:0]
		for _, r := range regions {
			shared := lang.Name() == "css" || lang.Name() == "scss" || topLevelComma(src[r.ext.Start:r.ext.End]) < 0
			if shared && seen[r.ext] {
				continue
			}
			seen[r.ext] = true
			kept = append(kept, r)
		}
		regions = kept
	}
	// Only names sharing one statement's extent are declarators of it; a
	// function's doc comment or type parameters carry commas too.
	if isMultiDeclaratorLang(lang) {
		shared := map[resolve.Extent]int{}
		for _, r := range regions {
			shared[r.ext]++
		}
		for i, r := range regions {
			if shared[r.ext] > 1 {
				regions[i].ext = narrowMultiDeclarator(src, r.ext)
				regions[i].narrowed = true
			}
		}
	}
	for _, pseudo := range []string{"@header", "@imports"} {
		if res, rerr := f.Resolve(pseudo); rerr == nil {
			regions = append(regions, region{name: pseudo, ext: res.Extent})
		}
	}
	return regions, nil
}

// regionTree is one side's region set with its nesting resolved once.
//
// exclusiveText and isNested both ask the same containment question, and
// asking it per region against every other region made attribution quadratic
// in the number of declarations: a 16 000-declaration generated file spent
// seconds here where git's own diff takes none. The containment relation never
// changes during one attribution, so it is computed once -- one sorted walk
// with a stack, O(n log n) -- and every per-region question is then a map
// lookup.
type regionTree struct {
	// holes maps a region name to the extents exclusiveText must cut out of
	// it: its direct children, plus the extent of any sibling occupying the
	// identical range (two names sharing one declaration, a Go multi-name
	// spec), which contain each other just as fully.
	holes map[string][]resolve.Extent
}

// buildRegionTree resolves containment for regions in one pass. A region's
// parent is the innermost region that strictly contains it, which a walk in
// ascending start (descending end, so a container precedes its members)
// maintains on a stack: everything popped has ended, so whatever remains on
// top is the deepest open container.
func buildRegionTree(regions []region) *regionTree {
	ordered := slices.Clone(regions)
	slices.SortFunc(ordered, func(a, b region) int {
		if c := cmp.Compare(a.ext.Start, b.ext.Start); c != 0 {
			return c
		}
		return cmp.Compare(b.ext.End, a.ext.End)
	})

	t := &regionTree{holes: make(map[string][]resolve.Extent, len(regions))}
	// byRange groups the names sharing one extent, for the identical-range
	// case below.
	byRange := make(map[resolve.Extent][]string, len(regions))

	var stack []region
	for _, r := range ordered {
		for len(stack) > 0 && !containsExtent(stack[len(stack)-1].ext, r.ext) {
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 0 {
			// Identical ranges contain each other equally, so neither is the
			// other's child and neither is cut out here -- byRange below
			// handles that pair. Leaving the first on the stack keeps a
			// following strictly-inner region parented to the same container.
			if parent := stack[len(stack)-1]; parent.ext != r.ext {
				t.holes[parent.name] = append(t.holes[parent.name], r.ext)
			}
		}
		byRange[r.ext] = append(byRange[r.ext], r.name)
		stack = append(stack, r)
	}

	for ext, names := range byRange {
		if len(names) < 2 {
			continue
		}
		for _, name := range names {
			for _, other := range names {
				if other != name {
					t.holes[name] = append(t.holes[name], ext)
				}
			}
		}
	}
	for name := range t.holes {
		slices.SortFunc(t.holes[name], func(a, b resolve.Extent) int { return cmp.Compare(a.Start, b.Start) })
	}
	return t
}

// containsExtent reports whether outer spans inner, endpoints included: a
// declaration's own extent and its container's touch but do not overlap.
func containsExtent(outer, inner resolve.Extent) bool {
	return inner.Start >= outer.Start && inner.End <= outer.End
}

// exclusiveText returns src[ext.Start:ext.End] with every region the tree
// records as lying inside it removed, so a change entirely inside a nested
// named region (a struct's field, a class's method, a Markdown section's
// subsection or setext heading) is attributed to that region alone rather
// than counted again under whichever container encloses it -- the same
// principle @toplevel's own exclusion from the region set already applies
// once (region's doc comment), generalized here to every container/member
// pair a language's grammar can nest.
//
// A container that contributes nothing beyond its members -- a Go struct whose
// body is only fields, a class whose body is only methods -- ends up with an
// empty or whitespace-only exclusive text, so its own row is naturally absent
// (isolatedDiff/countLines report zero, and the caller skips a zero row): the
// same (unanchorable)-for-the-container-line answer this replaces, but reached
// because there is genuinely nothing left to diff, not because the region was
// deleted outright before it got a chance. A Markdown section is the case that
// outright deletion got wrong: its body is ordinary prose around its
// subsections, not merely its subsections, so removing the section from the
// region set the moment it had any nested heading left that prose with no
// region owning it at all.
func (t *regionTree) exclusiveText(src []byte, name string, ext resolve.Extent) []byte {
	holes := t.holes[name]
	if len(holes) == 0 {
		return src[ext.Start:ext.End]
	}

	out := make([]byte, 0, ext.End-ext.Start)
	pos := ext.Start
	for _, h := range holes {
		h = wholeLines(src, h)
		if h.Start > pos {
			out = append(out, src[pos:h.Start]...)
		}
		if h.End > pos {
			pos = h.End
		}
	}
	if ext.End > pos {
		out = append(out, src[pos:ext.End]...)
	}
	return out
}

// isMultiDeclaratorLang reports whether lang's grammar can produce more than
// one Declaration sharing the same Full extent — lang_go.go's
// goSpecNameDeclarations: "const a, b = 1, 2" is one const_spec with two
// names and one shared value list, so both "a" and "b" resolve to the whole
// spec, not a range of their own the way TypeScript's separately-noded
// declarators get. narrowMultiDeclarator's bracket-aware truncation still
// runs for these two languages for the same reason it always has --
// exclusiveText's own containment check already treats two regions with the
// identical extent as fully nested in each other and empties both out, so a
// changed Go multi-name spec falls to (unanchorable) rather than being
// double-counted or mis-attributed to whichever name sorts first, honoring
// this package's own "every row sums to the file's true total" invariant.
func isMultiDeclaratorLang(lang resolve.Language) bool {
	switch lang.Name() {
	case "typescript", "tsx", "go":
		return true
	}
	return false
}

// narrowMultiDeclarator restricts ext to the first declarator's own text
// when it spans a multi-declarator statement. resolve.Resolve's extent is
// deliberately the whole statement — that is what rgit commit splices — but
// a diff hunk touching only the second declarator must not be silently
// attributed to the first one's name (the honesty requirement this
// package's doc comment states). This is a best-effort bracket/string-aware
// scan for a top-level comma, not a second parse: it is exactly as
// expensive as it needs to be for the common case, and a false negative
// only means the second declarator's own change falls back to
// (unanchorable) rather than being mis-attributed — never the reverse.
func narrowMultiDeclarator(src []byte, ext resolve.Extent) resolve.Extent {
	text := src[ext.Start:ext.End]
	if comma := topLevelComma(text); comma >= 0 {
		ext.End = ext.Start + uint(comma)
	}
	return ext
}

// topLevelComma finds the first comma in text that sits outside every
// bracket pair and every quoted or backtick-quoted span, or -1 if there is
// none. Backslash escapes inside a quoted span are honoured so a comma
// after an escaped quote character is not mistaken for the span's end.
func topLevelComma(text []byte) int {
	depth := 0
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'' || c == '`':
			quote = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case resolve.IsCloserByte(c):
			depth--
		case c == ',' && depth == 0:
			return i
		}
	}
	return -1
}

// regionSeparator is SeparatorLines for a named region; a pseudo-region (@header,
// @imports) carries none, matching `commit --dry-run`.
func regionSeparator(name string, src []byte, ext resolve.Extent) int {
	if strings.HasPrefix(name, "@") {
		return 0
	}
	return SeparatorLines(src, ext.Start, ext.End)
}

// insertedSeparator is how many blank lines a region new in src brought with
// it: the wider of the gaps on its two sides, since the narrower one is taken
// to be the gap its neighbours already had. That is what synth's spliceInsert
// writes, so a field added after a blank line owns that line.
func insertedSeparator(name string, src []byte, ext resolve.Extent) int {
	if name != "@imports" && strings.HasPrefix(name, "@") {
		return 0
	}
	trailing := 0
	for pos := ext.End; pos < uint(len(src)) && (src[pos] == '\n' || src[pos] == '\r'); pos++ {
		if src[pos] == '\n' {
			trailing++
		}
	}
	s := ext.Start
	for s > 0 && (src[s-1] == ' ' || src[s-1] == '\t') {
		s--
	}
	leading := 0
	for ; s > 0 && (src[s-1] == '\n' || src[s-1] == '\r'); s-- {
		if src[s-1] == '\n' {
			leading++
		}
	}
	if name == "@imports" {
		// The blank line after @header belongs to the region that follows
		// it, as in `commit --dry-run`.
		return max(leading, 1) - 1
	}
	return max(leading, trailing, 1) - 1
}

// SeparatorLines reports how many blank lines a region that exists on only
// one side takes with it, so attribution counts what internal/synth will
// actually move rather than the declaration's extent alone.
//
// It is the whole blank run, because that is what synth moves: spliceInsert
// reproduces the gap the worktree has (PEP 8 writes two blank lines between
// top-level defs) and spliceExcise drops every break a deletion leaves.
//
// A nested region is treated exactly like a top-level one: how many blank
// lines a removal actually takes is a property of the bytes around it, not
// of the declaration's nesting. A Go struct field sits flush against its
// siblings and carries nothing; a PEP 8 class method has a blank line after
// it and carries that one.
//
// The gap is looked for after the region first and before it only at
// end-of-file, mirroring spliceExcise: it trims the following gap when
// anything follows, and falls back to the preceding one when the region was
// last in the file.
//
// It takes a plain byte range so internal/synth can apply it to the edit it
// is about to splice.
//
// Exported for the same reason LineCounts is: `rgit diff` and
// `rgit commit --dry-run` promise to agree row for row (docs/CODES.md), and
// two implementations of "does this symbol carry its separator" would be
// free to drift apart, producing a phantom (unanchorable) row.
func SeparatorLines(src []byte, start, end uint) int {
	// The first line break after the region terminates its own last line and
	// is already counted there; each further break ends a blank line the
	// excision takes with it. Counting every break instead reported one
	// phantom deleted line for every container member, whose siblings sit a
	// single newline away.
	pos, breaks := end, 0
	for pos < uint(len(src)) {
		switch {
		case src[pos] == '\r' && pos+1 < uint(len(src)) && src[pos+1] == '\n':
			pos += 2
		case src[pos] == '\n':
			pos++
		default:
			// Something follows the blank run, so the excision stops here
			// rather than at the file's own terminator.
			return max(breaks-1, 0)
		}
		breaks++
	}

	// Nothing but the file's own terminator follows, so the gap that moves
	// is the one before this region. One of those newlines ends the
	// previous declaration's last line and is already counted there.
	leading := 0
	s := start
	for s > 0 && (src[s-1] == ' ' || src[s-1] == '\t') {
		s-- // an indented member's own indentation is not a break
	}
	for s > 0 && src[s-1] == '\n' {
		leading++
		s--
		if s > 0 && src[s-1] == '\r' {
			s--
		}
	}
	return max(leading-1, 0)
}

// wholeLines widens a member's extent over the indentation before it, the line
// break after it and the one separator line it owns (SeparatorLines), when it
// stands alone on its lines. Cutting only the extent would glue the leftover
// indentation and breaks into phantom lines of the container.
func wholeLines(src []byte, h resolve.Extent) resolve.Extent {
	start := h.Start
	for start > 0 && (src[start-1] == ' ' || src[start-1] == '\t') {
		start--
	}
	if start > 0 && src[start-1] != '\n' {
		return h
	}
	end := h.End
	for end < uint(len(src)) && (src[end] == ' ' || src[end] == '\t') {
		end++
	}
	switch {
	case end+1 < uint(len(src)) && src[end] == '\r' && src[end+1] == '\n':
		end += 2
	case end < uint(len(src)) && src[end] == '\n':
		end++
	default:
		return h
	}
	for range SeparatorLines(src, h.Start, h.End) {
		next := bytes.IndexByte(src[end:], '\n')
		if next < 0 {
			break
		}
		end += uint(next) + 1
	}
	return resolve.Extent{Start: start, End: end}
}

// Move says where a declaration that changed position among its siblings now
// sits: between Prev and Next, the nearest siblings that kept their order (""
// when there is none on that side), inside Parent ("" at top level).
type Move struct {
	Prev, Next, Parent string
}

// Moves names the declarations that changed position among their siblings
// between the two sides. `rgit commit` stages one as a deletion at its old
// extent plus an insertion at its new position, and `rgit diff` gives it both
// hunks; they share this so the two agree on which symbol moved.
func Moves(lang resolve.Language, oldSrc, newSrc []byte, oldFile, newFile declResolver) (map[string]Move, error) {
	oldRegions, err := resolveRegions(lang, oldSrc, oldFile)
	if err != nil {
		return nil, err
	}
	newRegions, err := resolveRegions(lang, newSrc, newFile)
	if err != nil {
		return nil, err
	}
	return movedRegions(oldFile, newFile, oldRegions, newRegions, newSrc), nil
}

// movedRegions compares the order of each container's direct children (and of
// the top level) on the two sides. Reordering leaves a choice of which
// siblings count as moved: the ones kept in place are the heaviest set, by
// lines, that is in the same order on both sides, so the shortest text moves,
// which is also the hunk git's own diff shows.
func movedRegions(oldFile, newFile declResolver, oldRegions, newRegions []region, newSrc []byte) map[string]Move {
	// Error recovery reorders and drops declarations after a syntax error.
	if oldFile.ParseErrorLine() > 0 || newFile.ParseErrorLine() > 0 {
		return nil
	}
	oldOrder, oldParent := regionParents(oldRegions)
	newOrder, newParent := regionParents(newRegions)

	oldRank := make(map[string]int, len(oldOrder))
	for i, r := range oldOrder {
		oldRank[r.name] = i
	}
	groups := map[string][]region{}
	var parents []string
	for _, r := range newOrder {
		parent, inNew := newParent[r.name]
		if was, inOld := oldParent[r.name]; !inNew || !inOld || was != parent {
			continue
		}
		if _, seen := groups[parent]; !seen {
			parents = append(parents, parent)
		}
		groups[parent] = append(groups[parent], r)
	}

	var moves map[string]Move
	for _, parent := range parents {
		group := groups[parent]
		ranks := make([]int, len(group))
		weights := make([]int, len(group))
		for i, r := range group {
			ranks[i] = oldRank[r.name]
			weights[i] = max(countLines(newSrc[r.ext.Start:r.ext.End]), 1)
		}
		if slices.IsSorted(ranks) {
			continue
		}
		kept := heaviestIncreasing(ranks, weights)
		prev := ""
		for i, r := range group {
			if kept[i] {
				prev = r.name
				continue
			}
			next := ""
			for j := i + 1; j < len(group); j++ {
				if kept[j] {
					next = group[j].name
					break
				}
			}
			if moves == nil {
				moves = map[string]Move{}
			}
			moves[r.name] = Move{Prev: prev, Next: next, Parent: parent}
		}
	}
	return moves
}

// markWithin marks every region inside ext, ext's own included.
func markWithin(seen map[string]bool, regions []region, ext resolve.Extent) {
	for _, r := range regions {
		if containsExtent(ext, r.ext) {
			seen[r.name] = true
		}
	}
}

// regionParents returns the real declarations in source order and each one's
// innermost enclosing declaration ("" at top level). A name that is not one
// whole declaration of its own (declared twice, or one declarator of several)
// has no entry: its position says nothing about a move.
func regionParents(regions []region) ([]region, map[string]string) {
	ordered := make([]region, 0, len(regions))
	count := make(map[string]int, len(regions))
	for _, r := range regions {
		if strings.HasPrefix(r.name, "@") {
			continue
		}
		count[r.name]++
		ordered = append(ordered, r)
	}
	slices.SortStableFunc(ordered, func(a, b region) int {
		return cmp.Or(cmp.Compare(a.ext.Start, b.ext.Start), cmp.Compare(b.ext.End, a.ext.End))
	})

	parent := make(map[string]string, len(ordered))
	var open []region
	for _, r := range ordered {
		for len(open) > 0 && (open[len(open)-1].ext == r.ext || !containsExtent(open[len(open)-1].ext, r.ext)) {
			open = open[:len(open)-1]
		}
		if count[r.name] == 1 && !r.narrowed {
			parent[r.name] = ""
			if len(open) > 0 {
				parent[r.name] = open[len(open)-1].name
			}
		}
		open = append(open, r)
	}
	return ordered, parent
}

// heaviestIncreasing marks the elements of the heaviest strictly increasing
// subsequence of ranks, which are distinct. A prefix-maximum tree over the
// ranks keeps it O(n log n): generated files reorder thousands of siblings.
func heaviestIncreasing(ranks, weights []int) []bool {
	n := len(ranks)
	sorted := slices.Sorted(slices.Values(ranks))
	type best struct{ weight, at int } // at is 1 + the element index; 0 is none
	tree := make([]best, n+1)
	total := make([]int, n)
	before := make([]int, n)
	end := 0
	for i, rank := range ranks {
		pos, _ := slices.BinarySearch(sorted, rank)
		var b best
		for p := pos; p > 0; p -= p & -p {
			if tree[p].weight > b.weight {
				b = tree[p]
			}
		}
		total[i] = b.weight + weights[i]
		before[i] = b.at - 1
		for p := pos + 1; p <= n; p += p & -p {
			if total[i] > tree[p].weight {
				tree[p] = best{total[i], i + 1}
			}
		}
		if total[i] > total[end] {
			end = i
		}
	}
	kept := make([]bool, n)
	for i := end; i >= 0; i = before[i] {
		kept[i] = true
	}
	return kept
}

// indexRegions maps each region's name to its extent for O(1) lookup.
func indexRegions(regions []region) map[string]resolve.Extent {
	out := make(map[string]resolve.Extent, len(regions))
	for _, r := range regions {
		out[r.name] = r.ext
	}
	return out
}

// attributeSymbolsOpen splits one file's total change into per-symbol rows
// plus an (unanchorable) remainder, taking each side's already-parsed file
// rather than opening its own: buildFileReport (run.go) parses newSrc once
// for the LSP cross-check, and reusing that *resolve.File is this package's
// share of the held-parse gain measured for internal/synth (~39x, one
// parse per side instead of one per anchor).
//
// Each named region that exists on both sides gets an isolated line diff of
// just its own extent (go-udiff, in process — no fork/exec per anchor,
// which is why that dependency is carried). A region that exists
// on only one side is a pure addition or deletion of that whole extent, so
// its count is a plain line count, no diff needed.
//
// (unanchorable) is the remainder against git's own numstat totals rather
// than a hunk-by-hunk classification, which makes "every row sums to the
// file's true total" true by construction. It clamps at zero: isolated
// per-symbol diffs and git's whole-file diff can align ambiguous content
// (duplicate lines, say) differently.
func attributeSymbolsOpen(lang resolve.Language, oldSrc, newSrc []byte, oldFile, newFile declResolver, totalAdded, totalDeleted int, ignoreSpace string, wantNotices bool) ([]Row, []string, error) {
	oldRegions, err := resolveRegions(lang, oldSrc, oldFile)
	if err != nil {
		return nil, nil, err
	}
	newRegions, err := resolveRegions(lang, newSrc, newFile)
	if err != nil {
		return nil, nil, err
	}
	oldByName := indexRegions(oldRegions)
	newByName := indexRegions(newRegions)
	oldTree := buildRegionTree(oldRegions)
	newTree := buildRegionTree(newRegions)

	var rows []Row
	var notices []string
	accAdded, accDeleted := 0, 0
	seen := map[string]bool{}
	// Error recovery can swallow the declarations after a syntax error, so a
	// name missing from a new side that does not parse is not a deletion.
	newUnparsed := newFile.ParseErrorLine() > 0
	moves := movedRegions(oldFile, newFile, oldRegions, newRegions, newSrc)

	handle := func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true

		oldExt, inOld := oldByName[name]
		newExt, inNew := newByName[name]
		_, moved := moves[name]
		switch {
		case inOld && inNew && moved:
			// The whole extent leaves one place and arrives at another, its
			// members with it, so they get no rows of their own.
			deleted := countLines(oldSrc[oldExt.Start:oldExt.End]) + regionSeparator(name, oldSrc, oldExt)
			added := countLines(newSrc[newExt.Start:newExt.End]) + insertedSeparator(name, newSrc, newExt)
			accAdded += added
			accDeleted += deleted
			rows = append(rows, Row{Symbol: name, Status: StatusMod, Added: strconv.Itoa(added), Deleted: strconv.Itoa(deleted), pos: newExt.Start})
			markWithin(seen, oldRegions, oldExt)
			markWithin(seen, newRegions, newExt)
		case inOld && inNew:
			oldText := oldTree.exclusiveText(oldSrc, name, oldExt)
			newText := newTree.exclusiveText(newSrc, name, newExt)
			added, deleted := lineCountsMaybeIgnoringSpace(oldText, newText, ignoreSpace)
			if added == 0 && deleted == 0 {
				return
			}
			accAdded += added
			accDeleted += deleted
			rows = append(rows, Row{Symbol: name, Status: StatusMod, Added: strconv.Itoa(added), Deleted: strconv.Itoa(deleted), pos: newExt.Start})
		case inOld && !inNew && newUnparsed:
			// No counts: the broken parse hands its lines to a neighbour or
			// to the (unanchorable) remainder.
			rows = append(rows, Row{Symbol: name, Status: StatusUnparsed, Added: "0", Deleted: "0", pos: oldExt.Start})
		case inOld && !inNew:
			deleted := countLines(oldTree.exclusiveText(oldSrc, name, oldExt))
			if deleted == 0 {
				return
			}
			deleted += regionSeparator(name, oldSrc, oldExt)
			accDeleted += deleted
			// A deleted symbol has no position in the new file, so it sorts
			// by its prior line position in the old file — stable, and close to where a reader
			// expects to find it.
			rows = append(rows, Row{Symbol: name, Status: StatusDeleted, Added: "0", Deleted: strconv.Itoa(deleted), pos: oldExt.Start})
		case !inOld && inNew:
			added := countLines(newTree.exclusiveText(newSrc, name, newExt))
			if added == 0 {
				return
			}
			added += insertedSeparator(name, newSrc, newExt)
			accAdded += added
			rows = append(rows, Row{Symbol: name, Status: StatusMod, Added: strconv.Itoa(added), Deleted: "0", pos: newExt.Start})
			if !wantNotices {
				return
			}
			if container, isNew := newlyEscalatedContainer(lang, oldByName, newFile, name); isNew {
				notices = append(notices, fmt.Sprintf("%s: %s is new; rgit commit would stage the whole container, not just %s", name, container, name))
			}
		}
	}

	for _, r := range oldRegions {
		handle(r.name)
	}
	for _, r := range newRegions {
		handle(r.name)
	}

	unAdded := totalAdded - accAdded
	unDeleted := totalDeleted - accDeleted
	if unAdded < 0 {
		unAdded = 0
	}
	if unDeleted < 0 {
		unDeleted = 0
	}
	// Ascending by position, so the listing reads in file order and is
	// identical between runs. Sorted before the remainder row is appended:
	// (unanchorable) is every hunk no symbol owns, spread across the whole
	// file rather than sitting at one offset, so it has no position to sort
	// by and belongs last.
	slices.SortStableFunc(rows, func(a, b Row) int { return cmp.Compare(a.pos, b.pos) })

	if unAdded > 0 || unDeleted > 0 {
		rows = append(rows, Row{Status: StatusUnanchorable, Added: strconv.Itoa(unAdded), Deleted: strconv.Itoa(unDeleted)})
	}

	return rows, notices, nil
}

// newlyEscalatedContainer reports whether name's enclosing container, if
// any, would make internal/synth's own escalateToContainer (classify.go)
// widen a `rgit commit` of this exact anchor to the whole container instead
// of just the member -- the same condition, mirrored rather than shared,
// because escalateToContainer is entangled with filePlan's staging state
// (headExists, in-progress edit tracking) that diff has no equivalent of
// and no reason to build just to ask this one read-only question.
//
// Mirrors escalateToContainer's two guards precisely, so this can never
// warn on a case synth would not actually escalate: HTML's Container is the
// element's own tag, not a real ancestor (Language.FlatContainer), and a Go
// receiver method's Container names a sibling type, not an enclosing one
// (tested by extent containment, not by the mere presence of a container
// name).
func newlyEscalatedContainer(lang resolve.Language, oldByName map[string]resolve.Extent, newFile declResolver, name string) (container string, isNew bool) {
	if lang.FlatContainer() {
		return "", false
	}
	member, err := newFile.Resolve(name)
	if err != nil || member.Container == "" {
		return "", false
	}
	outer, err := newFile.Resolve(member.EnclosingName())
	if err != nil || outer.Extent.Start > member.Extent.Start || member.Extent.End > outer.Extent.End {
		return "", false // sibling, not parent (Go receiver)
	}
	// A map lookup, not oldFile.Resolve: a miss there builds did-you-mean
	// suggestions against every symbol, quadratic when a new container holds
	// many new members.
	if _, ok := oldByName[member.EnclosingName()]; ok {
		return "", false // container already exists on the old side
	}
	return member.EnclosingName(), true
}

// LineCounts line-diffs two extents' own text in isolation via go-udiff,
// summing insertions and deletions across every returned edit.
//
// Exported so `rgit commit --dry-run` previews the same numbers `rgit diff`
// prints. Two implementations of "how much did this symbol change" would be
// free to disagree, and a preview that disagrees with the diff it previews is
// worse than no preview.
func LineCounts(oldText, newText []byte) (added, deleted int) {
	// An extent ends mid-line stream, so its last line has no newline on either
	// side; without one, a change on that line counts as a rewrite of it twice.
	if len(oldText) > 0 && len(newText) > 0 && !bytes.HasSuffix(oldText, []byte("\n")) && !bytes.HasSuffix(newText, []byte("\n")) {
		oldText = append(slices.Clip(oldText), '\n')
		newText = append(slices.Clip(newText), '\n')
	}
	edits := udiff.Lines(string(oldText), string(newText))
	for _, e := range edits {
		deleted += countLines(oldText[e.Start:e.End])
		added += countLines([]byte(e.New))
	}
	return added, deleted
}

// lineCountsMaybeIgnoringSpace counts as LineCounts does, first normalising
// whitespace the way git's mode flag does: "-w" drops it, "-b" collapses runs.
func lineCountsMaybeIgnoringSpace(oldText, newText []byte, ignoreSpace string) (added, deleted int) {
	switch ignoreSpace {
	case "-w":
		oldText, newText = stripSpace(oldText), stripSpace(newText)
	case "-b":
		oldText, newText = collapseSpace(oldText), collapseSpace(newText)
	}
	return LineCounts(oldText, newText)
}

// stripSpace drops every whitespace byte but the newline, so a line diff of
// the result ignores whitespace as `git diff -w` does.
func stripSpace(b []byte) []byte {
	return bytes.Map(func(r rune) rune {
		if r != '\n' && unicode.IsSpace(r) {
			return -1
		}
		return r
	}, b)
}

// collapseSpace folds each run of non-newline whitespace to one space and
// drops trailing runs, so a line diff of the result ignores changes in the
// amount of whitespace as `git diff -b` does.
func collapseSpace(b []byte) []byte {
	lines := bytes.Split(b, []byte("\n"))
	for i, line := range lines {
		joined := bytes.Join(bytes.Fields(line), []byte(" "))
		if len(joined) > 0 && unicode.IsSpace(rune(line[0])) {
			joined = append([]byte(" "), joined...)
		}
		lines[i] = joined
	}
	return bytes.Join(lines, []byte("\n"))
}

// countLines counts s as git counts numstat lines: each embedded newline is
// one line, plus one more for a trailing partial line with no newline
// (git's own "no newline at end of file" convention, AGENTS.md's invariant
// table).
func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte("\n"))
	if !bytes.HasSuffix(b, []byte("\n")) {
		n++
	}
	return n
}
