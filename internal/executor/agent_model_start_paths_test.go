package executor

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Review 20261003-2ed0 B3: every agent container start goes through the
// model reach check. executeAgentStep is the one entry: it resolves the
// effective model, runs checkModelReach, and only then reaches startContainer.
// Every start below stays inside executeAgentStep, after the check, and no
// container is reused (GitHub #1362), so none keeps an earlier step's model.

// The start calls and where they sit: each is in executeAgentStep (or in a
// helper only it calls) and executeAgentStep calls checkModelReach before
// the first of them.
func TestSource_EveryAgentStartPassesTheModelCheck(t *testing.T) {
	starts := map[string]bool{"startContainer": true, "StartContainer": true}
	allowed := map[string]bool{"executeAgentStep": true, "startContainer": true}
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var checkPos, firstStart token.Pos
	examined := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if fn.Name.Name == "executeAgentStep" && sel.Sel.Name == "checkModelReach" && checkPos == 0 {
					checkPos = call.Pos()
				}
				if !starts[sel.Sel.Name] {
					return true
				}
				// StartContainer is a generic name; only the runtime's counts.
				if x, ok := sel.X.(*ast.SelectorExpr); ok && x.Sel.Name == "runtime" || sel.Sel.Name == "startContainer" {
					examined++
					if !allowed[fn.Name.Name] {
						t.Errorf("%s calls %s outside executeAgentStep's checked path", fn.Name.Name, sel.Sel.Name)
					}
					if fn.Name.Name == "executeAgentStep" && (firstStart == 0 || call.Pos() < firstStart) {
						firstStart = call.Pos()
					}
				}
				return true
			})
		}
	}
	if examined == 0 {
		t.Fatal("no container start call was examined")
	}
	if checkPos == 0 || firstStart == 0 || checkPos > firstStart {
		t.Fatalf("executeAgentStep does not run checkModelReach before its first start (check at %v, start at %v)", fset.Position(checkPos), fset.Position(firstStart))
	}
	t.Logf("examined %d container start calls", examined)
}
