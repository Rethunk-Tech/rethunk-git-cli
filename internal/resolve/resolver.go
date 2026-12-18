package resolve

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	ts "github.com/tree-sitter/go-tree-sitter"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
)

// Resolution is what a successful Resolve returns: the byte extent to
// stage, plus — for a real symbol, not a pseudo-anchor — the declaration-
// only extent a later LSP cross-check compares against. Pseudo-anchors
// leave DeclOnly zero; they are exempt from that cross-check because
// language servers do not report import blocks as document symbols
// (docs/ANCHORS.md).
type Resolution struct {
	Extent   Extent
	DeclOnly Extent
	Anchor   string
	Pseudo   bool

	// Container is the enclosing symbol's bare name when this Resolution
	// names a struct field, interface method, receiver method, or class/
	// namespace member -- empty for a top-level declaration and for every
	// pseudo-anchor. internal/synth's insertion path uses it to decide
	// whether a newly spliced-in symbol gets top-level blank-line padding
	// or sits flush against its siblings, the way container members already
	// sit in the worktree.
	Container string

	// Enclosing mirrors Declaration.Enclosing.
	Enclosing string

	// Sep is the join between Container and the bare name in Anchor --
	// carried over from Declaration.Sep so the LSP cross-check (crosscheck.go's
	// qualifyLSPSymbol) can qualify a server-reported symbol the same way
	// Anchor was already qualified (containerQualified, index.go), rather
	// than assuming every language joins with ".". Empty means the default
	// ".", the same zero-value convention Declaration.Sep itself uses.
	Sep string

	// Flat mirrors the resolving language's own FlatContainer
	// answer (lang.go): true means Container is not a real ancestor, so a
	// server-reported symbol's own containerName -- a genuine parent, for
	// HTML the enclosing element -- must not be joined onto its name before
	// comparing against Anchor the way qualifyLSPSymbol does for every other
	// language. HTML already spells its own document-symbol Name exactly
	// "tag#id", identical to Anchor, with no join needed at all; joining a
	// real ancestor's name on top of that would produce a string HTML's own
	// flat anchor space can never contain (crosscheck.go's matchLSPSymbol).
	Flat bool

	// SameName is how many declarations in the resolved file share this
	// anchor's pre-ordinal name -- 1 when no ordinal was needed. An ordinal
	// only selects the same declaration on both sides of the cross-check if
	// the server reports the same number of same-named symbols the resolver
	// found, so matchLSPSymbol compares the two counts before trusting it.
	SameName int

	// SlugAnchors mirrors the resolving language's own
	// AllowsRawHeadingFallback: the anchor space is slugs derived from
	// human-readable text, so a server reporting that text verbatim names
	// the same declaration under a different spelling. matchLSPSymbol
	// slugifies the server's side before comparing; without it every
	// symbol in such a file degrades to [ts-only] despite the two sides
	// agreeing on the extent.
	SlugAnchors bool
}

// File is one source parsed once and held open, so a caller with several
// anchors against the same buffer pays for the parse and the anchor index a
// single time. Resolve and DeclOrder below are the one-shot forms, kept for
// callers that genuinely have one question to ask.
//
// The saving is not marginal: attributing a diff resolves every declaration
// in a file, and blob synthesis walks a file's declarations looking for the
// nearest one HEAD also has. Both were O(declarations) full parses of the
// same bytes, and class members multiplied the declaration count.
type File struct {
	lang Language
	src  []byte
	tree *ts.Tree
	idx  *index
}

// Open parses src and builds its anchor index. The caller must Close it:
// tree-sitter trees hold C-side memory the garbage collector cannot see.
func Open(lang Language, src []byte) (*File, error) {
	return OpenContext(context.Background(), lang, src)
}

// OpenContext is Open that gives up with ctx.Err() once ctx is cancelled:
// the cgo parse reads no context, so ctx is checked between the parse and
// the index build and every few hundred declarations inside it.
func OpenContext(ctx context.Context, lang Language, src []byte) (*File, error) {
	tree, err := parseSource(lang, src)
	if err != nil {
		return nil, err
	}
	idx, err := buildIndex(ctx, lang, src, tree.RootNode())
	if err != nil {
		tree.Close()
		return nil, err
	}
	return &File{lang: lang, src: src, tree: tree, idx: idx}, nil
}

// Close releases the parse tree. A Resolution carries byte offsets and
// strings only, never a node, so results already handed out stay valid.
func (f *File) Close() {
	if f == nil {
		return
	}
	if f.tree != nil {
		f.tree.Close()
		f.tree = nil
	}
	f.idx = nil
}

// Resolve answers one anchor against the already-parsed source.
func (f *File) Resolve(anchor string) (*Resolution, error) {
	return f.lookup(anchor, true)
}

// Probe is Resolve for internal existence checks: the same found and
// ambiguous answers, without computing did-you-mean Candidates on a miss.
func (f *File) Probe(anchor string) (*Resolution, error) {
	return f.lookup(anchor, false)
}

func (f *File) lookup(anchor string, suggest bool) (*Resolution, error) {
	if isPseudoAnchor(anchor) {
		return resolvePseudo(f.lang, f.src, f.tree.RootNode(), f.idx, anchor)
	}
	var (
		sym *Symbol
		err error
	)
	if suggest {
		sym, err = f.idx.resolve(anchor)
	} else {
		sym, err = f.idx.probe(anchor)
	}
	if err != nil {
		return nil, err
	}
	flat := f.lang.FlatContainer()
	return &Resolution{Extent: sym.Full, DeclOnly: sym.DeclOnly, Anchor: sym.Qualified, Container: sym.Decl.Container, Enclosing: sym.Decl.Enclosing, Sep: sym.Decl.Sep, Flat: flat, SameName: sym.SameName, SlugAnchors: f.lang.AllowsRawHeadingFallback()}, nil
}

// ParseErrorLine is the 1-based line of the first syntax error in the source,
// or 0 when it parses cleanly. Error recovery can swallow the declarations
// after an error, so a name missing from a file that reports one is unknown,
// not absent.
func (f *File) ParseErrorLine() int {
	if f == nil || f.tree == nil {
		return 0
	}
	n := f.tree.RootNode()
	if !n.HasError() {
		return 0
	}
descend:
	for !n.IsError() && !n.IsMissing() {
		for i := range n.ChildCount() {
			if c := n.Child(i); c.HasError() {
				n = c
				continue descend
			}
		}
		break
	}
	return int(n.StartPosition().Row) + 1
}

// DeclOrder returns the anchor rgit emits for each declaration, in source
// order — the same strings Resolve accepts back.
func (f *File) DeclOrder() []string {
	out := make([]string, len(f.idx.order))
	for i, s := range f.idx.order {
		out[i] = s.Qualified
	}
	return out
}

// Declared is one declaration's anchor paired with the extent that names it.
type Declared struct {
	// Anchor is the string Resolve accepts back, exactly as DeclOrder emits it.
	Anchor string

	// Extent is the same byte extent Resolve returns for that anchor.
	Extent Extent

	// Kind is the tree-sitter node kind of the outermost staged node
	// (function_declaration, method_declaration, ...).
	Kind string
}

// DeclExtents returns each declaration's anchor and extent, in source order —
// DeclOrder's own table, keeping the extent DeclOrder drops. A caller that
// wants the lines a symbol occupies needs both halves, and reading them off
// this one index is what stops the anchor and the extent from being resolved
// by two paths that could drift into disagreeing.
func (f *File) DeclExtents() []Declared {
	out := make([]Declared, len(f.idx.order))
	for i, s := range f.idx.order {
		kind := ""
		if s.Decl.Node != nil {
			kind = s.Decl.Node.Kind()
		}
		out[i] = Declared{Anchor: s.Qualified, Extent: s.Full, Kind: kind}
	}
	return out
}

// Resolve maps anchor — a bare or qualified symbol name, an ordinal form
// like "init#2", a gopls-spelled receiver like "(*A).Get", or a pseudo-
// anchor ("@header", "@imports", "@toplevel") — to the byte extent that
// names it in src. lang must be the adapter registered for src's language.
func Resolve(lang Language, src []byte, anchor string) (*Resolution, error) {
	return ResolveContext(context.Background(), lang, src, anchor)
}

// ResolveContext is Resolve that honours ctx cancellation (see OpenContext).
func ResolveContext(ctx context.Context, lang Language, src []byte, anchor string) (*Resolution, error) {
	f, err := OpenContext(ctx, lang, src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Resolve(anchor)
}

// DeclOrder returns the anchor rgit emits for each top-level declaration in
// src, in source order — the same strings Resolve accepts back.
//
// Blob synthesis needs the whole ordered table, not one named anchor: placing
// a new symbol means walking the worktree's declarations outward from it to
// find the nearest sibling that also exists in HEAD. Exported here rather
// than recomputed by the caller so the qualification rules — container
// prefix, bare name, ordinal fallback — have exactly one implementation and
// cannot drift into disagreeing about what an anchor is called.
func DeclOrder(lang Language, src []byte) ([]string, error) {
	return DeclOrderContext(context.Background(), lang, src)
}

// DeclOrderContext is DeclOrder that honours ctx cancellation (see OpenContext).
func DeclOrderContext(ctx context.Context, lang Language, src []byte) ([]string, error) {
	f, err := OpenContext(ctx, lang, src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.DeclOrder(), nil
}

// DeclExtents returns each top-level declaration's anchor and extent in src,
// in source order — DeclOrder's table with the extent kept. Exported for the
// same reason DeclOrder is: the qualification rules, and the extent each
// anchor names, have exactly one implementation to disagree with.
func DeclExtents(lang Language, src []byte) ([]Declared, error) {
	return DeclExtentsContext(context.Background(), lang, src)
}

// DeclExtentsContext is DeclExtents that honours ctx cancellation (see OpenContext).
func DeclExtentsContext(ctx context.Context, lang Language, src []byte) ([]Declared, error) {
	f, err := OpenContext(ctx, lang, src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.DeclExtents(), nil
}

// DeclExtentsWhere is DeclExtents for a caller that wants extents of only some
// declarations: keep sees each one's Anchor and Kind (Extent unset), and only
// those it accepts pay for an extent. The anchors are the same ones
// DeclExtents reports, and an accepted declaration's extent is identical.
func DeclExtentsWhere(lang Language, src []byte, keep func(Declared) bool) ([]Declared, error) {
	tree, err := parseSource(lang, src)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	decls := lang.Declarations(src, tree.RootNode())
	syms := make([]*Symbol, len(decls))
	for i := range decls {
		syms[i] = &Symbol{Decl: decls[i]}
	}
	assignQualifiedNames(syms)

	// Built on the first accepted declaration: a file keep rejects whole
	// costs the parse and nothing more.
	var siblings siblingIndex
	var out []Declared
	for _, s := range syms {
		d := Declared{Anchor: s.Qualified}
		if s.Decl.Node != nil {
			d.Kind = s.Decl.Node.Kind()
		}
		if !keep(d) {
			continue
		}
		if siblings == nil {
			siblings = indexSiblings(tree.RootNode(), decls)
		}
		d.Extent = declFullExtent(lang, src, s.Decl, siblings)
		out = append(out, d)
	}
	return out, nil
}

// parserFree holds idle *ts.Parser values per distinct *ts.Language. A
// *ts.Parser is not safe for concurrent use, so find's parallel file walk
// needs one in-flight parser per worker. go-tree-sitter frees a parser's C
// memory only on Close, so a sync.Pool (which drops entries on GC without
// closing them) would leak; this free list never evicts and stays bounded
// by the number of concurrent workers.
//
// Keyed by *ts.Language: TSLanguage() returns the one compiled grammar
// handle each adapter caches, so pointer identity is "the same grammar".
var (
	parserFreeMu sync.Mutex
	parserFree   = map[*ts.Language][]*ts.Parser{}
)

// IsOrdinal reports whether the anchor resolved through a positional Bare#N
// suffix, as opposed to a declaration whose own name ends in #N (an HTML
// tag#id).
func (r *Resolution) IsOrdinal() bool {
	_, _, ok := ParseOrdinal(r.Anchor)
	return ok && r.SameName > 1
}

// parseDeadline bounds one file's parse as a backstop: the cgo parse reads no
// context, so a loop nothing else catches would otherwise never return.
var parseDeadline = 10 * time.Second

var (
	errParseStalled  = errors.New("parse stalled in error recovery")
	errParseDeadline = errors.New("parse exceeded its deadline")
)

type parseStopped struct {
	err error
}

func (e parseStopped) Error() string { return e.err.Error() }
func (e parseStopped) Unwrap() error { return e.err }
func (e parseStopped) Timeout() bool { return true }

// maxStalledSteps is how many parser steps may pass without reaching a new
// byte. tree-sitter's error recovery can cycle at end of input, inserting a
// zero-width missing token, reducing, and failing again with no progress
// (tree-sitter-zsh on an unterminated command substitution after a raw
// string); a legitimate parse reduces at most its stack depth between bytes.
// tree-sitter's balance pass after the parse reports no position, one
// callback per about 27 bytes at the densest, so the allowance grows with the
// input (HasError is not set on the end-of-input cycle, so it cannot gate).
const maxStalledSteps = 2000

// parseSource parses src with a recycled parser for lang.
//
// oldTree is always nil (no caller here does incremental reparsing), so
// reusing a parser across unrelated src buffers is safe without an
// intervening Parser.Reset(): Parse(text, nil) always parses text from
// scratch, regardless of what the same parser instance parsed before.
func parseSource(lang Language, src []byte) (*ts.Tree, error) {
	tsLang := lang.TSLanguage()
	parser, err := takeParser(lang, tsLang)
	if err != nil {
		return nil, err
	}
	safe := ctypeSafe(lang, maskInvalidUTF8(src))
	deadline := time.Now().Add(parseDeadline)
	var furthest uint32
	stalled := 0
	var stopped error
	tree := parser.ParseWithOptions(func(offset int, _ ts.Point) []byte {
		if offset >= len(safe) {
			return nil
		}
		return safe[offset:]
	}, nil, &ts.ParseOptions{ProgressCallback: func(st ts.ParseState) bool {
		if st.CurrentByteOffset > furthest {
			furthest, stalled = st.CurrentByteOffset, 0
		} else {
			stalled++
		}
		if stalled > maxStalledSteps+len(safe)/8 {
			stopped = errParseStalled
		} else if time.Now().After(deadline) {
			stopped = errParseDeadline
		}
		return stopped != nil
	}})
	if tree == nil {
		parser.Reset()
	}
	parserFreeMu.Lock()
	parserFree[tsLang] = append(parserFree[tsLang], parser)
	parserFreeMu.Unlock()
	if tree == nil {
		if stopped != nil {
			return nil, fmt.Errorf("resolve: %s: %w", lang.Name(), parseStopped{err: stopped})
		}
		return nil, fmt.Errorf("resolve: %s: parse produced no tree", lang.Name())
	}
	return tree, nil
}

func takeParser(lang Language, tsLang *ts.Language) (*ts.Parser, error) {
	parserFreeMu.Lock()
	if free := parserFree[tsLang]; len(free) > 0 {
		p := free[len(free)-1]
		parserFree[tsLang] = free[:len(free)-1]
		parserFreeMu.Unlock()
		return p, nil
	}
	parserFreeMu.Unlock()
	p := ts.NewParser()
	if err := p.SetLanguage(tsLang); err != nil {
		p.Close()
		return nil, fmt.Errorf("resolve: set language %s: %w", lang.Name(), err)
	}
	return p, nil
}

// maskInvalidUTF8 hides every byte that is not valid UTF-8 from the parser.
// tree-sitter-tsx's scanner and lexer cycle on an invalid byte after an
// unterminated construct (the lexer reports it as character -1, which error
// recovery re-reads forever). The filler keeps every byte offset, and names
// are read from the caller's src, so only the parser sees it.
func maskInvalidUTF8(src []byte) []byte {
	if utf8.Valid(src) {
		return src
	}
	out := slices.Clone(src)
	for i := 0; i < len(out); {
		r, n := utf8.DecodeRune(out[i:])
		if r == utf8.RuneError && n == 1 {
			out[i] = '_'
		}
		i += n
	}
	return out
}

// ctypeSafe hides from the markdown, bash, and zsh scanners every non-ASCII
// rune that directly follows an ASCII digit, '{', or '.': those scanners pass
// that code point to C's isdigit, whose table lookup reads out of bounds and
// segfaults for a large one. The filler keeps every byte offset, and names
// are read from the caller's src, so only the parser sees it.
// shortcut: a guard around third-party C, drop it once each grammar's scanner
// checks digits as ASCII (markdown fixed this upstream after v0.5.1, the last
// release with a Go module; the vendored v0.5.1 scanner still calls isdigit).
func ctypeSafe(lang Language, src []byte) []byte {
	switch lang.Name() {
	case "markdown", "shell", "zsh":
	default:
		return src
	}
	var out []byte
	for i := 1; i < len(src); i++ {
		if src[i] < utf8.RuneSelf || !isDigitBraceOrDot(src[i-1]) {
			continue
		}
		if out == nil {
			out = slices.Clone(src)
		}
		_, n := utf8.DecodeRune(src[i:])
		for j := i; j < i+n; j++ {
			out[j] = '_'
		}
		i += n - 1
	}
	if out == nil {
		return src
	}
	return out
}

func isDigitBraceOrDot(b byte) bool {
	return (b >= '0' && b <= '9') || b == '{' || b == '.'
}

func isPseudoAnchor(anchor string) bool {
	switch anchor {
	case "@header", "@imports", "@toplevel":
		return true
	}
	return false
}

func resolvePseudo(lang Language, src []byte, root *ts.Node, idx *index, anchor string) (*Resolution, error) {
	var (
		ext Extent
		ok  bool
	)
	switch anchor {
	case "@header":
		// Bounded by where @imports or @toplevel starts, so @header cannot
		// claim leading comments belonging to imports or to a top-level
		// declaration.
		limit := ^uint(0)
		if tl, found := toplevelExtent(lang, src, root, idx); found {
			limit = tl.Start
		}
		if imp, found := importsExtent(lang, src, root); found && imp.Start < limit {
			limit = imp.Start
		}
		ext, ok = headerExtent(lang, root, limit)
	case "@imports":
		ext, ok = importsExtent(lang, src, root)
	case "@toplevel":
		ext, ok = toplevelExtent(lang, src, root, idx)
	}
	if !ok {
		return nil, &ResolveError{Code: exitcode.AnchorUnresolvable, Anchor: anchor}
	}
	return &Resolution{Extent: ext, Anchor: anchor, Pseudo: true}, nil
}

// EnclosingName is the name of the declaration that encloses r: Enclosing when the adapter
// sets one, else Container.
func (r *Resolution) EnclosingName() string {
	if r.Enclosing != "" {
		return r.Enclosing
	}
	return r.Container
}
