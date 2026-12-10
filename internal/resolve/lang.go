// Package resolve maps a symbol anchor to a byte extent in a source file.
//
// Tree-sitter is the primary resolver and always produces the extent that gets
// staged; a language server, when reachable, only verifies it. Extents are byte
// offsets rather than line numbers because line-based ranges are exactly the
// fragility symbol anchors exist to avoid.
package resolve

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	ts "github.com/tree-sitter/go-tree-sitter"
)

// Extent is a half-open byte range [Start, End) in a source file.
type Extent struct {
	Start uint
	End   uint
}

// Declaration is one addressable top-level entity, as reported by a grammar
// adapter. It carries the outermost node — for an exported TypeScript function
// that is the export_statement, and for a decorated Python function the
// decorated_definition — because a caller naming that symbol means the whole
// statement, not the declaration buried inside it.
//
// Doc-comment attribution, ordinals, and the bare/qualified name indexes are
// computed by the core resolver, not by adapters, so the blank-line rule cannot
// drift between languages.
type Declaration struct {
	// Node is the outermost node whose extent is staged.
	Node *ts.Node

	// Lead, when set, is an earlier sibling where the extent starts instead
	// of Node's own start (TypeScript overload signatures preceding their
	// implementation). Doc-comment attribution runs from Lead.
	Lead *ts.Node

	// Bare is the unqualified name, e.g. "Get".
	Bare string

	// Container qualifies Bare when the language nests the symbol, e.g. the
	// receiver type "A" for Go's (a *A) Get. Empty when there is none.
	Container string

	// Enclosing is the name of the declaration that really encloses this one when that is not
	// Container -- Rust's impl members qualify by the type ("Config::new") but sit inside the
	// block "impl Config", which is what an insertion must find. Empty when Container is the
	// enclosing declaration.
	Enclosing string

	// NameNode, when set, is where the declaration-only extent starts
	// instead of Node's own start. It exists for a declaration whose name
	// sits inside a larger staged node: CSS indexes one anchor per selector
	// in a grouped rule, all staging the same rule_set, and
	// vscode-css-language-server ranges each of those from its own
	// selector's line rather than the rule's. Without this the cross-check
	// read that as a real extent disagreement on every group member.
	//
	// Only the compared extent moves; Node still decides what gets staged,
	// the same division declOnlyEndTrimmer already draws. Nil for every
	// declaration whose name starts where its node does.
	NameNode *ts.Node

	// Sep overrides containerQualified's (index.go) default "." join
	// between Container and Bare, for the rare adapter whose own
	// qualified-name convention is not a dot. CSS Nesting is the one case:
	// nesting flattens via the descendant combinator, a literal space
	// (`.parent { .child {} }` means what `.parent .child { }` means), so a
	// dot-joined qualifier ("parent.child") would not correspond to
	// anything a CSS author could paste back into a stylesheet, unlike
	// every other adapter's own dot-joined convention (Go/TypeScript/Python
	// member access, TOML's and SQL's own dotted-path syntax). Empty (the
	// zero value every other adapter already leaves it at) keeps today's
	// "." unchanged.
	Sep string
}

// Grammar identifies the language: its name, the file suffixes it claims and its compiled grammar.
type Grammar interface {
	// Name is the identifier used in diagnostics and language-server routing,
	// e.g. "go", "typescript", "python".
	Name() string

	// Extensions lists the file suffixes this grammar claims, including the
	// leading dot.
	Extensions() []string

	// TSLanguage returns the compiled grammar.
	TSLanguage() *ts.Language
}

// Structure reads the syntax tree: comments, declarations, imports and headers.
type Structure interface {
	// IsComment reports whether a node kind is a comment, for doc attribution.
	IsComment(kind string) bool

	// Declarations returns every addressable top-level declaration in source
	// order. Nodes that own no symbol are omitted; the core resolver reports
	// their hunks as unanchorable.
	Declarations(src []byte, root *ts.Node) []Declaration

	// ImportKinds lists the node kinds @imports spans. It is a list, not a
	// single kind, because Go emits one import_declaration while TypeScript
	// and Python emit one node per import and Python distinguishes
	// import_statement from import_from_statement.
	//
	// This is a fallback, not the only mechanism: a Language whose import
	// statement is not identifiable by node kind alone (shell's `source
	// f.sh` is an ordinary "command" node, the same kind as every other
	// command) should instead implement ImportMatcher, which importsExtent
	// consults first.
	//
	// nil is a legitimate answer for a grammar with no import concept at
	// all, not merely one absent from a particular file -- defaultLanguage
	// (lang_default.go) supplies exactly that for every adapter that has
	// nothing more specific to say.
	ImportKinds() []string

	// HeaderKinds lists the node kinds belonging to @header — shebang,
	// build tags, copyright, package clause.
	HeaderKinds() []string
}

// Layout describes how declarations sit in the text around them.
type Layout interface {
	// OwnsTrailingSeparator reports whether lang's own formatting convention
	// deterministically inserts exactly one blank line after @header or
	// @imports, so that blank line is as much part of the region as its own
	// trailing newline (ExtendThroughOwnedSeparator, pseudo.go). gofmt is
	// the only formatter among this resolver's languages that makes this
	// guarantee unconditionally; every other adapter must answer false
	// explicitly, with a comment giving the reason, rather than falling
	// through to it by default.
	OwnsTrailingSeparator() bool

	// MembersSitFlush reports whether lang's own convention keeps sibling
	// container members (struct fields, interface methods, class methods)
	// adjacent with no blank line between them, so a newly spliced-in member
	// (classify.go's escalateToContainer) is inserted flush rather than with
	// blank-line padding. Every adapter must give this a considered answer
	// rather than defaulting to false.
	MembersSitFlush() bool

	// AllowsRawHeadingFallback reports whether an anchor that fails to
	// resolve as a slug should be retried as raw heading text
	// (rawHeadingFallback, index.go) -- true only for markdown, where a
	// caller may paste a heading's own title rather than rgit's emitted
	// slug. defaultLanguage (lang_default.go) answers false for every
	// adapter that does not override it.
	AllowsRawHeadingFallback() bool

	// FlatContainer reports true when Declaration.Container is not an
	// ancestor's name and must never be resolved as one. defaultLanguage
	// answers false; only an adapter whose Container is a formatting
	// device rather than real containment overrides it.
	FlatContainer() bool
}

// Language adapts one tree-sitter grammar. An implementation reports which
// nodes are addressable and how they are named; it does not compute extents.
type Language interface {
	Grammar
	Structure
	Layout
}

// StructuredDataLanguage marks a format `rgit commit`'s symbol-splice guard
// must refuse a FILE:SYMBOL anchor against: JSON, YAML and TOML grammars do
// not always agree with where a spliced extent belongs, and no compiler
// downstream catches the malformed blob -- it lands in HEAD looking like a
// normal commit (the refusal lives in refuseStructuredDataAnchors).
// Naming the path instead is unaffected.
//
// Absence means no, the same default ImportMatcher uses.
type StructuredDataLanguage interface {
	// StructuredData reports whether this adapter's format is guarded.
	StructuredData() bool
}

// IsStructuredData reports whether lang implements StructuredDataLanguage
// and answers true -- the one test refuseStructuredDataAnchors applies to
// every FILE:SYMBOL anchor before staging it.
func IsStructuredData(lang Language) bool {
	sd, ok := lang.(StructuredDataLanguage)
	return ok && sd.StructuredData()
}

// ImportMatcher is an optional refinement of Language for a grammar whose
// import statement cannot be identified by node kind alone. Shell's `source
// f.sh` (or `. f.sh`) parses as an ordinary "command" node — the same kind
// every other command in the script uses — distinguished only by its own
// command name, so ImportKinds cannot describe it: returning "command" would
// make @imports span nearly every line of a script, silently.
//
// importsExtent (pseudo.go) type-asserts for this and consults it first when
// present; a Language that does not implement it falls back to ImportKinds,
// so Go, TypeScript and Python — none of which need per-node text
// inspection to recognize an import — never take this path.
type ImportMatcher interface {
	// IsImport reports whether n, one of root's own named children, is an
	// import. src is the whole file, passed for the same reason
	// Declarations already takes it: a tree-sitter Node carries no source
	// text of its own to read without it.
	IsImport(src []byte, n *ts.Node) bool
}

// nodeText is n's own source text.
func nodeText(src []byte, n *ts.Node) string {
	return string(src[n.StartByte():n.EndByte()])
}

// stripQuotes strips text's own surrounding quote byte -- a best-effort
// unwrap of a quoted key's source text, not full string-escape decoding,
// shared by lang_yaml.go's yamlKeyName (double_quote_scalar/
// single_quote_scalar) and lang_toml.go's tomlKeyName (quoted_key): both
// read a quoted key's full node text, including its delimiters, and only
// need the same one-byte-off-each-end trim. ok=false means text is too
// short to have both an opening and a closing quote to strip -- callers
// treat that as unaddressable rather than fabricating a name. An empty
// inner ("") is also ok=false: no anchor can name it.
func stripQuotes(text string) (string, bool) {
	if len(text) < 2 {
		return "", false
	}
	inner := text[1 : len(text)-1]
	return inner, inner != ""
}

// namedDecl builds a Declaration staged as extent but named from nameHost's
// "name" field. The two nodes differ whenever a grammar wraps the thing that
// carries the name -- a TypeScript export_statement around a function, a
// Python decorated_definition around a def -- and every adapter needs that
// same rule, so it lives here rather than once per grammar. Pass the same
// node twice when nothing wraps it.
func namedDecl(src []byte, extent, nameHost *ts.Node) (Declaration, bool) {
	name := nameHost.ChildByFieldName("name")
	if name == nil {
		return Declaration{}, false
	}
	return Declaration{Node: extent, Bare: nodeText(src, name)}, true
}

// registered holds every adapter, keyed by file extension. Registration is
// lazy so callers pay for grammar construction only when the resolver is
// first used.
var (
	registered   = map[string]Language{}
	registerOnce sync.Once
)

func registerLanguages() {
	register(newCSSLanguage())
	register(newGoLanguage())
	register(newHTMLLanguage())
	register(newJSONLanguage())
	register(newJSONCLanguage())
	register(newJSON5Language())
	register(newMarkdownLanguage())
	register(newPythonLanguage())
	register(newRustLanguage())
	register(newSCSSLanguage())
	register(newShellLanguage())
	register(newTOMLLanguage())
	register(newTypeScriptLanguage())
	register(newTSXLanguage())
	register(newYAMLLanguage())
	register(newZshLanguage())
	registerSQLLanguage()
}

func ensureLanguagesRegistered() {
	registerOnce.Do(registerLanguages)
}

// register claims each of l's extensions. It panics on a duplicate claim,
// which can only be a programming error: two grammars fighting over one
// extension would make resolution depend on registration order.
func register(l Language) {
	for _, ext := range l.Extensions() {
		if prior, dup := registered[ext]; dup {
			panic("resolve: " + ext + " claimed by both " + prior.Name() + " and " + l.Name())
		}
		registered[ext] = l
	}
}

// ForExtension returns the adapter claiming ext (including the leading dot).
// A false result means the language is unsupported, which callers report as
// exit 9 — not an error, since naming the path still works.
func ForExtension(ext string) (Language, bool) { //nolint:ireturn // selects one of a dozen registered grammar adapters at runtime by extension
	ensureLanguagesRegistered()
	l, ok := registered[ext]
	return l, ok
}

// ForExtensionFolding returns the adapter claiming ext. It preserves exact
// lookup first and only folds case when the caller explicitly requests it.
func ForExtensionFolding(ext string, fold bool) (Language, bool) { //nolint:ireturn // selects one of a dozen registered grammar adapters at runtime by extension
	if l, ok := ForExtension(ext); ok {
		return l, true
	}
	if fold {
		l, ok := ForExtension(strings.ToLower(ext))
		return l, ok
	}
	return nil, false
}

// buildTagGated answers "was I compiled in only because a build tag
// selected me" -- only sqlLanguage does (lang_sql.go's rgit_sql tag).
//
// Optional rather than a required Language method, unlike
// OwnsTrailingSeparator and MembersSitFlush: forgetting those corrupts what
// an adapter resolves, while forgetting this one only describes a gated
// adapter as unconditionally present in a `rgit languages` listing.
type buildTagGated interface {
	buildTagGated() bool
}

// LanguageInfo describes one registered adapter for a caller listing what
// this build supports -- `rgit languages`. Deliberately the minimal
// read-only projection: no *Language, no grammar handle, nothing that would
// let a caller resolve anchors through this seam instead of the real one.
type LanguageInfo struct {
	// Name is the same string Language.Name reports for this adapter --
	// "go", "css", "typescript", etc.
	Name string

	// Extensions is every file suffix this adapter claims, including the
	// leading dot, in the same order Language.Extensions reports it.
	Extensions []string

	// Gated is true when this adapter was compiled in only because a build
	// tag selected it (buildTagGated above) -- currently true for "sql"
	// alone. A build with the tag omitted has no registry entry for a gated
	// language to begin with, so there is nothing for Languages to report
	// about it at all: Gated is never a way to discover an *absent*
	// language, only to explain why a *present* one might not be in every
	// build.
	Gated bool
}

// Languages lists every adapter registered in this build, one entry per
// distinct language rather than per extension -- .ts/.mts/.cts all report
// as the single "typescript" entry, with Extensions holding all three, the
// same de-duplication ForExtension's own multi-extension registration
// already implies. Sorted by Name so a listing is stable across runs,
// matching every other sorted listing this resolver produces (sortResults,
// internal/synth's own stage.go).
func Languages() []LanguageInfo {
	ensureLanguagesRegistered()
	seen := map[string]bool{}
	var out []LanguageInfo
	for _, l := range registered {
		name := l.Name()
		if seen[name] {
			continue
		}
		seen[name] = true
		g, _ := l.(buildTagGated)
		out = append(out, LanguageInfo{
			Name:       name,
			Extensions: append([]string(nil), l.Extensions()...),
			Gated:      g != nil && g.buildTagGated(),
		})
	}
	slices.SortFunc(out, func(a, b LanguageInfo) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// shebangExtension maps a shebang's own interpreter name to the file
// extension whose adapter should resolve it. Deliberately conservative and
// short: bash and (POSIX) sh both go to the shell grammar; python3 and
// python go to Python, which needs no special-casing of its own to accept
// a shebang arriving via a path with no ".py" suffix -- HeaderKinds already
// treats a shebang as an ordinary "comment" node regardless of how the
// adapter was looked up (lang_python.go).
//
// zsh routes to its own grammar (.zsh), never to the Bash one, which
// mis-parses zsh-only syntax (lang_zsh.go). Every other interpreter -- perl, ruby, node, a project's own wrapper
// script -- is left unmapped for the same reason: guessing wrong is worse
// than the plain "no grammar registered" a caller already handles.
var shebangExtension = map[string]string{
	"bash": ".sh",
	"sh":   ".sh",
	"zsh":  ".zsh",

	"python3": ".py",
	"python":  ".py",

	// The whole Node/TypeScript ecosystem routes to the TypeScript adapter
	// (.ts), never a new grammar: tree-sitter-typescript's own dialect
	// already parses plain JS as a subset, and none of these interpreters
	// is a JSX runner specifically -- a real ".tsx"/".jsx" file already
	// carries its own extension and never reaches shebang sniffing at all.
	"node":    ".ts",
	"nodejs":  ".ts",
	"tsx":     ".ts",
	"ts-node": ".ts",
	"bun":     ".ts",
	"deno":    ".ts",
}

// ForPathFolding returns the adapter for path: ForExtensionFolding's result
// first, falling back to sniffing content's first line for a "#!"
// interpreter (shebangExtension) only when the extension yields nothing.
// fold applies to the extension lookup alone; shebang lookup is never
// folded.
//
// content is whatever the caller already has -- this never reads a file, and
// looks at nothing past the first line, so a caller that peeked only a
// bounded prefix gets the same answer a full read would have given. content
// may be nil (the path exists only in HEAD), in which case this behaves
// exactly like ForExtensionFolding.
func ForPathFolding(path string, content []byte, fold bool) (Language, bool) { //nolint:ireturn // selects one of a dozen registered grammar adapters at runtime by extension or content sniff
	if l, ok := ForExtensionFolding(filepath.Ext(path), fold); ok {
		return l, true
	}
	interp, ok := shebangInterpreter(content)
	if !ok {
		return nil, false
	}
	ext, ok := shebangExtensionLookup(interp)
	if !ok {
		return nil, false
	}
	return ForExtension(ext)
}

// shebangExtensionLookup keeps the interpreter table exact by default, then
// recognizes versions only for runtimes whose mapped family is unambiguous.
// Python 2 is intentionally excluded: accepting every numeric Python suffix
// would route its syntax to the Python 3 grammar.
func shebangExtensionLookup(interp string) (string, bool) {
	if ext, ok := shebangExtension[interp]; ok {
		return ext, true
	}

	if strings.HasPrefix(interp, "python3") && versionSuffix(interp[len("python3"):], true) {
		return shebangExtension["python3"], true
	}
	for _, family := range []string{"node", "bun"} {
		if strings.HasPrefix(interp, family) && versionSuffix(interp[len(family):], false) {
			return shebangExtension[family], true
		}
	}
	return "", false
}

func versionSuffix(suffix string, dottedOnly bool) bool {
	if suffix == "" {
		return false
	}
	if dottedOnly && suffix[0] != '.' {
		return false
	}
	if dottedOnly {
		suffix = suffix[1:]
	}
	if !dottedOnly && suffix[0] == '-' {
		return false
	}
	for part := range strings.SplitSeq(suffix, ".") {
		if part == "" {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// shebangInterpreter reads the interpreter name off content's own first
// line, or reports ok=false when that line is not a shebang at all -- an
// ordinary leading "# comment" is the most common false start, and only a
// line starting with the literal two bytes "#!" is considered.
//
// "/usr/bin/env NAME" unwraps to NAME, as does "-S NAME" (env's
// split-the-rest flag, needed for a NAME taking its own flags:
// "#!/usr/bin/env -S node --import tsx"). Only -S is recognized; any other
// env flag before NAME is left unmapped rather than guessed at.
//
// "npx NAME" and "bunx NAME" unwrap once more, to NAME: both are package
// runners, not interpreters ("#!/usr/bin/env npx tsx" is TypeScript). A bare
// npx/bunx stays unmapped. "bun" needs no unwrap -- it is a real JS/TS
// runtime, mapped directly in shebangExtension, and a trailing subcommand
// ("bun run") is never looked at.
func shebangInterpreter(content []byte) (string, bool) {
	line := content
	if i := bytes.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	line = bytes.TrimRight(line, "\r")
	if !bytes.HasPrefix(line, []byte("#!")) {
		return "", false
	}
	fields := strings.Fields(string(line[2:]))
	if len(fields) == 0 {
		return "", false
	}

	i := 0
	interp := filepath.Base(fields[i])
	if interp == "env" && len(fields) > i+1 {
		i++
		if fields[i] == "-S" && len(fields) > i+1 {
			i++
		}
		interp = filepath.Base(fields[i])
	}
	if (interp == "npx" || interp == "bunx") && len(fields) > i+1 {
		interp = filepath.Base(fields[i+1])
	}
	if strings.HasSuffix(strings.ToLower(interp), ".exe") {
		interp = interp[:len(interp)-len(".exe")]
	}
	return interp, true
}

// ShebangPeekBytes bounds how much of a candidate file peekShebangLine will
// ever read, and is the bound callers use when sampling a HEAD blob for an
// extensionless path whose worktree copy is absent. A real interpreter line
// is always short, so this is generous headroom for one, not an attempt to
// capture more.
const ShebangPeekBytes = 256

// peekShebangLine reads at most ShebangPeekBytes from the worktree file at
// relPath and returns its first line, for ForPath's shebang fallback. exists
// is false when no worktree copy exists; peeked is false when the copy exists
// but cannot provide a non-empty opening line. Callers degrade to whatever
// they did before shebang sniffing existed -- extension lookup is unaffected
// either way, since it never calls this at all.
//
// The bounded read is deliberate and shared by every caller: a binary file,
// or one with no newline in its opening bytes, must never be read in full
// just to learn it has no shebang. This is the one place that logic lives;
// internal/synth and internal/diff both reach it through
// LanguageForPathFolding rather than each reading their own prefix.
func peekShebangLine(rootDir, relPath string) (line []byte, exists, peeked bool) {
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, false, false
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			line = nil
			exists = false
			peeked = false
		}
	}()

	f, err := root.Open(relPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, false
		}
		return nil, true, false
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			line = nil
			exists = false
			peeked = false
		}
	}()

	raw, err := bufio.NewReader(io.LimitReader(f, ShebangPeekBytes)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		// Running out of bytes within the peek window (or the whole file,
		// for one shorter than ShebangPeekBytes) is expected and not an
		// error worth reporting -- io.EOF is exactly what ReadString
		// returns for both. Anything else (relPath naming a directory,
		// whose Open succeeds but whose Read does not, and other genuine
		// I/O failures) means relPath cannot be trusted the same way a
		// failed root.Open above cannot.
		return nil, true, false
	}
	if len(raw) == 0 {
		// Nothing was actually read -- an empty file, most commonly.
		// Reporting ok=true here would let a zero-byte read look
		// identical to a genuine (if shebang-less) first line to every
		// caller that only checks the bool.
		return nil, true, false
	}
	return []byte(raw), true, true
}

// HeadShebangSample supplies a bounded sample of the content whose grammar
// should be selected. Callers pass the same side they will resolve against
// (worktree, HEAD, a revision, a diff endpoint); this package does not pick
// a source of its own. It is a callback rather than a gitx dependency so
// resolve stays independent of the git execution layer.
type HeadShebangSample func() (sample []byte, exists bool, err error)

// WorktreeShebangSample peeks the worktree copy of relPath for a shebang
// line. Commands that actually read the worktree (commit, blame's default,
// languages --in-repo) pass this first in FirstShebangSample.
func WorktreeShebangSample(root, relPath string) HeadShebangSample {
	return func() ([]byte, bool, error) {
		line, exists, peeked := peekShebangLine(root, relPath)
		if peeked {
			return line, true, nil
		}
		return nil, exists, nil
	}
}

// FirstShebangSample returns the first sample that exists, or the first
// error. A missing side falls through so revision and diff-side selection
// share one provider instead of each reimplementing worktree-then-HEAD.
func FirstShebangSample(samples ...HeadShebangSample) HeadShebangSample {
	return func() ([]byte, bool, error) {
		for _, s := range samples {
			if s == nil {
				continue
			}
			line, exists, err := s()
			if err != nil || exists {
				return line, exists, err
			}
		}
		return nil, false, nil
	}
}

// LanguageForPathFolding resolves relPath's language from its extension,
// then a bounded shebang peek of sample. When sample is nil the worktree
// copy is peeked, matching commands that list untracked files with no
// other source. When sample is set it is the only content consulted --
// an existing worktree copy does not override a historical blob.
// Extension lookup never calls the sample, and fold applies to the
// extension alone -- relPath stays unchanged and shebang lookup is never
// folded.
//
// peeked reports whether a source was actually found and inspected,
// independent of ok: a source with no shebang or an unmapped interpreter
// still has peeked=true.
func LanguageForPathFolding(root, relPath string, fold bool, sample HeadShebangSample) (lang Language, ok, peeked bool, err error) { //nolint:ireturn // selects one of a dozen registered grammar adapters at runtime by extension or content sniff
	if lang, ok := ForExtensionFolding(filepath.Ext(relPath), fold); ok {
		return lang, true, false, nil
	}
	if sample == nil {
		sample = WorktreeShebangSample(root, relPath)
	}
	line, exists, err := sample()
	if err != nil {
		return nil, false, false, err
	}
	if !exists {
		return nil, false, false, nil
	}
	if len(line) == 0 {
		return nil, false, false, nil
	}
	lang, ok = ForPathFolding(relPath, line, fold)
	return lang, ok, true, nil
}
