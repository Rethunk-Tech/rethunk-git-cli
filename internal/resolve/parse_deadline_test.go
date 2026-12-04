package resolve

import (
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
	if _, err := Open(lang, []byte("package a\n"+strings.Repeat("func f() {}\n", 20000))); err == nil {
		t.Error("Open succeeded past an expired deadline")
	}
}

// Inputs that once spun until the deadline: error recovery cycling at end of
// input (zsh) and on an invalid UTF-8 byte (tsx, jsx). Each must return far
// inside the 10 s deadline.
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
		start := time.Now()
		_, _ = Open(lang, []byte(src))
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%s: parse took %s; want well under the %s deadline", ext, d, parseDeadline)
		}
	}
}
