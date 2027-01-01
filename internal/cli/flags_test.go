package cli

import (
	"slices"
	"testing"

	"github.com/spf13/pflag"
)

func testFlags() *pflag.FlagSet {
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.String("host", "", "")
	fs.Int("layer", 0, "")
	fs.Bool("idle", false, "")
	fs.BoolP("help", "h", false, "")
	return fs
}

func TestLongFlags(t *testing.T) {
	for _, tc := range []struct {
		in, want []string
	}{
		{nil, []string{}},
		{[]string{"-host", "192.0.2.10"}, []string{"--host", "192.0.2.10"}},
		{[]string{"--host", "192.0.2.10"}, []string{"--host", "192.0.2.10"}},
		{[]string{"-host=192.0.2.10", "-layer", "4"}, []string{"--host=192.0.2.10", "--layer", "4"}},
		{[]string{"-idle", "-layer=4"}, []string{"--idle", "--layer=4"}},
		{[]string{"-h"}, []string{"-h"}},
		{[]string{"-help"}, []string{"--help"}},
		// A value that looks like a flag is still the value.
		{[]string{"-host", "-layer"}, []string{"--host", "-layer"}},
		// Unknown flags are left for cobra to refuse.
		{[]string{"-bogus", "-idle"}, []string{"-bogus", "--idle"}},
		// Nothing after "--" or the first argument is a flag.
		{[]string{"--", "-host"}, []string{"--", "-host"}},
		{[]string{"-idle", "arg", "-host"}, []string{"--idle", "arg", "-host"}},
	} {
		if got := LongFlags(tc.in, testFlags()); !slices.Equal(got, tc.want) {
			t.Errorf("LongFlags(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
