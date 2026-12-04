package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runCompletionShell sources script in the real shell with an rgit stand-in that
// lists symbols only when it is given "-C <repo>", then runs body and returns
// its stdout.
func runCompletionShell(t *testing.T, shell, script, body string) string {
	t.Helper()
	path, err := exec.LookPath(shell)
	if err != nil {
		t.Skipf("%s not installed", shell)
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	stub := "#!/bin/sh\ndir=\"\"\nif [ \"$1\" = -C ]; then dir=$2; shift 2; fi\n[ \"$dir\" = \"" + repo + "\" ] || exit 0\n[ \"$1\" = symbols ] && printf 'Bar\\nBaz\\n'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "rgit"), []byte(stub), 0o700); err != nil { //nolint:gosec // executable test stub
		t.Fatal(err)
	}
	scriptPath := filepath.Join(dir, "completion")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	full := strings.NewReplacer("@SCRIPT@", scriptPath, "@REPO@", repo).Replace(body)
	cmd := exec.CommandContext(t.Context(), path, "-c", full) //nolint:gosec // fixed shell binary, test-built script
	cmd.Env = append(os.Environ(), "HOME="+dir, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", shell, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBashCompletion_SymbolAfterReadlineSplitsAtColon(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, words, cword, want string }{
		{"split word, -C", "rgit -C @REPO@ show a.go : B", "6", "Bar Baz"},
		{"split at the colon, -C", "rgit -C @REPO@ show a.go :", "5", "Bar Baz"},
		{"unsplit word, -C", "rgit -C @REPO@ show a.go:B", "4", "a.go:Bar a.go:Baz"},
		{"tilde, -C", "rgit -C '~/repo' show a.go:B", "4", "a.go:Bar a.go:Baz"},
		{"quoted, -C", "rgit -C \"'@REPO@'\" show a.go:B", "4", "a.go:Bar a.go:Baz"},
	} {
		got := runCompletionShell(t, "bash", bashCompletionScript,
			". @SCRIPT@; COMP_WORDS=("+tc.words+"); COMP_CWORD="+tc.cword+"; _rgit_completion; echo \"${COMPREPLY[*]}\"")
		if got != tc.want {
			t.Errorf("%s: COMPREPLY = %q; want %q", tc.name, got, tc.want)
		}
	}
}

func TestZshCompletion_SymbolHonoursDashC(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"@REPO@", "'~/repo'", "\"'@REPO@'\""} {
		got := runCompletionShell(t, "zsh", zshCompletionScript,
			"compadd() { print -r -- \"$@\" }; . @SCRIPT@; words=(rgit -C "+dir+" show a.go:B); CURRENT=5; _rgit")
		if !strings.Contains(got, "Bar Baz") {
			t.Errorf("zsh -C %s offered %q; want the stand-in's symbols", dir, got)
		}
	}
}

func TestFishCompletion_SymbolHonoursDashC(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"@REPO@", "'~/repo'", "\"'@REPO@'\""} {
		got := runCompletionShell(t, "fish", fishCompletionScript,
			"source @SCRIPT@; function commandline; if test \"$argv[1]\" = -opc; printf '%s\\n' rgit -C "+dir+" show; else; echo a.go:B; end; end; __rgit_complete")
		if got != "a.go:Bar\na.go:Baz" {
			t.Errorf("fish -C %s offered %q; want a.go:Bar and a.go:Baz", dir, got)
		}
	}
}
