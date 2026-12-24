package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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
	stub := "#!/bin/sh\ndir=\"\"\nif [ \"$1\" = -C ]; then dir=$2; shift 2; fi\n[ \"$dir\" = \"" + repo + "\" ] || exit 0\n[ \"$1\" = symbols ] || exit 0\ncase \"$2\" in *.css) printf 'a:hover\\nbody\\n';; *.ts) printf 'describe:p.it:adds two\\nother\\n';; *.js) printf '%s\\n' '$(echo INJECTED)' safe;; *) printf 'Bar\\nBaz\\n';; esac\nexit 0\n"
	// No parallel test may fork while the stub is open for writing: its child would hold the file, and
	// the shell's exec would fail with ETXTBSY, which the completion script silences.
	syscall.ForkLock.RLock()
	err = os.WriteFile(filepath.Join(dir, "rgit"), []byte(stub), 0o700)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(dir, "completion")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	full := strings.NewReplacer("@SCRIPT@", scriptPath, "@REPO@", repo).Replace(body)
	cmd := exec.CommandContext(t.Context(), path, "-c", full)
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
		{"nested call anchor, unsplit", "rgit -C @REPO@ show a.test.ts:describe:p", "4", "a.test.ts:describe:p.it:adds two"},
		{"nested call anchor, split", "rgit -C @REPO@ show a.test.ts : describe : p", "8", "p.it:adds two"},
		{"css anchor, unsplit", "rgit -C @REPO@ show a.css:a:h", "4", "a.css:a:hover"},
		{"quoted, -C", "rgit -C \"'@REPO@'\" show a.go:B", "4", "a.go:Bar a.go:Baz"},
		{"command substitution in a name stays literal", "rgit -C @REPO@ show a.js:$", "4", "a.js:$(echo INJECTED)"},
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

func TestZshFishCompletion_ColonAndSpaceInSymbols(t *testing.T) {
	t.Parallel()
	got := runCompletionShell(t, "zsh", zshCompletionScript,
		"compadd() { print -r -- \"$@\" }; . @SCRIPT@; words=(rgit -C @REPO@ show a.test.ts:describe:p); CURRENT=5; _rgit")
	if !strings.Contains(got, "a.test.ts: -- describe:p.it:adds two other") {
		t.Errorf("zsh offered %q; want the file cut at the first colon, symbols whole", got)
	}
	got = runCompletionShell(t, "fish", fishCompletionScript,
		"source @SCRIPT@; function commandline; if test \"$argv[1]\" = -opc; printf '%s\\n' rgit -C @REPO@ show; else; echo a.css:a:h; end; end; __rgit_complete")
	if got != "a.css:a:hover\na.css:body" {
		t.Errorf("fish offered %q; want a.css:a:hover and a.css:body", got)
	}
}
