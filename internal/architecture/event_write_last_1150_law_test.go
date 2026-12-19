package architecture

// GitHub #1150 C3-D1 (the 2026.12.4 audit; event-subscriptions design,
// section B): a companion event written in the caller's transaction must be
// that transaction's last statement, because on Postgres the write holds the
// event lock until the transaction ends and every other event writer waits.
// This law checks the part a parser can see: in the function that calls
// companionevents.Record with a transaction (its q argument is not the nil
// literal), every statement after the call, at every enclosing level up to
// the function body, is a return. Whether a caller of such a function does
// more work afterwards inside the same transaction is not checked here.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

func TestCompanionEventWriteIsLastInItsFunction_1150(t *testing.T) {
	root := moduleRoot(t)
	walkRoot := filepath.Join(root, "internal")
	examined, calls := 0, 0
	var bad []string
	err := filepath.WalkDir(walkRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if repowalk.SkipDir(walkRoot, p, d.Name(), "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		// The repotest suites are test support; companionevents defines Record.
		if strings.HasPrefix(rel, "internal/persistence/repotest/") || strings.HasPrefix(rel, "internal/companionevents/") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if !strings.Contains(string(src), "companionevents.Record(") {
			return nil
		}
		examined++
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, src, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkEventWritesLast(fn.Body.List, nil, func(call *ast.CallExpr, ok bool) {
				calls++
				if !ok {
					bad = append(bad, rel+":"+strconv.Itoa(fset.Position(call.Pos()).Line)+" in "+fn.Name.Name)
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if examined == 0 || calls == 0 {
		t.Fatalf("examined %d files and %d calls: the walk found no event writes, so it checked nothing", examined, calls)
	}
	for _, b := range bad {
		t.Errorf("%s: a statement other than a return follows companionevents.Record in the caller's transaction; make the event write the last statement", b)
	}
	t.Logf("examined %d files, %d Record calls with a caller's transaction", examined, calls)
}

// checkEventWritesLast reports each Record call with a non-nil q found in
// stmts, and whether every statement after it, in its block and in each
// enclosing block (trailing), is a return.
func checkEventWritesLast(stmts []ast.Stmt, trailing [][]ast.Stmt, report func(*ast.CallExpr, bool)) {
	for i, s := range stmts {
		rest := append([][]ast.Stmt{stmts[i+1:]}, trailing...)
		// Calls in this statement itself, not inside a nested block.
		for _, call := range shallowRecordCalls(s) {
			report(call, onlyReturns(rest))
		}
		for _, inner := range innerBlocks(s) {
			checkEventWritesLast(inner, rest, report)
		}
	}
}

func onlyReturns(levels [][]ast.Stmt) bool {
	for _, l := range levels {
		for _, s := range l {
			if _, ok := s.(*ast.ReturnStmt); !ok {
				return false
			}
		}
	}
	return true
}

// innerBlocks returns the statement lists nested directly in s.
func innerBlocks(s ast.Stmt) [][]ast.Stmt {
	switch t := s.(type) {
	case *ast.BlockStmt:
		return [][]ast.Stmt{t.List}
	case *ast.IfStmt:
		out := [][]ast.Stmt{t.Body.List}
		if t.Else != nil {
			out = append(out, innerBlocks(t.Else)...)
		}
		return out
	case *ast.ForStmt:
		return [][]ast.Stmt{t.Body.List}
	case *ast.RangeStmt:
		return [][]ast.Stmt{t.Body.List}
	case *ast.SwitchStmt:
		return clauses(t.Body)
	case *ast.TypeSwitchStmt:
		return clauses(t.Body)
	}
	return nil
}

func clauses(b *ast.BlockStmt) [][]ast.Stmt {
	var out [][]ast.Stmt
	for _, c := range b.List {
		if cc, ok := c.(*ast.CaseClause); ok {
			out = append(out, cc.Body)
		}
	}
	return out
}

// shallowRecordCalls finds companionevents.Record calls in s outside its
// nested blocks and function literals (an if's Init and Cond count: the
// body of `if _, _, err := Record(...); err != nil { return err }` returns).
func shallowRecordCalls(s ast.Stmt) []*ast.CallExpr {
	var out []*ast.CallExpr
	ast.Inspect(s, func(n ast.Node) bool {
		switch t := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BlockStmt:
			return false
		case *ast.CallExpr:
			sel, ok := t.Fun.(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "Record" {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "companionevents" && len(t.Args) >= 3 {
					if id, ok := t.Args[2].(*ast.Ident); !ok || id.Name != "nil" {
						out = append(out, t)
					}
				}
			}
		}
		return true
	})
	return out
}
