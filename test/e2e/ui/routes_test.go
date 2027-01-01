//go:build e2e_ui

package ui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// consoleRoutes reads the console's addresses from its source: every pattern
// given to the mux ("/spend"), and every piece of an address that a function
// behind such a pattern compares with ("projectRouter /config"). A page cannot
// be reached without one of the two.
func consoleRoutes(t *testing.T) (patterns, pieces []string) {
	t.Helper()
	files, err := filepath.Glob("../../../internal/ui/*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen, dispatches := map[string]bool{}, map[string]bool{}
	var funcs []*ast.FuncDecl
	add := func(list *[]string, key string) {
		if !seen[key] {
			seen[key] = true
			*list = append(*list, key)
		}
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 2 {
					if f := calledName(call); f == "mux.HandleFunc" || f == "mux.Handle" {
						if p, ok := text(call.Args[0]); ok {
							add(&patterns, p)
							if h, ok := call.Args[1].(*ast.SelectorExpr); ok && strings.HasSuffix(p, "/") {
								dispatches[h.Sel.Name] = true
							}
						} else {
							t.Errorf("%s: a mux pattern that is not plain text: this list cannot see the page", name)
						}
					}
				}
				return true
			})
			funcs = append(funcs, fn)
		}
	}
	for _, fn := range funcs {
		if dispatches[fn.Name.Name] || strings.Contains(fn.Name.Name, "Router") {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				var compared []ast.Expr
				switch n := n.(type) {
				case *ast.CaseClause:
					compared = n.List
				case *ast.BinaryExpr:
					if n.Op == token.EQL {
						compared = []ast.Expr{n.X, n.Y}
					}
				case *ast.CallExpr:
					switch calledName(n) {
					case "strings.HasPrefix", "strings.HasSuffix", "strings.Contains", "strings.Index",
						"strings.CutPrefix", "strings.CutSuffix", "strings.Cut":
						compared = n.Args[1:]
					}
				}
				for _, e := range compared {
					if s, ok := text(e); ok && strings.Trim(s, "/") != "" {
						add(&pieces, fn.Name.Name+" "+s)
					}
				}
				return true
			})
		}
	}
	sort.Strings(patterns)
	sort.Strings(pieces)
	return patterns, pieces
}

func text(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(l.Value)
	return s, err == nil
}

func calledName(c *ast.CallExpr) string {
	if s, ok := c.Fun.(*ast.SelectorExpr); ok {
		if x, ok := s.X.(*ast.Ident); ok {
			return x.Name + "." + s.Sel.Name
		}
	}
	return ""
}
