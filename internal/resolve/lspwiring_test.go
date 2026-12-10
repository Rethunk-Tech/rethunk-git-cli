package resolve

import (
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsp"
	"go.lsp.dev/protocol"
)

// TestServerLanguages_HaveLanguageKindMapping guards the seam between two of
// the three places a language's LSP wiring is encoded (AGENTS.md's delegation
// boundary): an adapter here in internal/resolve, internal/lsp/servers.go's
// servers map (keyed by Language.Name()), and internal/lsp/client.go's
// LanguageKindForName (keyed by file extension, then language name). This test asserts every
// servers-map language also has a working didOpen languageId, so a newly
// added server entry with no matching LanguageKindForName case fails here
// instead of degrading silently at runtime (client.go's DocumentSymbols).
//
// This lives in package resolve, not lsp, because it needs Languages()'s own
// name -> extensions table as the source of which extensions to try per
// server-catalog language name, and a hand-written second copy of that table
// here would just be the same drift this guard exists to catch.
// internal/lsp cannot import internal/resolve for this instead (resolve
// already imports lsp, for CrossCheckExtents' own Dial call, so the reverse
// import would cycle) -- resolve is the one package that can see both sides
// of the seam.
func TestServerLanguages_HaveLanguageKindMapping(t *testing.T) {
	t.Parallel()

	extsByName := map[string][]string{}
	for _, info := range Languages() {
		extsByName[info.Name] = info.Extensions
	}

	for _, server := range lsp.Servers() {
		for _, name := range server.Languages {
			exts, ok := extsByName[name]
			if !ok {
				t.Errorf("servers catalog (bin %q) names language %q, which Languages() has no adapter for", server.Bin, name)
				continue
			}

			for _, ext := range exts {
				kind, ok := lsp.LanguageKindForName(name, "fixture"+ext)
				if !ok {
					t.Errorf("language %q (server bin %q) has no languageId for extension %s", name, server.Bin, ext)
					continue
				}
				folded := strings.ToUpper(ext)
				if folded == ext {
					continue
				}
				got, ok := lsp.LanguageKindForName(name, "fixture"+folded)
				if !ok || got != kind {
					t.Errorf("language %q folded extension %s = (%q, %v); want %q", name, folded, got, ok, kind)
				}
				switch strings.ToLower(ext) {
				case ".js", ".mjs", ".cjs":
					if kind != protocol.LanguageKindJavaScript {
						t.Errorf("language %q extension %s = %q; want javascript", name, ext, kind)
					}
				case ".jsx":
					if kind != protocol.LanguageKindJavaScriptReact {
						t.Errorf("language %q extension %s = %q; want javascriptreact", name, ext, kind)
					}
				}
			}
			// An extensionless file (a shebang script) resolves by language alone.
			if _, ok := lsp.LanguageKindForName(name, "fixture"); !ok {
				t.Errorf("language %q (server bin %q) has no languageId for an extensionless file", name, server.Bin)
			}
		}
	}
}
