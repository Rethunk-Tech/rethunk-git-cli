package lsp_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsp"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

// neverWired names every resolve.Languages() entry that is deliberately
// permanent [ts-only], with the reason a missing lsp.Servers() entry would
// otherwise wrongly flag as drift (docs/LIMITATIONS.md § Language-server
// coverage carries the fuller version of each): taplo's own ranges disagree
// with tree-sitter-toml on nested tables; no maintained tool speaks
// documentSymbol for SQL at all. HTML is wired (servers.go) -- id-only and
// class-bearing elements both cross-check once the server's ".class…"
// suffix is stripped from its Name for matching. Add a language here only
// with a measured reason, matching LIMITATIONS.md -- everything else in
// Languages() is expected to have a wired server.
var neverWired = map[string]string{
	"toml":  "taplo completes the handshake but its ranges genuinely disagree with tree-sitter-toml on nested tables",
	"sql":   "no maintained tool speaks documentSymbol for SQL",
	"json5": "no JSON5 language server reports document symbols; vscode-json-language-server parses strict JSON and JSONC only",
}

// TestServersMap_CoversEveryResolveLanguage is the reverse of
// internal/resolve/lspwiring_test.go's TestServerLanguages_HaveLanguageKindMapping:
// that guard catches an lsp.Servers() entry naming a language Languages()
// does not know about; this test catches the opposite drift -- a
// newly registered resolve grammar landing with no server wired for it,
// which would otherwise silently stay [ts-only] forever with no test ever
// failing for it. neverWired above is the allowlist for the languages that are
// [ts-only] on purpose; everything else must be wired.
//
// This is package lsp_test (an external test), not package lsp, and reads
// the wired-language set through the exported lsp.Servers() rather than the
// unexported servers map directly: an internal (package lsp) test file
// importing internal/resolve does cycle, because resolve already imports
// the production lsp package that the "lsp [lsp.test]" variant this file
// would compile into is required to link against -- verified with `go vet`
// while drafting this test, not merely assumed. Living in
// internal/resolve instead (which can see both sides directly, the way
// lspwiring_test.go does) was ruled out: that file belongs to another
// agent's fence for this change.
func TestServersMap_CoversEveryResolveLanguage(t *testing.T) {
	t.Parallel()

	wired := map[string]bool{}
	for _, s := range lsp.Servers() {
		for _, name := range s.Languages {
			wired[name] = true
		}
	}

	for _, info := range resolve.Languages() {
		if reason, exempt := neverWired[info.Name]; exempt {
			t.Logf("%q exempt from server wiring: %s", info.Name, reason)
			continue
		}
		if !wired[info.Name] {
			t.Errorf("resolve.Languages() has %q with no wired internal/lsp server -- wire one or add it to neverWired with a reason", info.Name)
			continue
		}
		for _, ext := range info.Extensions {
			if _, ok := lsp.LanguageKindFor("file" + ext); !ok {
				t.Errorf("LanguageKindFor(%q) empty for wired language %q extension %q", "file"+ext, info.Name, ext)
			}
		}
	}
}

func TestNeverWired_MatchesLimitationAndInstallDocs(t *testing.T) {
	t.Parallel()

	lim, err := os.ReadFile("../../docs/LIMITATIONS.md")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := os.ReadFile("../../docs/INSTALL.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := neverWiredDocDrift(neverWired, string(lim), string(inst)); err != nil {
		t.Error(err)
	}
}

func TestNeverWiredDocDrift_FixtureDetectsMissingDocs(t *testing.T) {
	t.Parallel()

	matchingLim := "HTML. TOML, SQL, and JSON5 are\npermanently `[ts-only]`:"
	matchingInst := "**TOML, SQL, JSON5 stay\n`[ts-only]`** — see LIMITATIONS."
	base := map[string]string{
		"toml":  "x",
		"sql":   "x",
		"json5": "x",
	}

	tests := []struct {
		name    string
		wired   map[string]string
		lim     string
		inst    string
		wantErr bool
	}{
		{
			name:  "docs match neverWired",
			wired: base,
			lim:   matchingLim,
			inst:  matchingInst,
		},
		{
			name: "neverWired key absent from both docs",
			wired: map[string]string{
				"toml":  "x",
				"sql":   "x",
				"json5": "x",
				"yaml":  "added without docs",
			},
			lim:     matchingLim,
			inst:    matchingInst,
			wantErr: true,
		},
		{
			name:    "limitations omits a neverWired key",
			wired:   base,
			lim:     "HTML. TOML and SQL are\npermanently `[ts-only]`:",
			inst:    matchingInst,
			wantErr: true,
		},
		{
			name:    "install names an extra language",
			wired:   base,
			lim:     matchingLim,
			inst:    "**TOML, SQL, JSON5, YAML stay `[ts-only]`** — see LIMITATIONS.",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := neverWiredDocDrift(tt.wired, tt.lim, tt.inst)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected drift, got none")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func neverWiredDocDrift(wired map[string]string, limitations, install string) error {
	want := map[string]struct{}{}
	for name := range wired {
		want[strings.ToLower(name)] = struct{}{}
	}
	lim, err := langsBeforeTSOnly(limitations, "permanently `[ts-only]`")
	if err != nil {
		return fmt.Errorf("docs/LIMITATIONS.md: %w", err)
	}
	inst, err := langsBeforeTSOnly(install, "stay")
	if err != nil {
		return fmt.Errorf("docs/INSTALL.md: %w", err)
	}
	stay := strings.Index(install, "stay")
	if stay < 0 || !strings.Contains(install[stay:], "`[ts-only]`") {
		return fmt.Errorf("docs/INSTALL.md: sentence does not name languages that stay `[ts-only]`")
	}
	if err := sameLangSet("docs/LIMITATIONS.md", lim, want); err != nil {
		return err
	}
	return sameLangSet("docs/INSTALL.md", inst, want)
}

func langsBeforeTSOnly(body, marker string) (map[string]struct{}, error) {
	before, _, ok := strings.Cut(body, marker)
	if !ok {
		return nil, fmt.Errorf("%q not found", marker)
	}
	head := strings.TrimSpace(before)
	head = strings.ReplaceAll(head, "\n", " ")
	head = strings.ReplaceAll(head, "**", "")
	if j := strings.LastIndex(head, ". "); j >= 0 {
		head = strings.TrimSpace(head[j+2:])
	}
	head = strings.TrimSpace(head)
	for _, suf := range []string{" are", " stay"} {
		if strings.HasSuffix(head, suf) {
			head = strings.TrimSpace(head[:len(head)-len(suf)])
			break
		}
	}
	head = strings.ReplaceAll(head, " and ", ", ")
	out := map[string]struct{}{}
	for p := range strings.SplitSeq(head, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		out[p] = struct{}{}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no language names before %q", marker)
	}
	return out, nil
}

func sameLangSet(src string, got, want map[string]struct{}) error {
	for name := range want {
		if _, ok := got[name]; !ok {
			return fmt.Errorf("%s omits permanently [ts-only] language %q", src, name)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			return fmt.Errorf("%s names %q, which is not in neverWired", src, name)
		}
	}
	return nil
}
