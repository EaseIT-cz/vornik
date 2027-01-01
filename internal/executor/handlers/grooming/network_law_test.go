package grooming

// GitHub #1113 and #1239, as #633 for text.readability:
// registry.networkFreeSystemHandlers lists this package's handlers as unable
// to reach the network. This test is what makes those entries true: it
// refuses every network import in the package, which reads only the run's own
// artifacts and audit rows.

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var networkImports = []string{
	"net", "net/http", "net/rpc", "net/smtp",
	"vornik.io/vornik/internal/netguard",
	"vornik.io/vornik/internal/mcp",
	"vornik.io/vornik/internal/forge",
	"vornik.io/vornik/internal/spawn",
}

func TestNetworkLaw_NoNetworkImports(t *testing.T) {
	examined := 0
	for _, dir := range []string{"."} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), f, src, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			examined++
			for _, imp := range parsed.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				for _, bad := range networkImports {
					if path == bad || strings.HasPrefix(path, bad+"/") {
						t.Errorf("%s imports %s: the grooming handlers are listed as network-free in registry.networkFreeSystemHandlers", f, path)
					}
				}
			}
		}
	}
	if examined < 1 {
		t.Fatalf("examined %d source files; the law must see this package", examined)
	}
}
