package diff

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// RenderPorcelain renders report as docs/CODES.md § Output records' stable
// tab-separated records: FILE<TAB>SYMBOL<TAB>STATUS<TAB>ADDED<TAB>DELETED,
// one line per row, no header.
func RenderPorcelain(report *Report) string {
	if report == nil {
		return ""
	}
	var buf bytes.Buffer
	for _, f := range report.Files {
		for _, row := range rowsForRender(f) {
			fmt.Fprintf(&buf, "%s\t%s\t%s\t%s\t%s\n", QuotePath(f.Path), row.Symbol, row.Status.Porcelain(), row.Added, row.Deleted)
		}
	}
	return buf.String()
}

// QuotePath C-quotes a path that would break a tab- or newline-separated
// record: one holding a tab, newline, or a control byte that controlWriter
// would otherwise drop, or starting with a quote (so UnquotePath stays
// unambiguous). Any other path is returned as is.
func QuotePath(p string) string {
	if pathNeedsCQuote(p) {
		return strconv.Quote(p)
	}
	return p
}

func pathNeedsCQuote(p string) bool {
	if strings.HasPrefix(p, `"`) {
		return true
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '\n' || c == '\t':
			return true
		case c == 0:
		case c == '\r' && i+1 < len(p) && p[i+1] == '\n':
		case c < 0x20 || c == 0x7f:
			return true
		case c == 0xc2 && i+1 < len(p) && p[i+1] >= 0x80 && p[i+1] <= 0x9f:
			return true
		}
	}
	return false
}

// UnquotePath reverses QuotePath.
func UnquotePath(p string) string {
	if strings.HasPrefix(p, `"`) {
		if u, err := strconv.Unquote(p); err == nil {
			return u
		}
	}
	return p
}
