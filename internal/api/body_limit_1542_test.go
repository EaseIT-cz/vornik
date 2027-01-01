package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1542: six handlers read a request body with no size limit, the
// setup routes among them, which anybody on the network reaches while sign-in
// is off. One caller could make the daemon hold a body of any size. Every function that
// reads r.Body sets the limit itself. Found at: review.
func TestEveryJSONBodyIsRead_ThroughASizeLimit(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	limits := map[string]bool{"MaxBytesReader": true, "LimitReader": true, "limitJSONBody": true, "readLimitedBody": true}
	examined := 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			reads, limited := false, false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch f := call.Fun.(type) {
				case *ast.Ident:
					name = f.Name
				case *ast.SelectorExpr:
					name = f.Sel.Name
				}
				limited = limited || limits[name]
				if (name == "NewDecoder" || name == "ReadAll") && len(call.Args) == 1 {
					if sel, ok := call.Args[0].(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
						if x, ok := sel.X.(*ast.Ident); ok && (x.Name == "r" || x.Name == "req") {
							reads = true
						}
					}
				}
				return true
			})
			if reads {
				examined++
				if !limited {
					t.Errorf("%s: %s reads the request body with no size limit", fset.Position(fn.Pos()), fn.Name.Name)
				}
			}
		}
	}
	if examined < 20 {
		t.Fatalf("only %d functions examined: the search no longer matches the code", examined)
	}
}

func TestSetupProposal_RefusesAnOversizedBody(t *testing.T) {
	body := `{"model":"` + strings.Repeat("a", defaultJSONBodyLimit) + `"}`
	if _, _, err := decodeSetupChatProposal(httptest.NewRequest("POST", "/x", strings.NewReader(body))); err == nil {
		t.Error("the chat proposal accepted an oversized body")
	}
	if _, _, err := decodeSetupMemoryProposal(httptest.NewRequest("POST", "/x", strings.NewReader(body))); err == nil {
		t.Error("the memory proposal accepted an oversized body")
	}
}
