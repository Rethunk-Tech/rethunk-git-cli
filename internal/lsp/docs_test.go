package lsp

import (
	"os"
	"strings"
	"testing"
	"unicode"
)

// TestServers_InstallDocTable pins docs/INSTALL.md's language-server table
// to Servers(): every binary and language name must appear, and the table
// must not list a server the catalog lacks. Install commands stay handwritten.
func TestServers_InstallDocTable(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../../docs/INSTALL.md")
	if err != nil {
		t.Fatal(err)
	}
	bins, langs := installDocServerTable(t, string(body))

	wantBins := map[string]struct{}{}
	for _, s := range Servers() {
		wantBins[s.Bin] = struct{}{}
		if _, ok := bins[s.Bin]; !ok {
			t.Errorf("docs/INSTALL.md language-server table missing server %q", s.Bin)
		}
		for _, lang := range s.Languages {
			if _, ok := langs[lang]; !ok {
				t.Errorf("docs/INSTALL.md language-server table missing language %q (server %s)", lang, s.Bin)
			}
		}
	}
	for bin := range bins {
		if _, ok := wantBins[bin]; !ok {
			t.Errorf("docs/INSTALL.md language-server table lists %q, which Servers() does not", bin)
		}
	}
}

func installDocServerTable(t *testing.T, md string) (bins, langs map[string]struct{}) {
	t.Helper()
	const header = "| Language | Server | Install | How `rgit` runs it |"
	i := strings.Index(md, header)
	if i < 0 {
		t.Fatal("docs/INSTALL.md: language-server table header not found")
	}
	bins = map[string]struct{}{}
	langs = map[string]struct{}{}
	for _, line := range strings.Split(md[i:], "\n")[1:] {
		if !strings.HasPrefix(line, "|") {
			break
		}
		if strings.Contains(line, "---") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		bin := strings.Trim(strings.TrimSpace(cells[2]), "`")
		if bin == "" {
			continue
		}
		bins[bin] = struct{}{}
		for _, tok := range strings.FieldsFunc(strings.TrimSpace(cells[1]), func(r rune) bool {
			return r == ',' || r == '/' || unicode.IsSpace(r)
		}) {
			langs[strings.ToLower(tok)] = struct{}{}
		}
	}
	if len(bins) == 0 {
		t.Fatal("docs/INSTALL.md: no language-server table rows")
	}
	return bins, langs
}
