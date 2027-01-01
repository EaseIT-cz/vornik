package stepoutcome

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// GitHub #1277: model_unhealthy and output_cap were declared but not listed,
// so task_explain called such a step unclassified. Every declared class is
// listed, except the one only the watchdog writes.
func TestErrorClasses1277_ListsEveryDeclaredClass(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "stepoutcome.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	examined := 0
	for _, decl := range f.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			for i, name := range v.Names {
				if !strings.HasPrefix(name.Name, "Class") || i >= len(v.Values) {
					continue
				}
				lit, ok := v.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("%s is not a literal; this test cannot check it", name.Name)
				}
				value, _ := strconv.Unquote(lit.Value)
				examined++
				if want := name.Name != "ClassStuckExecution"; IsErrorClass(value) != want {
					t.Errorf("%s (%s): in errorClasses = %v, want %v", name.Name, value, !want, want)
				}
			}
		}
	}
	if examined != len(errorClasses)+1 {
		t.Errorf("examined %d declared classes, the list has %d and one is left out", examined, len(errorClasses))
	}
}
