package resolve

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Not parallel: it narrows the package-level deadline, and parallel tests only
// resume after every sequential one has returned.
func TestParseSource_DeadlineIsABackstop(t *testing.T) {
	old := parseDeadline
	parseDeadline = -time.Second
	defer func() { parseDeadline = old }()

	lang, ok := ForExtension(".go")
	if !ok {
		t.Fatal(".go is not registered")
	}
	_, err := Open(lang, []byte("package a\n"+strings.Repeat("func f() {}\n", 20000)))
	var timeout interface{ Timeout() bool }
	if !errors.Is(err, errParseDeadline) || !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Errorf("Open error = %v; want a deadline timeout", err)
	}
}

func TestParseStoppedStallIsTimeout(t *testing.T) {
	t.Parallel()
	err := parseStopped{err: errParseStalled}
	if !err.Timeout() || !errors.Is(err, errParseStalled) {
		t.Errorf("stopped error = %v; want a stalled timeout", err)
	}
}

// Inputs that once spun until the deadline: error recovery cycling at end of
// input (zsh) and on an invalid UTF-8 byte (tsx, jsx). Each must parse; wall
// time is not asserted.
func TestParseSource_MalformedInputReturnsQuickly(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		".zsh": "``')'''```",
		".tsx": "[\"F\n<!--))\xbf",
		".jsx": "[\"F\n<!--))\xbf",
	}
	for ext, src := range cases {
		lang, ok := ForExtension(ext)
		if !ok {
			t.Fatalf("%s is not registered", ext)
		}
		if _, err := Open(lang, []byte(src)); err != nil {
			t.Errorf("%s: %v", ext, err)
		}
	}
}

// A Latin-1 byte in a comment must not hide the declaration after it, and the
// name comes from the original bytes.
func TestParseSource_InvalidUTF8CommentKeepsDeclaration(t *testing.T) {
	t.Parallel()
	for _, ext := range []string{".tsx", ".jsx"} {
		lang, ok := ForExtension(ext)
		if !ok {
			t.Fatalf("%s is not registered", ext)
		}
		f, err := Open(lang, []byte("// caf\xe9\nfunction Greet() {}\n"))
		if err != nil {
			t.Fatalf("%s: %v", ext, err)
		}
		if _, err := f.Resolve("Greet"); err != nil {
			t.Errorf("%s: Greet did not resolve: %v", ext, err)
		}
		f.Close()
	}
}

// A large valid file must parse; the same file with a syntax error at the top
// still has to stop on the stall guard or finish, never reach the deadline.
func TestParseSource_LargeValidFileParses(t *testing.T) {
	t.Parallel()
	lang, ok := ForExtension(".go")
	if !ok {
		t.Fatal(".go is not registered")
	}
	var b strings.Builder
	b.WriteString("package a\n")
	for i := 0; b.Len() < 500_000; i++ {
		fmt.Fprintf(&b, "func f%d(a int, b string) (int, error) {\n\tx := a + len(b)\n\treturn x, nil\n}\n\n", i)
	}
	if _, err := Open(lang, []byte(b.String())); err != nil {
		t.Fatalf("valid %d-byte file: %v", b.Len(), err)
	}
	_, err := Open(lang, []byte("package a\nfunc ( {{{\n"+b.String()))
	if errors.Is(err, errParseDeadline) {
		t.Fatalf("broken large file hit the deadline: %v", err)
	}
}
