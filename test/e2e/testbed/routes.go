//go:build e2e_http || e2e_ui

package testbed

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Routes reads the addresses a package serves from its source: every pattern
// given to a mux ("/spend"), and every piece of an address that a function
// behind such a pattern compares with ("projectRouter /config"). A handler
// cannot be reached without one of the two, so a new one shows up here. A
// pattern that is no text and no constant of the package is its expression in
// brackets.
func Routes(t testing.TB, dir string) (patterns, pieces []string) {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(repoRoot(), dir, "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no source in %s: %v", dir, err)
	}
	r := &routeReader{t: t, consts: map[string]ast.Expr{}, funcs: map[string][]*ast.FuncDecl{}, seen: map[string]bool{}}
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok && len(v.Names) == len(v.Values) {
						for i, n := range v.Names {
							r.consts[n.Name] = v.Values[i]
						}
					}
				}
			case *ast.FuncDecl:
				if d.Body != nil {
					r.funcs[d.Name.Name] = append(r.funcs[d.Name.Name], d)
				}
			}
		}
	}
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			if f := calledName(call); f != "mux.HandleFunc" && f != "mux.Handle" {
				return true
			}
			p, ok := r.text(call.Args[0])
			if !ok {
				p = "(" + types.ExprString(call.Args[0]) + ")"
			}
			patterns = append(patterns, p)
			if strings.HasSuffix(p, "/") {
				r.follow(p, call.Args[1])
			}
			return true
		})
	}
	sort.Strings(patterns)
	sort.Strings(r.pieces)
	return patterns, r.pieces
}

type routeReader struct {
	t      testing.TB
	consts map[string]ast.Expr
	funcs  map[string][]*ast.FuncDecl
	seen   map[string]bool // functions read, and pieces found
	pieces []string
}

// follow reads what the handler expression h leads to: a function written in
// place, or each function it names, also inside a wrapper.
func (r *routeReader) follow(owner string, h ast.Expr) {
	ast.Inspect(h, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			r.read(owner, n.Body)
			return false
		case *ast.SelectorExpr:
			r.enter(n.Sel.Name)
		case *ast.Ident:
			r.enter(n.Name)
		}
		return true
	})
}

func (r *routeReader) enter(name string) {
	if r.seen["func "+name] {
		return
	}
	r.seen["func "+name] = true
	for _, f := range r.funcs[name] {
		if takesRequest(f.Type) {
			r.read(name, f.Body)
		}
	}
}

func takesRequest(f *ast.FuncType) bool {
	for _, p := range f.Params.List {
		if star, ok := p.Type.(*ast.StarExpr); ok {
			if s, ok := star.X.(*ast.SelectorExpr); ok && s.Sel.Name == "Request" {
				return true
			}
		}
	}
	return false
}

// read collects what a body compares with, and goes on into the functions it
// hands the request to.
func (r *routeReader) read(owner string, body ast.Node) {
	ast.Inspect(body, func(n ast.Node) bool {
		var compared []ast.Expr
		part := false // compared with a part of the address, so a word is a piece too
		switch n := n.(type) {
		case *ast.SwitchStmt:
			for _, c := range n.Body.List {
				compared = append(compared, c.(*ast.CaseClause).List...)
			}
			part = n.Tag != nil && addressPart(n.Tag)
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				compared, part = []ast.Expr{n.X, n.Y}, addressPart(n.X) || addressPart(n.Y)
			}
		case *ast.CallExpr:
			switch calledName(n) {
			case "strings.HasPrefix", "strings.HasSuffix", "strings.Contains", "strings.Index",
				"strings.CutPrefix", "strings.CutSuffix", "strings.Cut", "strings.TrimSuffix", "strings.TrimPrefix":
				compared = n.Args[1:]
			}
			for _, a := range n.Args {
				if id, ok := a.(*ast.Ident); ok && id.Name == "r" {
					r.follow(owner, n.Fun)
				}
			}
		}
		for _, e := range compared {
			if s, ok := r.text(e); ok && (part || strings.Contains(s, "/")) && strings.Trim(s, "/") != "" && !r.seen[owner+" "+s] {
				r.seen[owner+" "+s] = true
				r.pieces = append(r.pieces, owner+" "+s)
			}
		}
		return true
	})
}

// addressPart says whether an expression is, by its name, a part of the path.
func addressPart(e ast.Expr) bool {
	if i, ok := e.(*ast.IndexExpr); ok {
		e = i.X
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	switch id.Name {
	case "path", "rest", "remaining", "suffix", "sub", "action", "verb", "op", "tail", "parts", "segs", "segments", "id", "name", "p":
		return true
	}
	return false
}

// text is the value of a string literal, a constant of the package, or a sum
// of these.
func (r *routeReader) text(e ast.Expr) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.Ident:
		if v := r.consts[e.Name]; v != nil {
			return r.text(v)
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			a, ok := r.text(e.X)
			b, ok2 := r.text(e.Y)
			return a + b, ok && ok2
		}
	}
	return "", false
}

func calledName(c *ast.CallExpr) string {
	if s, ok := c.Fun.(*ast.SelectorExpr); ok {
		if x, ok := s.X.(*ast.Ident); ok {
			return x.Name + "." + s.Sel.Name
		}
	}
	return ""
}
