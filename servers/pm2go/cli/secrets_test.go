package cli

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveSecretForms(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "key")
	if err := os.WriteFile(f, []byte("  filekey\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warn bytes.Buffer
	if got, err := resolveSecret("key", "", f, false, nil, &warn); err != nil || got != "filekey" || warn.Len() != 0 {
		t.Fatalf("file: %q %v %q", got, err, warn.String())
	}
	if got, err := resolveSecret("key", "", "", true, strings.NewReader("stdinkey\n"), &warn); err != nil || got != "stdinkey" {
		t.Fatalf("stdin: %q %v", got, err)
	}
	warn.Reset()
	if got, err := resolveSecret("key", "argkey", "", false, nil, &warn); err != nil || got != "argkey" {
		t.Fatalf("arg: %q %v", got, err)
	}
	if !strings.Contains(warn.String(), "process list") || strings.Contains(warn.String(), "argkey") {
		t.Fatalf("warning missing or leaks the secret: %q", warn.String())
	}
	if _, err := resolveSecret("key", "a", f, false, nil, nil); err == nil {
		t.Fatal("two sources accepted")
	}
	if _, err := resolveSecret("key", "", "", true, strings.NewReader(" \n"), nil); err == nil {
		t.Fatal("empty stdin accepted")
	}
	if _, err := resolveSecret("key", "", filepath.Join(dir, "nope"), false, nil, nil); err == nil {
		t.Fatal("missing file accepted")
	}
	if got, err := resolveSecret("key", "", "", false, nil, nil); err != nil || got != "" {
		t.Fatal("no source must give empty")
	}
	if runtimeGOOSUnix() {
		wide := filepath.Join(dir, "wide")
		os.WriteFile(wide, []byte("k"), 0o644)
		warn.Reset()
		if _, err := resolveSecret("key", "", wide, false, nil, &warn); err != nil || !strings.Contains(warn.String(), "chmod 600") {
			t.Fatalf("no mode warning: %q", warn.String())
		}
	}
}

// Every command line flag whose name looks like a secret needs a file or
// stdin alternative (NAME-file or NAME-stdin), or must be on the reviewed list.
func TestSecretFlagsHaveFileAlternative(t *testing.T) {
	// reviewed: --env takes KEY=VALUE and has --env-file; --show-secrets only reveals output.
	allowed := map[string]string{"env": "env-file", "show-secrets": ""}
	secretish := []string{"key", "token", "secret", "password", "passwd", "pass"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]string{} // name -> file
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "String", "StringVar", "Var", "Bool", "BoolVar", "Int", "IntVar":
			default:
				return true
			}
			for _, a := range call.Args {
				if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					name := strings.Trim(lit.Value, `"`)
					if !strings.ContainsAny(name, " ") && name == strings.ToLower(name) && len(name) < 40 {
						flags[name] = file
					}
					break
				}
			}
			return true
		})
	}
	if _, ok := flags["key"]; !ok {
		t.Fatal("scanner found no flags: the source scan is broken")
	}
	for name, file := range flags {
		if strings.HasSuffix(name, "-file") || strings.HasSuffix(name, "-stdin") {
			continue
		}
		for _, w := range secretish {
			if !hasWord(name, w) {
				continue
			}
			alt, reviewed := allowed[name]
			if reviewed {
				if alt != "" {
					if _, ok := flags[alt]; !ok {
						t.Errorf("flag --%s (%s) is reviewed with alternative --%s, which does not exist", name, file, alt)
					}
				}
				break
			}
			_, hasFile := flags[name+"-file"]
			_, hasStdin := flags[name+"-stdin"]
			if !hasFile && !hasStdin {
				t.Errorf("flag --%s (%s) looks like a secret but has no --%s-file or --%s-stdin alternative", name, file, name, name)
			}
			break
		}
	}
}

func hasWord(flag, w string) bool {
	for _, part := range strings.Split(flag, "-") {
		if part == w {
			return true
		}
	}
	return false
}
