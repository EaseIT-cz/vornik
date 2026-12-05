package architecture

// GitHub #1009 (post-quantum readiness design §2.1): Go's crypto/tls offers
// the hybrid post-quantum key exchange X25519MLKEM768 first by default. Two
// things can take it away: a CurvePreferences list in a tls.Config (one that
// omits it drops the hybrid silently), and GODEBUG tlsmlkem=0. This law keeps
// both out of the product. A future need for CurvePreferences lists
// tls.X25519MLKEM768 first and is added to curveSites with its reason.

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

// curveSites are the files allowed to set CurvePreferences, each with its
// reason. None today.
var curveSites = map[string]string{}

// curvePreferenceSites returns where one Go file sets CurvePreferences: a
// composite-literal key or an assignment to a .CurvePreferences field.
func curvePreferenceSites(t *testing.T, path string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok && id.Name == "CurvePreferences" {
				out = append(out, fset.Position(x.Pos()).String())
			}
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "CurvePreferences" {
					out = append(out, fset.Position(x.Pos()).String())
				}
			}
		case *ast.BasicLit:
			// Set by reflection (FieldByName("CurvePreferences")) (review 817c F2).
			if x.Kind == token.STRING && strings.Contains(x.Value, "CurvePreferences") {
				out = append(out, fset.Position(x.Pos()).String()+" (by name)")
			}
		}
		return true
	})
	return out
}

// godebugDisablesHybrid reports a file whose text switches the hybrid off: a
// line that sets GODEBUG, godebug or //go:debug and holds tlsmlkem=0, or, in
// go.mod's block form, any line inside a godebug ( ... ) block that does
// (review 817c F4: a comment naming the setting is not reported).
func godebugDisablesHybrid(text string) bool {
	inBlock := false
	for _, line := range strings.Split(text, "\n") {
		l := strings.ReplaceAll(strings.TrimSpace(line), " ", "")
		switch {
		case strings.HasPrefix(l, "godebug("):
			inBlock = true
		case inBlock && strings.HasPrefix(l, ")"):
			inBlock = false
		}
		if !strings.Contains(l, "tlsmlkem=0") {
			continue
		}
		if inBlock || strings.Contains(l, "GODEBUG") || strings.HasPrefix(l, "godebug") || strings.Contains(l, "//go:debug") {
			return true
		}
	}
	return false
}

// scannedForGodebug says which files can carry a GODEBUG setting into the
// built product or its runtime: go.mod, systemd units and their drop-ins,
// env files a unit loads, compose and other YAML, TOML, container build
// files, shell scripts, and Go source (os.Setenv, //go:debug) (review 817c
// F1).
func scannedForGodebug(rel string) bool {
	base := filepath.Base(rel)
	switch {
	case base == "go.mod",
		strings.HasSuffix(base, ".service"), strings.HasSuffix(base, ".conf"),
		strings.HasSuffix(base, ".env"), base == ".env", strings.HasSuffix(base, ".container"),
		strings.HasSuffix(base, ".yaml"), strings.HasSuffix(base, ".yml"), strings.HasSuffix(base, ".toml"),
		strings.HasPrefix(base, "Containerfile"), strings.HasPrefix(base, "Dockerfile"),
		strings.HasSuffix(base, ".sh"),
		strings.HasSuffix(base, ".go") && !strings.HasSuffix(base, "_test.go"):
		return true
	}
	return false
}

func TestTLSHybridKeyExchangeStaysOn1009(t *testing.T) {
	root := moduleRoot(t)
	var bad []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if repowalk.SkipDir(root, path, d.Name(), "testdata", "vendor", "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") && curveSites[rel] == "" {
			for _, site := range curvePreferenceSites(t, path) {
				bad = append(bad, site+": sets CurvePreferences (list tls.X25519MLKEM768 first and add the file to curveSites with its reason)")
			}
		}
		if scannedForGodebug(rel) {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if godebugDisablesHybrid(string(b)) {
				bad = append(bad, rel+": sets GODEBUG tlsmlkem=0, which switches the hybrid key exchange off")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		t.Error(b)
	}
}

// The detectors see each shape they claim to see.
func TestTLSHybridDetectorsSeeEachShape1009(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "x.go")
	if err := os.WriteFile(src, []byte(`package x

import "crypto/tls"

func a() *tls.Config { return &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}} }

func b(c *tls.Config) { c.CurvePreferences = nil }

func r(v reflect.Value) { v.FieldByName("CurvePreferences") }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := curvePreferenceSites(t, src); len(got) != 3 {
		t.Fatalf("found %d CurvePreferences sites, want the literal, the assignment and the by-name use: %v", len(got), got)
	}
	for _, text := range []string{"godebug tlsmlkem=0\n", "godebug (\n\tdefault=go1.26\n\ttlsmlkem=0\n)\n", "ENV GODEBUG=tlsmlkem=0\n",
		`os.Setenv("GODEBUG", "tlsmlkem=0")`, "Environment=GODEBUG=x509sha1=1,tlsmlkem=0\n", "GODEBUG=tlsmlkem=0\n", "//go:debug tlsmlkem=0\n"} {
		if !godebugDisablesHybrid(text) {
			t.Errorf("not seen: %q", text)
		}
	}
	for _, text := range []string{"godebug tlsmlkem=1\n", "# never set tlsmlkem=0 here\n"} {
		if godebugDisablesHybrid(text) {
			t.Errorf("reported, but it keeps the hybrid on or only names it: %q", text)
		}
	}
	for rel, want := range map[string]bool{"go.mod": true, "deployments/podman/vornik.service": true, "Containerfile.agent": true,
		"scripts/x.sh": true, "internal/a/b.go": true, "internal/a/b_test.go": false, "README.md": false,
		"deployments/vornik.env": true, "contrib/systemd/vornik.service.d/override.conf": true, "deployments/compose.yaml": true} {
		if scannedForGodebug(rel) != want {
			t.Errorf("scannedForGodebug(%q) = %v, want %v", rel, !want, want)
		}
	}
}
