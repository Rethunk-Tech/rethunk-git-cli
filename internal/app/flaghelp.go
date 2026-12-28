package app

import (
	"fmt"
	"strings"

	"github.com/spf13/pflag"
)

// flagHelp lists fs's flags without pflag's "[=true|false]" on every boolean, and without the
// flags accepted only so a git habit does not fail.
func flagHelp(fs *pflag.FlagSet) string {
	var rows [][2]string
	width := 0
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || strings.HasPrefix(f.Usage, "accepted") || strings.HasPrefix(f.Usage, "unsupported") {
			return
		}
		name := "    --" + f.Name
		if f.Shorthand != "" {
			name = "-" + f.Shorthand + ", --" + f.Name
		}
		arg, usage := pflag.UnquoteUsage(f)
		switch {
		case f.Value.Type() == "bool":
		case f.NoOptDefVal != "":
			name += "[=" + strings.TrimSuffix(arg, "Array") + "]"
		default:
			name += " " + strings.TrimSuffix(arg, "Array")
		}
		width = max(width, len(name))
		rows = append(rows, [2]string{name, usage})
	})
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, r[0], r[1])
	}
	return b.String()
}
