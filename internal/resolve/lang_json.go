package resolve

import ts "github.com/tree-sitter/go-tree-sitter"

// jsonLanguage adapts the tree-sitter JSON grammar.
//
// Unlike CSS or YAML, JSON's grammar does declare real fields: a "pair"
// node's "key" and "value" children are addressable by ChildByFieldName --
// so, unusually among this resolver's adapters, jsonKeyName and
// objectDeclarations below read fields rather than scanning by position.
type jsonLanguage struct {
	defaultLanguage
	lang *ts.Language
}

func newJSONLanguage() *jsonLanguage {
	return &jsonLanguage{lang: jsonGrammar()}
}

func (j *jsonLanguage) Name() string { return "json" }

func (j *jsonLanguage) Extensions() []string { return []string{".json"} }

func (j *jsonLanguage) TSLanguage() *ts.Language { return j.lang }

// StructuredData is true: `rgit commit` refuses a FILE:SYMBOL anchor
// against JSON (StructuredDataLanguage's own doc comment, lang.go).
func (j *jsonLanguage) StructuredData() bool { return true }

// IsComment is unconditionally false: JSON has no comment syntax at all,
// unlike every other adapter in this resolver.
func (j *jsonLanguage) IsComment(string) bool { return false }

// HeaderKinds returns nil: with no comment syntax, there is nothing @header
// could ever claim -- JSON has no shebang, license-comment convention, or
// package-clause equivalent either. headerExtent's own walk over
// HeaderKinds() finds nothing regardless, but returning nil here says so
// directly rather than leaving a reader to infer it from an empty result.
func (j *jsonLanguage) HeaderKinds() []string { return nil }

// ImportKinds is inherited from defaultLanguage for the same reason: JSON
// has no include/import directive of any kind, the same
// degraded-but-not-an-error answer Markdown, YAML, and TOML also give.

// OwnsTrailingSeparator is false: HeaderKinds is already nil, so @header
// never matches anything for JSON and this is unreached in practice.
// Answered explicitly anyway rather than left to fall through a switch by
// omission.
func (j *jsonLanguage) OwnsTrailingSeparator() bool { return false }

// MembersSitFlush is false: JSON has no formatting convention -- deterministic
// or otherwise -- for blank lines between object members at all; authored
// JSON essentially never carries one either way, so there is no tool-backed
// convention to match the way there is for Go and TypeScript, the same "no
// convention to match" default YAML and Python (for their own, different
// reasons) also land on.
func (j *jsonLanguage) MembersSitFlush() bool { return false }

// AllowsRawHeadingFallback is inherited from defaultLanguage: JSON has no
// heading concept for the fallback to apply to.

// Declarations addresses a top-level object's own key paths,
// container-qualified one level in for a nested object -- the same
// nearest-ancestor-only rule lang_yaml.go's mappingDeclarations already
// uses, chosen for the same reason: Declaration carries one Container
// field, not a path.
//
// A document whose root value is not an object -- a bare array or scalar,
// both legal top-level JSON -- has no key to address at all and returns
// nil, the same refusal lang_yaml.go gives a document with no top-level
// mapping. Most real JSON `rgit` runs against in practice (`package.json`,
// tsconfig, lockfiles) wants whole-path staging regardless
// (docs/ANCHORS.md) -- this adapter exists for the config-file case where a
// single nested key is the unit that actually changes, not to make every
// JSON file's breadth individually addressable.
func (j *jsonLanguage) Declarations(src []byte, root *ts.Node) []Declaration {
	value := topValue(root)
	if value == nil || value.Kind() != "object" {
		return nil
	}
	return objectDeclarations(value, "", src)
}

// topValue returns document's own value: the first named child that is not a
// comment. JSONC puts comments ahead of the value, and a comment is a
// named child of document the same as the value is.
func topValue(root *ts.Node) *ts.Node {
	for _, child := range namedChildren(root) {
		if child.Kind() != "comment" {
			return &child
		}
	}
	return nil
}

// objectDeclarations walks object's own "pair" children. A pair whose value
// is itself an "object" recurses one level, qualified by container -- the
// pair's own bare key. A pair whose value is an "array" is not descended
// into: an array element has no name of its own to address it by, the same
// reasoning lang_yaml.go's block_sequence_item is left unaddressable for.
func objectDeclarations(object *ts.Node, container string, src []byte) []Declaration {
	var out []Declaration
	appendObjectDeclarations(&out, object, container, src)
	return out
}

func appendObjectDeclarations(out *[]Declaration, object *ts.Node, container string, src []byte) {
	for _, child := range namedChildren(object) {
		pair := child
		if pair.Kind() != "pair" {
			continue
		}
		bare, ok := jsonKeyName(src, pair.ChildByFieldName("key"))
		if !ok {
			continue
		}
		*out = append(*out, Declaration{Node: &pair, Bare: bare, Container: container})
		if value := pair.ChildByFieldName("value"); value != nil && value.Kind() == "object" {
			appendObjectDeclarations(out, value, bare, src)
		}
	}
}

// jsonKeyName reads a pair's own "key" field -- always a "string" node, the
// only key shape JSON's grammar permits -- as a bare name. An escaped key
// splits into several children (string_content, escape_sequence, ...), so
// the name is the quoted node's inner text, the same stripQuotes YAML and
// JSON5 already use, not the first child. An empty string key (`""`) is
// left unaddressable rather than resolved to an empty Bare.
func jsonKeyName(src []byte, key *ts.Node) (string, bool) {
	if key == nil || key.Kind() != "string" {
		return "", false
	}
	return stripQuotes(nodeText(src, key))
}
