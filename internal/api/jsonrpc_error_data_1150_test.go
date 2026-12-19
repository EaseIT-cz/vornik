package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1150 E1-F9 (the 2026.12.4 audit): a legacy tool error's data now
// reaches 2026-07-28 clients (kept on purpose by #1108 item 5). The bound is
// that no legacy error sets data: only modernError, which re-emits what it
// is handed, builds a jsonRPCError with Data. A new Data must be designed,
// and this test is where it is noticed.
func TestJSONRPCErrorDataOnlyInModernError_1150(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	examined, literals := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), "jsonRPCError{") {
			continue
		}
		examined++
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				cl, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if id, ok := cl.Type.(*ast.Ident); !ok || id.Name != "jsonRPCError" {
					return true
				}
				literals++
				for _, e := range cl.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Data" && fn.Name.Name != "modernError" {
							t.Errorf("%s: %s builds a jsonRPCError with Data; only modernError may (GitHub #1150 E1-F9): data may hold field names and closed codes only, never tool output, task content or a secret", fset.Position(cl.Pos()), fn.Name.Name)
						}
					}
				}
				return true
			})
		}
	}
	if examined == 0 || literals < 2 {
		t.Fatalf("examined %d files and %d jsonRPCError literals; the scan found nothing to check", examined, literals)
	}
}
