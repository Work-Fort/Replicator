package cli

import (
	"strings"

	"github.com/spf13/pflag"
)

// LongFlags rewrites flags spelled with one dash (-layer=4, -timeout 2h) as
// cobra wants them (--layer=4, --timeout 2h). The wait command took either
// spelling before it used cobra, and scripts and docs use both. Only the
// names of flags defined in flags are rewritten; one-letter shorthands, "--"
// and everything after the first argument that is not a flag are left as
// they are.
func LongFlags(args []string, flags *pflag.FlagSet) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || !strings.HasPrefix(a, "-") || a == "-" {
			return append(out, args[i:]...)
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		f := flags.Lookup(name)
		if f != nil && len(name) > 1 && !strings.HasPrefix(a, "--") {
			a = "-" + a
		}
		out = append(out, a)
		// A flag that takes a value and did not get one with "=" takes the
		// next argument.
		if f != nil && !hasValue && f.NoOptDefVal == "" && i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}
