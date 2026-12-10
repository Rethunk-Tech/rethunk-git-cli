package lsp

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsptest"
)

// countingRWC wraps a net.Conn to count Close calls, so a test can assert
// exactly who closed it rather than merely that it eventually got closed.
type countingRWC struct {
	net.Conn
	closes atomic.Int32
}

func (c *countingRWC) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

// TestNewClient_ClosesConnExactlyOnceOnHandshakeFailure pins the single
// owner of a failed handshake: NewClient closes the connection when
// Initialize/Initialized errors, and closes it exactly once. Callers
// (dial.go's dialSocket and dialStdio) must not close it again on this
// path. An expired context against an unresponsive peer forces Initialize
// to fail fast without depending on any real server.
func TestNewClient_ClosesConnExactlyOnceOnHandshakeFailure(t *testing.T) {
	t.Parallel()
	clientConn, serverConn := net.Pipe()
	defer func() { _ = serverConn.Close() }()
	rwc := &countingRWC{Conn: clientConn}

	// net.Pipe is unbuffered and synchronous: the client's own Initialize
	// write would block forever with nothing on the other end to read it,
	// masking the handshake-context-expiry path this test wants to
	// exercise. Draining reads (and discarding them, never writing a
	// response) unblocks the write while still starving Initialize of a
	// reply, so it fails via ctx expiry rather than hanging.
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := serverConn.Read(buf); err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	if _, err := NewClient(ctx, rwc, t.TempDir()); err == nil {
		t.Fatal("NewClient against an unresponsive peer with an expired context = nil error; want one")
	}
	if got := rwc.closes.Load(); got != 1 {
		t.Errorf("rwc.Close called %d times; want exactly 1", got)
	}
}

func TestLanguageKindFor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path   string
		want   protocol.LanguageKind
		wantOK bool
	}{
		{"foo.go", protocol.LanguageKindGo, true},
		{"foo.ts", protocol.LanguageKindTypeScript, true},
		{"foo.mts", protocol.LanguageKindTypeScript, true},
		{"foo.cts", protocol.LanguageKindTypeScript, true},
		{"foo.tsx", protocol.LanguageKindTypeScriptReact, true},
		{"foo.jsx", protocol.LanguageKindJavaScriptReact, true},
		{"foo.js", protocol.LanguageKindJavaScript, true},
		{"foo.JS", protocol.LanguageKindJavaScript, true},
		{"foo.mjs", protocol.LanguageKindJavaScript, true},
		{"foo.cjs", protocol.LanguageKindJavaScript, true},
		{"foo.JSX", protocol.LanguageKindJavaScriptReact, true},
		{"foo.py", protocol.LanguageKindPython, true},
		{"foo.pyi", protocol.LanguageKindPython, true},
		{"foo.sh", protocol.LanguageKindShellScript, true},
		{"foo.bash", protocol.LanguageKindShellScript, true},
		{"foo.yaml", protocol.LanguageKindYAML, true},
		{"foo.yml", protocol.LanguageKindYAML, true},
		{"foo.json", protocol.LanguageKindJSON, true},
		{"foo.css", protocol.LanguageKindCSS, true},
		{"foo.md", protocol.LanguageKindMarkdown, true},
		{"foo.markdown", protocol.LanguageKindMarkdown, true},
		// An extension with no mapping must report ok=false, never a
		// silent default: a default that always "succeeds" would open
		// every unknown file under some other language's server.
		{"foo.unknown", "", false},
		{"foo", "", false},
	}

	for _, tt := range tests {
		got, ok := LanguageKindFor(tt.path)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("LanguageKindFor(%q) = (%q, %v); want (%q, %v)", tt.path, got, ok, tt.want, tt.wantOK)
		}
	}
}

// TestFlatten_UnknownShapeIsNotOK pins that a DocumentSymbolResult
// matching neither known union member (here, the nil interface an explicit
// LSP "null" response decodes to -- go.lsp.dev/protocol's own
// unmarshalDocumentSymbolResultValue sets exactly this on a JSON "null")
// must report ok=false, not a silent empty success indistinguishable from
// a file that genuinely has zero symbols. The sealed union
// (isDocumentSymbolResult is unexported to package protocol) means no
// third concrete type can be constructed from here to simulate a future
// protocol variant directly, but it would fall through the same type
// switch to the same default case this covers.
func TestFlatten_UnknownShapeIsNotOK(t *testing.T) {
	t.Parallel()
	var result protocol.DocumentSymbolResult // nil: the "null" response shape
	syms, ok := flatten(result)
	if ok {
		t.Errorf("flatten(nil) ok = true; want false")
	}
	if syms != nil {
		t.Errorf("flatten(nil) syms = %v; want nil", syms)
	}
}

// TestFlatten_RecognizedEmptyIsStillOK is the other side of that rule: a
// recognized shape with genuinely zero symbols (an empty outline, not an
// unrecognized one) still reports ok=true, so a real empty file does not
// error just because this package is strict about shapes it cannot
// account for.
func TestFlatten_RecognizedEmptyIsStillOK(t *testing.T) {
	t.Parallel()
	syms, ok := flatten(protocol.DocumentSymbolSlice{})
	if !ok {
		t.Error("flatten(DocumentSymbolSlice{}) ok = false; want true")
	}
	if len(syms) != 0 {
		t.Errorf("flatten(DocumentSymbolSlice{}) syms = %v; want empty", syms)
	}

	syms, ok = flatten(protocol.SymbolInformationSlice{})
	if !ok {
		t.Error("flatten(SymbolInformationSlice{}) ok = false; want true")
	}
	if len(syms) != 0 {
		t.Errorf("flatten(SymbolInformationSlice{}) syms = %v; want empty", syms)
	}
}

// TestTrimTrailingBlankLines pins the guarantee trimTrailingBlankLines
// exists for: a yaml-language-server range for a nested container
// consistently extends one line past its own last real content, through a
// blank line separating it from a following sibling, and trimming it back
// must not depend on a live server to verify. This is the unit-lane
// guarantee (CONTRIBUTING.md) -- it must fail here, unlike the server-dial
// tests in servers_test.go which need a live one.
func TestTrimTrailingBlankLines(t *testing.T) {
	t.Parallel()
	src := []byte("build:\n  a: 1\n\ntest:\n  b: 2\n")
	// Lines: 0 "build:", 1 "  a: 1", 2 "", 3 "test:", 4 "  b: 2", then a
	// trailing empty element from the final newline at index 5.
	tests := []struct {
		name           string
		start, end     uint32
		wantTrimmedEnd uint32
	}{
		{"trims the single blank separator before a sibling", 0, 2, 1},
		{"stops at a non-blank line immediately", 0, 1, 1},
		{"never trims down to or past its own StartLine", 2, 2, 2},
		{"never trims the file's own final element (EOF, no sibling follows)", 3, 5, 5},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			syms := []Symbol{{Name: "x", StartLine: tt.start, EndLine: tt.end}}
			trimTrailingBlankLines(src, syms)
			if syms[0].EndLine != tt.wantTrimmedEnd {
				t.Errorf("EndLine = %d; want %d", syms[0].EndLine, tt.wantTrimmedEnd)
			}
		})
	}
}

// --- DocumentSymbols must send textDocument/didClose ---
//
// gopls is a long-lived daemon reused across an invocation's whole set of
// anchors; a didOpen with no matching didClose accumulates open documents
// in it for as long as it stays up. This is exercised against a minimal
// in-process mock rather than a live server -- the wire exchange itself
// (frame the request, decode the reply) is already pinned by
// TestFlatten_UnknownShapeIsNotOK and friends; what remains to prove here
// is that this package's own DocumentSymbols emits the matching didClose,
// which a real server's behaviour cannot demonstrate one way or the other.

// didCloseObserver serves one initialize/didOpen/documentSymbol/didClose
// exchange over conn (lsptest.ServeMockLSP's own wire loop), recording
// didOpen and didClose counts and the URI the close named -- the two hook
// points this test needs, and the only ones DocumentSymbols' own
// close-what-it-opens guarantee requires. It never calls a *testing.T
// method: it runs on its own goroutine, and only Fatal-family calls are
// unsafe off the test goroutine.
type didCloseObserver struct {
	conn io.ReadWriteCloser

	mu        sync.Mutex
	didOpens  int
	didCloses int
	closedURI string
}

func (o *didCloseObserver) serve(resultJSON string) error {
	return lsptest.ServeMockLSP(o.conn, resultJSON, lsptest.MockServerHooks{
		OnDidOpen: func(map[string]any) {
			o.mu.Lock()
			o.didOpens++
			o.mu.Unlock()
		},
		OnDidClose: func(msg map[string]any) {
			o.mu.Lock()
			o.didCloses++
			if params, ok := msg["params"].(map[string]any); ok {
				if td, ok := params["textDocument"].(map[string]any); ok {
					if u, ok := td["uri"].(string); ok {
						o.closedURI = u
					}
				}
			}
			o.mu.Unlock()
		},
	})
}

func TestDocumentSymbols_SendsDidClose(t *testing.T) {
	t.Parallel()

	serverConn, clientConn := net.Pipe()
	observer := &didCloseObserver{conn: serverConn}
	errCh := make(chan error, 1)
	go func() { errCh <- observer.serve(`[]`) }()

	client, err := NewClient(t.Context(), clientConn, t.TempDir())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	const path = "/tmp/a.go"
	if _, err := client.DocumentSymbols(t.Context(), path, "go", []byte("package p\n")); err != nil {
		t.Fatalf("DocumentSymbols: %v", err)
	}

	if srvErr := <-errCh; srvErr != nil {
		t.Fatalf("mock server: %v", srvErr)
	}

	observer.mu.Lock()
	defer observer.mu.Unlock()
	if observer.didOpens != 1 {
		t.Errorf("didOpens = %d; want 1", observer.didOpens)
	}
	if observer.didCloses != 1 {
		t.Errorf("didCloses = %d; want 1 -- DocumentSymbols must close what it opens", observer.didCloses)
	}
	wantURI := string(uri.File(path))
	if observer.closedURI != wantURI {
		t.Errorf("didClose uri = %q; want %q", observer.closedURI, wantURI)
	}
}

// TestFlattenTreatsRangeEndAsExclusive pins the LSP range contract for both
// shapes a server may answer documentSymbol in. A range ending at character 0
// stops before that line, so the last line it covers is the one above; a range
// ending mid-line covers the line it ends on. Getting this wrong blames a
// correct tree-sitter extent for every symbol a column-0-ending server reports.
func TestFlattenTreatsRangeEndAsExclusive(t *testing.T) {
	rng := func(startLine, endLine, endChar uint32) protocol.Range {
		return protocol.Range{
			Start: protocol.Position{Line: startLine, Character: 0},
			End:   protocol.Position{Line: endLine, Character: endChar},
		}
	}

	for _, tc := range []struct {
		name    string
		r       protocol.Range
		wantEnd uint32
	}{
		{"ends at column 0 of a later line", rng(4, 9, 0), 8},
		{"ends mid-line", rng(4, 9, 1), 9},
		{"single line ending at column 0 keeps its line", rng(4, 4, 0), 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := flattenTree([]protocol.DocumentSymbol{{Name: "S", Range: tc.r}}, "")
			if len(tree) != 1 || tree[0].EndLine != tc.wantEnd {
				t.Errorf("flattenTree EndLine = %v, want %d", tree, tc.wantEnd)
			}

			flat := flattenFlat([]protocol.SymbolInformation{
				{Name: "S", Location: protocol.Location{Range: tc.r}},
			})
			if len(flat) != 1 || flat[0].EndLine != tc.wantEnd {
				t.Errorf("flattenFlat EndLine = %v, want %d", flat, tc.wantEnd)
			}
		})
	}
}

func TestLanguageKindForName(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		lang, path string
		want       protocol.LanguageKind
	}{
		{"shell", "deploy", protocol.LanguageKindShellScript},
		{"markdown", "note.mdx", protocol.LanguageKindMarkdown},
		{"tsx", "page.tsx", protocol.LanguageKindTypeScriptReact},
		{"tsx", "bin", protocol.LanguageKindTypeScriptReact},
		{"python", "run", protocol.LanguageKindPython},
		{"zsh", "rc", protocol.LanguageKindShellScript},
		{"typescript", "tool", protocol.LanguageKindTypeScript},
		// The extension wins over the grammar name.
		{"typescript", "app.js", protocol.LanguageKindJavaScript},
		{"tsx", "app.JS", protocol.LanguageKindJavaScript},
		{"tsx", "app.JSX", protocol.LanguageKindJavaScriptReact},
	} {
		got, ok := LanguageKindForName(tt.lang, tt.path)
		if !ok || got != tt.want {
			t.Errorf("LanguageKindForName(%q, %q) = (%q, %v); want %q", tt.lang, tt.path, got, ok, tt.want)
		}
	}
	if _, ok := LanguageKindForName("toml", "x.toml"); ok {
		t.Error("toml has no languageId")
	}
}
