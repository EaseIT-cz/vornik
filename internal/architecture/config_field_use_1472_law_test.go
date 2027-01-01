package architecture

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// GitHub #1472: identity.channel_compat and blackbox.replay_safe_tools were
// parsed, checked and documented, and nothing used them. An operator who wrote
// them down was told they were in force.
//
// The law: the field of every documented key is read somewhere that uses it.
// Reading, checking, filling in, showing or editing the configuration is not a
// use. A read inside internal/config or internal/registry counts when code
// outside those two packages reaches that function.
//
// What it cannot see: a value that is copied into a field nobody reads, and a
// value that is only logged. It finds the key that nobody touches.

// setUpFunc names the functions of the configuration packages that check,
// default, copy or show a value.
var setUpFunc = regexp.MustCompile(`(?i)valid|defaults$|^default|^load|provenance|marshal|render|describe|snapshot|clone|diff|redact|warn|lint|doctor|equal|skew`)

// setUpPlace names the files and packages that do nothing else.
var setUpPlace = regexp.MustCompile(`internal/cli/|internal/ui/|internal/docs|internal/templates/|internal/onboarding/|cmd/docs-gen|cmd/lint|cmd/skills-site|/doctor_|featuredoctor/|secrethygiene|config_skew|config/(env_overrides|restart_only|loader|provenance|snapshot|walk)`)

type fieldUse struct {
	uses map[string]bool            // a field, read where it is used
	in   map[string]map[string]bool // a configuration function -> the fields it reads and the functions it calls
	live map[string]bool            // configuration functions reached from outside
}

// place is a declaration's file and line. Objects cannot be compared: a package
// sees another one's through export data, as different objects.
func place(fset *token.FileSet, o types.Object) string {
	p := fset.Position(o.Pos())
	return fmt.Sprintf("%s:%d", p.Filename, p.Line)
}

// add walks one package's files. holder says whether it is a configuration
// package.
func (u *fieldUse) add(fset *token.FileSet, info *types.Info, files []*ast.File, holder bool) {
	for _, f := range files {
		if setUpPlace.MatchString(fset.Position(f.Pos()).Filename) {
			continue
		}
		for _, d := range f.Decls {
			from, fn := "", (*types.Func)(nil)
			if decl, ok := d.(*ast.FuncDecl); ok {
				fn, _ = info.Defs[decl.Name].(*types.Func)
				if holder && setUpFunc.MatchString(decl.Name.Name) {
					continue
				}
			}
			if holder && fn != nil {
				from = place(fset, fn)
			}
			skip := map[ast.Node]bool{}
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt: // a write is no read
					for _, l := range x.Lhs {
						skip[ast.Unparen(l)] = true
					}
				case *ast.IfStmt: // if x.F <= 0 { x.F = 5 }
					for _, name := range fillsIn(info, fset, x) {
						ast.Inspect(x.Cond, func(c ast.Node) bool {
							if s, ok := c.(*ast.SelectorExpr); ok && info.Uses[s.Sel] != nil && place(fset, info.Uses[s.Sel]) == name {
								skip[s] = true
							}
							return true
						})
					}
				case *ast.SelectorExpr:
					if v, ok := info.Uses[x.Sel].(*types.Var); ok && v.IsField() && !skip[x] {
						u.note(from, place(fset, v))
					}
				case *ast.Ident:
					if g, ok := info.Uses[x].(*types.Func); ok {
						if from != "" {
							u.note(from, place(fset, g.Origin()))
						} else {
							u.live[place(fset, g.Origin())] = true
						}
					}
				}
				return true
			})
		}
	}
}

func (u *fieldUse) note(from, what string) {
	if from == "" {
		u.uses[what] = true
		return
	}
	if u.in[from] == nil {
		u.in[from] = map[string]bool{}
	}
	u.in[from][what] = true
}

// fillsIn lists the fields an if statement only gives a value to.
func fillsIn(info *types.Info, fset *token.FileSet, x *ast.IfStmt) (out []string) {
	if x.Else != nil {
		return nil
	}
	for _, s := range x.Body.List {
		a, ok := s.(*ast.AssignStmt)
		if !ok || len(a.Lhs) != 1 {
			return nil
		}
		l, ok := ast.Unparen(a.Lhs[0]).(*ast.SelectorExpr)
		if !ok || info.Uses[l.Sel] == nil {
			return nil
		}
		out = append(out, place(fset, info.Uses[l.Sel]))
	}
	return out
}

// settle adds what the reached configuration functions read.
func (u *fieldUse) settle() {
	todo := make([]string, 0, len(u.live))
	for f := range u.live {
		todo = append(todo, f)
	}
	for len(todo) > 0 {
		f := todo[0]
		todo = todo[1:]
		for what := range u.in[f] {
			u.uses[what] = true
			if !u.live[what] {
				u.live[what] = true
				todo = append(todo, what)
			}
		}
	}
}

// unusedKeys returns the keys under t whose field nothing uses, and how many
// keys it looked at. A key that holds other keys is looked at through them.
func (u *fieldUse) unusedKeys(fset *token.FileSet, t types.Type, prefix string) (unused []string, examined int) {
	seen := map[types.Type]bool{}
	var walk func(types.Type, string) int
	walk = func(t types.Type, prefix string) int {
		many := ""
		for {
			switch v := t.Underlying().(type) {
			case *types.Pointer:
				t = v.Elem()
				continue
			case *types.Slice:
				t, many = v.Elem(), "[]"
				continue
			case *types.Map:
				t, many = v.Elem(), "[]"
				continue
			}
			break
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok || seen[t] {
			return 0
		}
		seen[t] = true
		defer delete(seen, t)
		if prefix != "" {
			prefix += many + "."
		}
		keys := 0
		for i := range st.NumFields() {
			f, tag := st.Field(i), reflect.StructTag(st.Tag(i))
			name, opts, _ := strings.Cut(tag.Get("yaml"), ",")
			if name == "-" || !f.Exported() || (name == "" && opts != "inline") {
				continue
			}
			keys++
			if name == "" {
				walk(f.Type(), strings.TrimSuffix(prefix, "."))
				continue
			}
			if walk(f.Type(), prefix+name) > 0 {
				continue
			}
			examined++
			if !u.uses[place(fset, f.Origin())] {
				unused = append(unused, prefix+name)
			}
		}
		return keys
	}
	walk(t, prefix)
	return unused, examined
}

const configFieldBaseline = "config_field_use_baseline.txt"

func TestEverySettingIsUsed_1472(t *testing.T) {
	root, module := moduleRootAndPath(t)
	if !enterpriseTree(root) {
		t.Skip("Community has keys that only the Enterprise edition uses; the law runs on the Enterprise tree")
	}
	holders := []string{module + "/internal/config", module + "/internal/registry"}

	list := exec.Command("go", "list", "./cmd/...", "./internal/...")
	list.Dir = root
	var stderr bytes.Buffer
	list.Stderr = &stderr
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.Bytes())
	}
	load := strings.Fields(string(out))
	requireExamined(t, "setting-use law", "packages", len(load), 250)

	u := &fieldUse{uses: map[string]bool{}, in: map[string]map[string]bool{}, live: map[string]bool{}}
	types4 := map[string]types.Type{}
	fset := token.NewFileSet()
	// In parts, so that only one part's syntax is in memory. A package outside the
	// part comes from the build cache as export data.
	for part := range slices.Chunk(load, 40) {
		pkgs, err := packages.Load(&packages.Config{Dir: root, Fset: fset, Mode: packages.NeedName | packages.NeedFiles |
			packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedExportFile |
			packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo}, part...)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pkgs {
			for _, e := range p.Errors {
				t.Fatalf("%s: %v", p.PkgPath, e)
			}
			u.add(fset, p.TypesInfo, p.Syntax, slices.Contains(holders, p.PkgPath))
			for _, h := range []struct{ pkg, typ, file string }{
				{holders[0], "Config", "config.yaml"}, {holders[1], "Project", "project"},
				{holders[1], "Swarm", "swarm"}, {holders[1], "Workflow", "workflow"},
			} {
				if p.PkgPath == h.pkg {
					types4[h.file] = p.Types.Scope().Lookup(h.typ).Type()
				}
			}
		}
	}
	u.settle()

	var unused []string
	for _, h := range []struct {
		file  string
		floor int
	}{{"config.yaml", 700}, {"project", 300}, {"swarm", 50}, {"workflow", 120}} {
		keys, n := u.unusedKeys(fset, types4[h.file], "")
		requireExamined(t, "setting-use law", h.file+" keys", n, h.floor)
		for _, k := range keys {
			unused = append(unused, h.file+" "+k)
		}
	}

	raw, err := os.ReadFile(filepath.Join(root, "internal", "architecture", configFieldBaseline))
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, reason, _ := strings.Cut(line, " # ")
		if strings.TrimSpace(reason) == "" {
			t.Errorf("%s: %q gives no reason after \" # \"", configFieldBaseline, line)
		}
		known[strings.TrimSpace(key)] = true
	}
	for _, k := range unused {
		if !known[k] {
			t.Errorf("%s: nothing uses this key. Use it, or remove it; an operator who writes it down is told it is in force", k)
		}
		delete(known, k)
	}
	for k := range known {
		t.Errorf("%s: %s is used now, or gone. Delete the line: the list only gets shorter", configFieldBaseline, k)
	}
}

// The control: a planted key nobody uses is found, in each of the ways a key
// has looked used without being so.
func TestEverySettingIsUsed_1472_FindsAPlantedKey(t *testing.T) {
	const src = `package p
type Inner struct {
	Deep   int ` + "`yaml:\"deep\"`" + `
	Unread int ` + "`yaml:\"unread_inner\"`" + `
}
type Config struct {
	Used      int            ` + "`yaml:\"used\"`" + `
	Unread    int            ` + "`yaml:\"unread\"`" + `
	Checked   int            ` + "`yaml:\"checked\"`" + `
	Filled    int            ` + "`yaml:\"filled\"`" + `
	Written   int            ` + "`yaml:\"written\"`" + `
	Uncalled  int            ` + "`yaml:\"uncalled\"`" + `
	Called    int            ` + "`yaml:\"called\"`" + `
	List      []Inner        ` + "`yaml:\"list\"`" + `
	Hidden    int
}
func (c Config) Validate() bool  { return c.Checked > 0 }
func (c Config) NobodyAsks() int { return c.Uncalled }
func (c Config) Asked() int      { return c.helper() }
func (c Config) helper() int     { return c.Called }
`
	const user = `package main
import "p"
func run(c *p.Config) int {
	if c.Filled == 0 { c.Filled = 5 }
	c.Written = 1
	n := c.Used + c.Asked()
	for _, x := range c.List { n += x.Deep }
	return n
}
`
	fset := token.NewFileSet()
	u := &fieldUse{uses: map[string]bool{}, in: map[string]map[string]bool{}, live: map[string]bool{}}
	made := map[string]*types.Package{}
	for _, p := range []struct{ path, src string }{{"p", src}, {"main", user}} {
		f, err := parser.ParseFile(fset, p.path+".go", p.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}
		conf := types.Config{Importer: importerFunc(func(path string) (*types.Package, error) {
			if made[path] != nil {
				return made[path], nil
			}
			return nil, fmt.Errorf("no package %s", path)
		})}
		pkg, err := conf.Check(p.path, fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatal(err)
		}
		made[p.path] = pkg
		u.add(fset, info, []*ast.File{f}, p.path == "p")
	}
	u.settle()
	got, n := u.unusedKeys(fset, made["p"].Scope().Lookup("Config").Type(), "")
	want := []string{"unread", "checked", "filled", "written", "uncalled", "list[].unread_inner"}
	if n != 9 || !slices.Equal(got, want) {
		t.Fatalf("examined %d keys (want 9), unused %q, want %q", n, got, want)
	}
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }
