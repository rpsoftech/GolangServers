package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// The log package and println write to stderr, so a normal line would show up
// as an error in pm2. fmt.Print writes to stdout, also an error. Log lines must
// go through levellog.
func TestLogLinesHaveALevel(t *testing.T) {
	files := token.NewFileSet()
	for _, folder := range []string{".", "../../functions/whatsapp", "../../interfaces/whatsapp", "../../utility/whatsapp"} {
		err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(files, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && hasNoLevel(call) {
					t.Errorf("%s: write this line with levellog", files.Position(call.Pos()))
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func hasNoLevel(call *ast.CallExpr) bool {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == "println" || fn.Name == "print"
	case *ast.SelectorExpr:
		pkg, ok := fn.X.(*ast.Ident)
		return ok && (pkg.Name == "log" || pkg.Name == "fmt" && strings.HasPrefix(fn.Sel.Name, "Print"))
	}
	return false
}
