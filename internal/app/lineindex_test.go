package app

import (
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

// TestLineIndexMatchesLineRange pins the index to lineRange, which blame and
// log still use, over every extent of sources with and without a final
// newline, blank lines and an empty file.
func TestLineIndexMatchesLineRange(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "\n", "a", "a\n", "a\n\nbc\n", "\n\na\nb", "ab\ncd\n\n\nef"} {
		src := []byte(text)
		idx := newLineIndex(src)
		for start := range uint(len(src) + 1) {
			for end := start; end <= uint(len(src)); end++ {
				ext := resolve.Extent{Start: start, End: end}
				wantStart, wantEnd := lineRange(src, ext)
				gotStart, gotEnd := idx.lineRange(ext)
				qt.Assert(t, qt.Equals(gotStart, wantStart), qt.Commentf("src %q extent %d-%d", text, start, end))
				qt.Assert(t, qt.Equals(gotEnd, wantEnd), qt.Commentf("src %q extent %d-%d", text, start, end))
			}
		}
	}
}
