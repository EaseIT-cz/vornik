package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// rawKeyReaders is every function that may read the caller's raw API key from
// the request, and what it does with it: compare it, hash it, or test that one
// was presented. None may store, log or return it. A record of who acted uses
// api.RequestPrincipal.
var rawKeyReaders = map[string]string{
	"internal/api/admin_class_auth.go IsAdminClassRequest":        "compare: is it an administrator's key",
	"internal/api/companion_mcp.go resolveCompanionKey":           "hash: looks the key's row up",
	"internal/api/cpc_handlers.go requireAdminGate":               "compare: is it an administrator's key",
	"internal/api/doctor_ack_handler.go ackActor":                 "test: was a key presented",
	"internal/api/execution_live.go resolveLiveCaller":            "hash: a live stream looks the key up again on every tick",
	"internal/api/middleware.go apiKeyPrincipalFromContext":       "hash: the fingerprint that records hold",
	"internal/api/reminders_handlers.go ListReminders":            "compare: is it an administrator's key",
	"internal/api/reminders_handlers.go reminderVisibleToRequest": "compare: is it an administrator's key",
	"internal/api/task_principal.go TaskPrincipal":                "hash: the id of a static key",
	"internal/service/container_http.go wrapUIAdminGate":          "compare: the admin gate hashes it for the principal",
	"internal/ui/operator_accounts.go operatorCapable":            "compare: is it an administrator's key",
}

// GitHub #1431: two handlers took the raw key for the name of the caller and
// stored it, for seven months. rawKeyReaders lists every function that names
// APIKeyFromContext, each with its reason. The law does not follow the value
// further, and does not see a key read another way: from the header, or as
// auth.Credential.BearerToken inside the authentication backends.
func TestRawAPIKeyReadersAreAClosedList_1431(t *testing.T) {
	root, _ := moduleRootAndPath(t)
	files := nonTestGoFiles(t)
	seen := map[string]bool{}
	for _, rel := range files {
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, rel), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			where := rel + " (package level)"
			if fn, ok := d.(*ast.FuncDecl); ok {
				where = rel + " " + fn.Name.Name
			}
			ast.Inspect(d, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "APIKeyFromContext" {
					seen[where] = true
				}
				return true
			})
		}
	}
	delete(seen, "internal/api/middleware.go APIKeyFromContext") // its declaration
	for where := range seen {
		if rawKeyReaders[where] == "" {
			t.Errorf("%s reads the raw API key: use RequestPrincipal for a record of who acted, or list it in rawKeyReaders with its reason", where)
		}
	}
	for where := range rawKeyReaders {
		if !seen[where] && enterpriseTree(root) {
			t.Errorf("rawKeyReaders lists %q, which no longer reads the key: remove it", where)
		}
	}
	requireExamined(t, "raw API key law", "functions that read the raw key", len(seen), 5)
}
