package chat

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #819, code review B1: the reply carries the recipient of the client
// that made the call, because a server may answer with any model name. A leaf
// provider that forgets it would fall back to the lookup by name that recorded
// a paid provider for a local call. So each of the three calls of every type
// that embeds recipientTag returns its replies through sent.
func TestEveryLeafProviderNamesItsRecipient819(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var leaves []string
	calls := map[string]*ast.FuncDecl{}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.TypeSpec:
				st, ok := n.Type.(*ast.StructType)
				if !ok {
					return true
				}
				for _, fld := range st.Fields.List {
					if id, ok := fld.Type.(*ast.Ident); ok && len(fld.Names) == 0 && id.Name == "recipientTag" {
						leaves = append(leaves, n.Name.Name)
					}
				}
			case *ast.FuncDecl:
				if n.Recv != nil {
					if star, ok := n.Recv.List[0].Type.(*ast.StarExpr); ok {
						if id, ok := star.X.(*ast.Ident); ok {
							calls[id.Name+"."+n.Name.Name] = n
						}
					}
				}
			}
			return true
		})
	}
	if len(leaves) != 7 {
		t.Errorf("examined %d leaf providers %v, want the 7 known", len(leaves), leaves)
	}
	for _, leaf := range leaves {
		for _, m := range []string{"Complete", "CompleteWithTools", "CompleteWithToolsStream"} {
			fn := calls[leaf+"."+m]
			if fn == nil {
				t.Errorf("%s has no method %s", leaf, m)
				continue
			}
			if !returnsThroughSent(fn) {
				t.Errorf("%s.%s must return every reply through x.sent, so it names who got the prompt", leaf, m)
			}
		}
	}
}

// returnsThroughSent reports whether every return of fn is x.sent(...), a retry
// through fn itself, or has no reply (nil, err).
func returnsThroughSent(fn *ast.FuncDecl) bool {
	ok, sent := true, 0
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if id, isIdent := n.Results[0].(*ast.Ident); isIdent && id.Name == "nil" {
				return false
			}
			switch calledMethod(n.Results[0]) {
			case "sent":
				sent++
			case fn.Name.Name:
			default:
				ok = false
			}
		}
		return true
	})
	return ok && sent > 0
}

func calledMethod(e ast.Expr) string {
	if call, ok := e.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			return sel.Sel.Name
		}
	}
	return ""
}

// GitHub #819, code review N2: whether a request gets Vertex's thought
// signatures depends on the model name the server is sent, not on the name
// with the route's prefix.
func TestStripPrefix_GeminiIsJudgedByTheNameSent819(t *testing.T) {
	for _, tc := range []struct {
		model, prefix string
		signed        bool
	}{
		{"gw/google/gemini-3-flash", "gw/", true},
		{"gemini-box/qwen", "gemini-box/", false},
	} {
		var body string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
		}))
		p := NewStripPrefixProvider(NewClient(srv.URL, "", tc.model), tc.prefix)
		_, err := p.Complete(context.Background(), []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "1", Type: "function", Function: FunctionCall{Name: "f", Arguments: "{}"}}}},
			{Role: "tool", ToolCallID: "1", Content: "r"},
		})
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(body, "thought_signature"); got != tc.signed {
			t.Errorf("%s: thought signature sent = %t, want %t", tc.model, got, tc.signed)
		}
	}
}

// The recipient is for the ledger only: it names a host inside the operator's
// network, and the chat proxy encodes this struct for its callers.
func TestChatResponse_RecipientIsNeverEncoded819(t *testing.T) {
	raw, err := json.Marshal(ChatResponse{Recipient: "http:192.0.2.10"})
	if err != nil || strings.Contains(string(raw), "192.0.2.10") {
		t.Fatalf("encoded %s, %v", raw, err)
	}
	var got ChatResponse
	if err := json.Unmarshal([]byte(`{"recipient":"local","Recipient":"local"}`), &got); err != nil || got.Recipient != "" {
		t.Fatalf("a server named its own recipient %q, %v", got.Recipient, err)
	}
}

// The kinds the configuration accepts on a route are the kinds the router can
// build, so neither list drops or invents one (GitHub #819, code review B2).
func TestRouteKindsMatchTheReasoningTable819(t *testing.T) {
	var built []string
	for k := range reasoningTable {
		built = append(built, k)
	}
	slices.Sort(built)
	want := slices.Sorted(slices.Values(config.ChatRouteKinds))
	if !slices.Equal(built, want) {
		t.Errorf("the reasoning table has %v, config.ChatRouteKinds %v", built, want)
	}
}
