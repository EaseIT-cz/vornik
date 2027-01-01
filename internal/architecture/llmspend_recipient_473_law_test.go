package architecture

// GitHub #473 (GDPR data-subject rights design §4.24): every production
// usage recorder names the recipient each call reached, so a data subject's
// recipients report (Art 19, Art 15(1)(c)) can list it. llmspend cannot
// resolve it (it may not import internal/chat), so each llmspend.New passes
// llmspend.WithRecipients over the daemon's router; this law refuses one
// that does not. The runtime guard (vornik_llm_usage_missing_recipient_total)
// counts a row that still has none.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

func TestLLMSpendRecordersNameTheirRecipients(t *testing.T) {
	root := moduleRoot(t)
	var missing []string
	scanned, literals := 0, 0
	for _, sub := range []string{"internal", "cmd"} {
		base := filepath.Join(root, sub)
		if _, err := os.Stat(base); err != nil {
			continue
		}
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
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/llmspend/") {
				return nil // the seam's own code
			}
			fset := token.NewFileSet()
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				return perr // #334 item 6: an unread file is not a clean one
			}
			scanned++
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || !isSel(call.Fun, "llmspend", "New") {
					return true
				}
				literals++
				for _, arg := range call.Args {
					if c, ok := arg.(*ast.CallExpr); ok && isSel(c.Fun, "llmspend", "WithRecipients") {
						return true
					}
				}
				missing = append(missing, rel+":"+itoaLaw(fset.Position(call.Pos()).Line))
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
	requireExamined(t, "llmspend recipient law", "production Go files", scanned, 100)
	requireExamined(t, "llmspend recipient law", "llmspend.New calls", literals, 5)
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("%s: llmspend.New without llmspend.WithRecipients(func(m string) string { return chat.RecipientFor(provider, m) }) (GDPR design §4.24)", m)
	}
}

func itoaLaw(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func isSel(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

// recipientByModel lists the usage rows whose recipient is looked up from the
// model name, with the reason. Every other row is written from a reply.
var recipientByModel = map[string]string{
	"internal/executor/artifacts.go": "the agent reports its step's usage under its role's model name, which is the name that was routed",
}

// GitHub #819: a reply's model name is the server's choice, so a lookup by it
// can name a provider that never got the prompt. A row that takes the
// provider's cost from a reply must take the recipient from it too.
func TestLLMSpendInputsFromAReplyCarryItsRecipient(t *testing.T) {
	root := moduleRoot(t)
	examined := 0
	used := map[string]bool{}
	base := filepath.Join(root, "internal")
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
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		// The metrics structs in between (graph stages, the judge) are covered
		// here: a file that reads a reply's cost reads its recipient too.
		readsCost, readsRecipient := false, false
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.SelectorExpr); ok && x.Sel.Name == "Usage" && sel.Sel.Name == "ProviderCostUSD" {
					readsCost = true
				}
				readsRecipient = readsRecipient || sel.Sel.Name == "Recipient"
			}
			return true
		})
		if readsCost && !readsRecipient && recipientByModel[rel] == "" && !strings.HasPrefix(rel, "internal/chat/") {
			t.Errorf("%s reads a reply's ProviderCostUSD but not its Recipient (GitHub #819)", rel)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isSel(lit.Type, "llmspend", "Input") {
				return true
			}
			fields := map[string]bool{}
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok {
						fields[id.Name] = true
					}
				}
			}
			if !fields["ProviderCostUSD"] {
				return true
			}
			examined++
			if fields["Recipient"] {
				return true
			}
			if recipientByModel[rel] != "" {
				used[rel] = true
				return true
			}
			t.Errorf("%s:%d: llmspend.Input takes ProviderCostUSD but no Recipient; pass the reply's Recipient (GitHub #819)", rel, fset.Position(lit.Pos()).Line)
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	requireExamined(t, "llmspend reply recipient law", "llmspend.Input literals with a provider cost", examined, 10)
	for f := range recipientByModel {
		if !used[f] {
			t.Errorf("%s no longer needs its recipientByModel entry; remove it", f)
		}
	}
}
