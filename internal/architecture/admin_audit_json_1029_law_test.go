package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// GitHub #1029 (LLD 25 F5.1): AdminAuditEntry.Before and .After are JSONB
// on Postgres. A plain-text value is refused there (and the companion OAuth
// writer discarded the error, so its rows were lost in production) while
// SQLite stores it and the tests pass. This law refuses, in internal/api
// and internal/ui, an AdminAuditEntry literal whose Before or After is a
// string literal or a fmt.Sprintf whose text does not start with "{". A
// value built any other way is not seen here; the Postgres-lane test
// (test/integration/companion_oauth_audit_1029_test.go) covers the OAuth
// writers end to end. Use persistence.AuditDetail for a plain-text detail.
func TestAdminAuditJSONLaw_NoPlainTextBeforeOrAfter_1029(t *testing.T) {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatalf("go env GOMOD: %v", err)
	}
	root := filepath.Dir(strings.TrimSpace(string(out)))

	examined, literals := 0, 0
	var bad []string
	for _, dir := range []string{"internal/api", "internal/ui"} {
		walkRoot := filepath.Join(root, dir)
		err := filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if repowalk.SkipDir(walkRoot, path, d.Name(), "testdata") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				return perr
			}
			examined++
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok || !isAdminAuditEntryType(lit.Type) {
					return true
				}
				literals++
				for _, el := range lit.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := kv.Key.(*ast.Ident)
					if !ok || (key.Name != "After" && key.Name != "Before") {
						continue
					}
					if text, ok := plainTextValue(kv.Value); ok && !strings.HasPrefix(strings.TrimSpace(text), "{") {
						rel, _ := filepath.Rel(root, path)
						bad = append(bad, rel+":"+strconv.Itoa(fset.Position(kv.Pos()).Line)+" "+key.Name+" = "+strconv.Quote(text))
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if examined == 0 || literals == 0 {
		t.Fatalf("examined %d files and %d AdminAuditEntry literals: the walk found nothing to check", examined, literals)
	}
	t.Logf("examined %d files, %d AdminAuditEntry literals", examined, literals)
	if len(bad) > 0 {
		t.Fatalf("AdminAuditEntry Before/After must be a JSON object (Postgres JSONB); wrap plain text in persistence.AuditDetail:\n%s",
			strings.Join(bad, "\n"))
	}
}

func isAdminAuditEntryType(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == "AdminAuditEntry"
	case *ast.Ident:
		return t.Name == "AdminAuditEntry"
	}
	return false
}

// plainTextValue returns the literal text of a string literal, the leading
// literal of a + concatenation, or the format of a fmt.Sprintf call.
func plainTextValue(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			s, err := strconv.Unquote(v.Value)
			return s, err == nil
		}
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			return plainTextValue(v.X)
		}
	case *ast.CallExpr:
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(v.Args) > 0 {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" {
				return plainTextValue(v.Args[0])
			}
		}
	}
	return "", false
}
