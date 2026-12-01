package cli

import (
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
)

// FuzzParseInterspersed feeds arbitrary argument lists (split at NUL, which
// cannot occur in a real argument) to parseInterspersed. It must never panic
// or loop, and everything after the first literal "--" must come back
// untouched as rest. The seeds run in every normal test run.
func FuzzParseInterspersed(f *testing.F) {
	for _, s := range []string{
		"", "web", "-n\x00web", "web\x00-n\x00x", "a\x00--\x00-n\x00b", "--", "--\x00--", "-\x00-", "-n", "-n=", "--n=1\x00a",
		"-h", "a\x00b\x00c\x00--\x00d", "-x\x00-b\x00pos\x00-n\x00v\x00--\x00--", "\x00", "-\x00\x00-", "---", "-n\x00--\x00-b",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		args := strings.Split(in, "\x00")
		fs := flag.NewFlagSet("fuzz", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.String("n", "", "")
		fs.Bool("b", false, "")
		var m multi
		fs.Var(&m, "x", "")
		pos, rest, err := parseInterspersed(fs, args)
		var want []string
		for i, a := range args {
			if a == "--" {
				want = args[i+1:]
				break
			}
		}
		if err != nil {
			return
		}
		if len(rest) != len(want) || (len(want) > 0 && !reflect.DeepEqual(rest, want)) {
			t.Fatalf("rest %q, want %q (args %q)", rest, want, args)
		}
		if len(pos) > len(args) {
			t.Fatalf("more positionals (%d) than arguments (%d)", len(pos), len(args))
		}
	})
}
