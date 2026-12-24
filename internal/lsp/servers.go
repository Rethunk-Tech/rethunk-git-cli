package lsp

import (
	"slices"
	"strings"
	"time"
)

// serverSpec is everything Dial needs to reach one language's server.
type serverSpec struct {
	// name identifies the server in its broker socket filename
	// (rgit-<uid>/rgit-broker-<name>-*.sock) and in [ts-only] diagnostics.
	name string
	// bin is the binary Dial looks up on PATH.
	bin string
	// stdioArgs is the fixed argv for spawning bin as a stdio server.
	stdioArgs []string
	// warmup is how long a broker lets one query wait on a server still
	// loading its workspace before treating it as hung; zero means the
	// query deadline. A caller that gave up earlier leaves the load
	// running, so the next invocation finds it done.
	warmup time.Duration
	// initOptions is sent as LSP InitializeParams.initializationOptions so a
	// server cannot run code from the repo it opens. rust-analyzer honours
	// cargo.buildScripts.enable, cargo.runBuildScripts, and procMacro.enable.
	initOptions map[string]any
}

// vtslsSpec is shared by the "typescript" and "tsx" catalog entries below:
// one TypeScript server handles both grammars; only the didOpen languageId
// differs (client.go).
var vtslsSpec = serverSpec{
	name:      "vtsls",
	bin:       "vtsls",
	stdioArgs: []string{"--stdio"},
}

// bashLSSpec serves "shell" and "zsh" (the "shellscript" languageId). Unlike
// vtsls and pyright-langserver, its stdio mode needs no flag beyond "start".
var bashLSSpec = serverSpec{
	name:      "bash-language-server",
	bin:       "bash-language-server",
	stdioArgs: []string{"start"},
}

// jsonLSSpec serves "json" and "jsonc".
var jsonLSSpec = serverSpec{
	name:      "vscode-json-language-server",
	bin:       "vscode-json-language-server",
	stdioArgs: []string{"--stdio"},
}

// cssLSSpec serves "css" and "scss".
var cssLSSpec = serverSpec{
	name:      "vscode-css-language-server",
	bin:       "vscode-css-language-server",
	stdioArgs: []string{"--stdio"},
}

// servers maps a resolve.Language's Name() to the server that cross-checks
// it. "tsx" shares vtsls with "typescript" — one TypeScript server handles
// both grammars; only the didOpen languageId differs (client.go).
var servers = map[string]serverSpec{
	// gopls with no arguments serves stdio. Its workspace load can take a
	// minute on a large module, so its broker waits that long on one query.
	"go": {
		name:   "gopls",
		bin:    "gopls",
		warmup: 5 * time.Minute,
	},
	// "typescript" and "tsx" both dial vtsls -- one server, two grammars
	// (tsFamily's own doc comment in internal/resolve/lang_typescript.go) --
	// so both catalog entries share the identical serverSpec literal.
	"typescript": vtslsSpec,
	"tsx":        vtslsSpec,
	"python": {
		name:      "pyright",
		bin:       "pyright-langserver",
		stdioArgs: []string{"--stdio"},
	},
	"rust": {
		name: "rust-analyzer",
		bin:  "rust-analyzer",
		// rust-analyzer speaks stdio with no flag at all: unlike vtsls and
		// pyright-langserver it has no --stdio to opt into, and unlike
		// bash-language-server no subcommand either.
		stdioArgs: nil,
		// rust-analyzer must not compile or run repo code when rgit opens a
		// crate: build scripts and proc macros stay off, including the older
		// cargo.runBuildScripts key still honoured by some versions.
		initOptions: map[string]any{
			"cargo": map[string]any{
				"buildScripts":    map[string]any{"enable": false},
				"runBuildScripts": false,
			},
			"procMacro": map[string]any{"enable": false},
			// on by default, and run once when a crate is opened: `cargo check --workspace`
			"checkOnSave": false,
		},
	},
	"shell": bashLSSpec,
	// zsh shares bash-language-server: it serves the "shellscript" languageId,
	// whose symbols (functions) match zsh function definitions by name.
	"zsh": bashLSSpec,
	// yaml, json, css, and markdown's servers hold to the same bar as the
	// four above: their documentSymbol ranges match this resolver's own
	// declOnlyExtent byte-for-byte on real fixtures, including the
	// doc-comment-exclusion case (a
	// leading comment with no blank line before the symbol) -- not merely
	// "it has a --stdio flag".
	"yaml": {
		name:      "yaml-language-server",
		bin:       "yaml-language-server",
		stdioArgs: []string{"--stdio"},
	},
	"json":  jsonLSSpec,
	"jsonc": jsonLSSpec,
	"css":   cssLSSpec,
	"scss":  cssLSSpec,
	// marksman, not vscode-markdown-language-server: the latter crashes on
	// startup on this machine, an ESM/CJS interop defect
	// in its own bundled dependency, not a transport choice. marksman's own
	// daemon-shaped "server" subcommand is not used; it is dialled the same
	// one-shot stdio way as the other non-gopls servers here, matching the
	// transport every LSP client already spawns it with (per marksman's own
	// docs, "server" runs the LSP on stdio -- there is no separate
	// socket-daemon mode).
	"markdown": {
		name:      "marksman",
		bin:       "marksman",
		stdioArgs: []string{"server"},
	},
	// vscode-html-language-server's documentSymbol ranges match this
	// resolver's own declOnly extent for a bare id-bearing element
	// ("div#app") once void-element trailing absorption is trimmed
	// (internal/resolve/lang_html.go's declEndTrimmer) -- measured against
	// the installed binary, not assumed.
	"html": {
		name:      "vscode-html-language-server",
		bin:       "vscode-html-language-server",
		stdioArgs: []string{"--stdio"},
	},
}

// ServerInfo is one server rgit's cross-check can dial, plus which
// grammars resolve to it. serverSpec itself stays unexported (Dial owns
// transport internals no caller outside this package needs); this is the
// read-only subset a caller like `rgit doctor` needs to report every
// wired server without a second, hand-maintained list.
type ServerInfo struct {
	// Bin is the binary Dial looks up on PATH.
	Bin string
	// Languages is every resolve.Language.Name() this server cross-checks,
	// sorted. More than one language can share a server -- "typescript"
	// and "tsx" both dial vtsls.
	Languages []string
}

// Servers returns one ServerInfo per distinct binary in the package-level
// servers map, sorted by Bin, so a caller iterating the result gets a
// stable order without sorting it itself.
func Servers() []ServerInfo {
	byBin := map[string][]string{}
	for lang, spec := range servers {
		byBin[spec.bin] = append(byBin[spec.bin], lang)
	}
	out := make([]ServerInfo, 0, len(byBin))
	for bin, langs := range byBin {
		slices.Sort(langs)
		out = append(out, ServerInfo{Bin: bin, Languages: langs})
	}
	slices.SortFunc(out, func(a, b ServerInfo) int { return strings.Compare(a.Bin, b.Bin) })
	return out
}
