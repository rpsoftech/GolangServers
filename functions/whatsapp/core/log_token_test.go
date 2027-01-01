package whatsapp_core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// printsToken lists the arguments of a print or log call that hold a token
// outside maskToken.
func printsToken(call *ast.CallExpr) []ast.Node {
	var name string
	withLevel := false
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		name = fn.Name
	case *ast.SelectorExpr:
		pkg, ok := fn.X.(*ast.Ident)
		if !ok || (pkg.Name != "log" && pkg.Name != "fmt" && pkg.Name != "levellog") {
			return nil
		}
		name = fn.Sel.Name
		withLevel = pkg.Name == "levellog"
	}
	name = strings.ToLower(name)
	if !withLevel && !strings.HasPrefix(name, "print") && !strings.HasPrefix(name, "fatal") && !strings.HasPrefix(name, "panic") &&
		!strings.HasPrefix(name, "fprint") && name != "appendtooutputfile" {
		return nil
	}
	var found []ast.Node
	for _, arg := range call.Args {
		ast.Inspect(arg, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				if fn, ok := node.Fun.(*ast.Ident); ok && fn.Name == "maskToken" {
					return false
				}
			case *ast.Ident:
				if strings.EqualFold(node.Name, "token") {
					found = append(found, node)
				}
			}
			return true
		})
	}
	return found
}

// A token is the password of a customer's number. No print or log call of this
// package may write one without maskToken.
func TestNoLogLineHoldsAFullToken(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				for _, bad := range printsToken(call) {
					t.Errorf("%s: a token is written without maskToken", files.Position(bad.Pos()))
				}
			}
			return true
		})
	}
}

func TestPrintsTokenFindsAToken(t *testing.T) {
	cases := map[string]bool{
		`log.Printf("%s", token)`:                        true,
		`levellog.Debugf("%s", token)`:                   true,
		`levellog.Infof("%s", connection.Token)`:         true,
		`levellog.Warnf("%s", token)`:                    true,
		`levellog.Errorf("%s", token)`:                   true,
		`levellog.Fatalf("%s", token)`:                   true,
		`levellog.Errorf("%s", maskToken(token))`:        false,
		`fmt.Errorf("no number %s", token)`:              false,
		`fmt.Println(connection.Token)`:                  true,
		`println(connection.Token)`:                      true,
		`AppendToOutPutFile(fmt.Sprintf("%s", token))`:   true,
		`log.Printf("%s", maskToken(token))`:             false,
		`fmt.Printf("%s", maskToken(connection.Token))`:  false,
		`fmt.Sprintf("http://127.0.0.1/scan/%s", token)`: false,
		`ConnectionMap.release(token, nil)`:              false,
	}
	for source, want := range cases {
		expr, err := parser.ParseExpr(source)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(printsToken(expr.(*ast.CallExpr))) > 0; got != want {
			t.Errorf("printsToken(%s) = %v, want %v", source, got, want)
		}
	}
}
