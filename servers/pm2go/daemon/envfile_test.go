package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestParseEnv(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
		err  string // substring of the error, with the line number
	}{
		{"plain", "A=1\nB=two", []string{"A=1", "B=two"}, ""},
		{"export prefix", "export A=1\nexport\tB=2", []string{"A=1", "B=2"}, ""},
		{"export as a name", "exported=1", []string{"exported=1"}, ""},
		{"comments and blanks", "# top\n\nA=1 # trailing\n   # indented\nB=x#y", []string{"A=1", "B=x#y"}, ""},
		{"empty values", "A=\nB=\"\"\nC=''", []string{"A=", "B=", "C="}, ""},
		{"double quotes", `A="hello world"` + "\n" + `B="a\nb\t\"q\"\\ \$x"`, []string{"A=hello world", "B=a\nb\t\"q\"\\ $x"}, ""},
		{"double quotes keep hash", `A="x # not a comment" # but this is`, []string{"A=x # not a comment"}, ""},
		{"single quotes literal", `A='a $B \n "c"'`, []string{`A=a $B \n "c"`}, ""},
		{"no expansion", "A=$HOME/${X}", []string{"A=$HOME/${X}"}, ""},
		{"spaces around", "  A = b c  ", []string{"A=b c"}, ""},
		{"equals in value", "URL=postgres://u:p@h/db?x=1", []string{"URL=postgres://u:p@h/db?x=1"}, ""},
		{"crlf and bom", "\xef\xbb\xbfA=1\r\nB=2\r\n", []string{"A=1", "B=2"}, ""},
		{"later duplicate kept in order", "A=1\nA=2", []string{"A=1", "A=2"}, ""},
		{"missing equals", "A=1\nBROKEN", nil, "x.env:2: expected KEY=value"},
		{"bad name", "A=1\n\n1BAD=x", nil, "x.env:3: invalid variable name"},
		{"space in name", "A B=1", nil, "x.env:1: invalid variable name"},
		{"empty name", "=1", nil, "x.env:1: invalid variable name"},
		{"unterminated double", "A=\"abc", nil, "x.env:1: unterminated double quote"},
		{"unterminated single", "ok=1\nA='abc", nil, "x.env:2: unterminated single quote"},
		{"text after quote", `A="x" y`, nil, "x.env:1: unexpected text after closing quote"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseEnv("x.env", []byte(c.in))
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want it to contain %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestLoadEnvFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("a.env", "A=1\nB=a", 0o600)
	abs := write("b.env", "B=b", 0o600)
	var warns []string
	got, err := loadEnvFiles(dir, []string{"a.env", abs, ""}, func(m string) { warns = append(warns, m) })
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"A=1", "B=a", "B=b"}; !reflect.DeepEqual(got, want) { // relative to cwd, in list order
		t.Fatalf("got %q, want %q", got, want)
	}
	if len(warns) != 0 {
		t.Fatalf("unexpected warnings %v", warns)
	}

	if _, err := loadEnvFiles(dir, []string{"nope.env"}, nil); err == nil || !strings.Contains(err.Error(), "env_file") {
		t.Fatalf("missing file: err = %v", err)
	}
	write("bad.env", "A=1\nnot a line", 0o600)
	if _, err := loadEnvFiles(dir, []string{"bad.env"}, nil); err == nil || !strings.Contains(err.Error(), "bad.env:2") {
		t.Fatalf("invalid file: err = %v", err)
	}

	write("open.env", "C=3", 0o666)
	got, err = loadEnvFiles(dir, []string{"open.env"}, func(m string) { warns = append(warns, m) })
	if err != nil || !reflect.DeepEqual(got, []string{"C=3"}) {
		t.Fatalf("world-writable file still loads: %q %v", got, err)
	}
	if runtime.GOOS == "windows" { // no unix permission bits: no warning is expected
		if len(warns) != 0 {
			t.Fatalf("unexpected warnings on windows: %v", warns)
		}
		return
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "world-writable") {
		t.Fatalf("warnings = %v, want one world-writable warning", warns)
	}
}
