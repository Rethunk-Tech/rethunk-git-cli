package diff

import (
	"strconv"
	"testing"

	"github.com/go-quicktest/qt"
)

func TestQuotePathRoundTrip(t *testing.T) {
	t.Parallel()
	for _, p := range []string{
		"a.go",
		"a\tb.go",
		"a\nb.go",
		`"q".go`,
	} {
		got := UnquotePath(QuotePath(p))
		qt.Assert(t, qt.Equals(got, p), qt.Commentf("path %q quoted %s", p, QuotePath(p)))
	}
	qt.Assert(t, qt.Equals(QuotePath("a.go"), "a.go"))
	qt.Assert(t, qt.Equals(QuotePath("a\tb.go"), strconv.Quote("a\tb.go")))
	qt.Assert(t, qt.Equals(QuotePath("a\nb.go"), strconv.Quote("a\nb.go")))
	qt.Assert(t, qt.Equals(QuotePath(`"q".go`), strconv.Quote(`"q".go`)))
}
