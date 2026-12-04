package resolve

import (
	"testing"
	"time"
)

// Not parallel: it narrows the package-level deadline, and parallel tests only
// resume after every sequential one has returned.
func TestParseSource_HangingInputReturnsErrorAtDeadline(t *testing.T) {
	old := parseDeadline
	parseDeadline = 300 * time.Millisecond
	defer func() { parseDeadline = old }()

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
		done := make(chan error, 1)
		go func() {
			_, err := Open(lang, []byte(src))
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: Open succeeded; want a deadline error", ext)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: parse still running after 10s", ext)
		}
	}
}
