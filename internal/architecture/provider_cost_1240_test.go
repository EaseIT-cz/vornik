package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// GitHub #1240: every caller that records an LLM call passes the provider's
// cost on. One that forgets still compiles, and its rows would say "calculated"
// for a call the provider priced.
func TestEveryLedgerInputPassesTheProviderCost(t *testing.T) {
	exempt := map[string]string{
		"internal/api/llm_usage_handlers.go": "sets it after the literal, only when the agent reported one",
		"internal/memory/embedder.go":        "an embeddings reply carries no cost that is read",
	}
	root := moduleRoot(t)
	base := filepath.Join(root, "internal")
	seen, used := 0, map[string]bool{}
	err := filepath.Walk(base, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if repowalk.SkipDir(base, path, info.Name(), "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || len(lit.Elts) == 0 || !isSel(lit.Type, "llmspend", "Input") {
				return true
			}
			seen++
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "ProviderCostUSD" {
						return true
					}
				}
			}
			if exempt[rel] == "" {
				t.Errorf("%s: this llmspend.Input has no ProviderCostUSD", fset.Position(lit.Pos()))
			}
			used[rel] = true
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	requireExamined(t, "provider cost law", "llmspend.Input literals", seen, 15)
	for f := range exempt {
		if !used[f] {
			t.Errorf("%s no longer needs its exemption", f)
		}
	}
}
