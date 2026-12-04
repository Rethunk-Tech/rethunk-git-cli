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
// record: one holding a tab or newline, or starting with a quote (so UnquotePath
// stays unambiguous). Any other path is returned as is.
func QuotePath(p string) string {
	if strings.ContainsAny(p, "\t\n") || strings.HasPrefix(p, `"`) {
		return strconv.Quote(p)
	}
	return p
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
