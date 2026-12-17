package main

// Environment-variable coverage (#1118; docs-publishing-design.md, Amendment
// 2026-12-14, "The change" §6).

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/config"
)

var envNameRE = regexp.MustCompile(`^VORNIK_[A-Z0-9_]+$`)

// envScan is what the non-test Go code names: whole-value VORNIK_ literals
// (names), those ending in "_" (prefixes of a name family the code completes
// at run time, exempt) and concatenations onto the bare "VORNIK_" or onto a
// whole name (names built out of sight, refused).
type envScan struct {
	names, prefixes, built []string
}

// scanEnvLiterals parses every non-test .go file under the given directories
// of root. Only string literals are read; a name held in a constant is seen
// in the constant's declaration.
func scanEnvLiterals(root string, dirs []string) (envScan, error) {
	names, prefixes := map[string]bool{}, map[string]bool{}
	var s envScan
	for _, d := range dirs {
		err := filepath.WalkDir(filepath.Join(root, d), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			built, err := scanEnvFile(path, rel, names, prefixes)
			s.built = append(s.built, built...)
			return err
		})
		if err != nil {
			return s, err
		}
	}
	s.names, s.prefixes = sortedKeys(names), sortedKeys(prefixes)
	return s, nil
}

// scanEnvFile records one file's names and prefixes and returns its
// concatenations that build a name out of sight.
func scanEnvFile(path, rel string, names, prefixes map[string]bool) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var built []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			recordEnvLiteral(x, names, prefixes)
		case *ast.BinaryExpr:
			if x.Op == token.ADD && (vornikPrefixLit(x.X) || vornikPrefixLit(x.Y)) {
				built = append(built, fmt.Sprintf("%s:%d: \"VORNIK_...\" + ...", rel, fset.Position(x.Pos()).Line))
			}
		}
		return true
	})
	return built, nil
}

func recordEnvLiteral(b *ast.BasicLit, names, prefixes map[string]bool) {
	v, ok := stringLit(b)
	if !ok || !envNameRE.MatchString(v) {
		return
	}
	if strings.HasSuffix(v, "_") {
		prefixes[v] = true
	} else {
		names[v] = true
	}
}

func stringLit(e ast.Expr) (string, bool) {
	b, ok := e.(*ast.BasicLit)
	if !ok || b.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(b.Value)
	return v, err == nil
}

// vornikPrefixLit reports a literal that a concatenation turns into a name
// the scan cannot see: the bare "VORNIK_", or a whole name being extended.
// A family prefix ("VORNIK_WEBHOOK_TS_HEADER_" + source) is exempt like any
// prefix; an assignment ("VORNIK_URL=" + v) or prose names nothing new.
func vornikPrefixLit(e ast.Expr) bool {
	v, ok := stringLit(e)
	return ok && (v == "VORNIK_" || (envNameRE.MatchString(v) && !strings.HasSuffix(v, "_")))
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// envTables are the three lists a name can be decided in.
type envTables struct {
	overrides map[string]bool   // envOverrides: decided by the config key's tag
	public    map[string]string // publicEnv: name -> description
	internal  map[string]string // internalEnv: name -> reason
}

func loadEnvTables() envTables {
	t := envTables{overrides: map[string]bool{}, public: map[string]string{}, internal: map[string]string{}}
	for n := range config.EnvOverrideNames() {
		t.overrides[n] = true
	}
	for _, e := range config.PublicEnv() {
		t.public[e.Name] = e.Text
	}
	for _, e := range config.InternalEnv() {
		t.internal[e.Name] = e.Text
	}
	return t
}

type envResult struct {
	examined, prefixes, overrides, public, internal, base int
	errs                                                  []string
	undecided                                             []string
}

func (r envResult) line() string {
	return fmt.Sprintf("env coverage: examined %d names (%d prefixes exempt), overrides %d, public %d, internal %d, baseline %d",
		r.examined, r.prefixes, r.overrides, r.public, r.internal, r.base)
}

// coverEnv checks every scanned name against the three lists and the
// baseline: exactly one decision each, a reason for every internal entry,
// no stale baseline line and no name built at run time.
func coverEnv(s envScan, t envTables, baseline []string) envResult {
	r := envResult{examined: len(s.names), prefixes: len(s.prefixes)}
	for _, b := range s.built {
		r.errs = append(r.errs, b+": builds a VORNIK_ name at run time; read it through a literal the check can see")
	}
	inBase := map[string]bool{}
	for _, k := range baseline {
		inBase[k] = true
	}
	read := map[string]bool{}
	for _, n := range s.names {
		read[n] = true
		_, pub := t.public[n]
		_, in := t.internal[n]
		lists := 0
		for _, ok := range []bool{t.overrides[n], pub, in} {
			if ok {
				lists++
			}
		}
		switch {
		case lists > 1:
			r.errs = append(r.errs, n+": listed in more than one of envOverrides, publicEnv, internalEnv")
		case lists == 1 && inBase[n]:
			r.errs = append(r.errs, fmt.Sprintf("baseline line %q: the name now has a decision; delete the line", n))
		case t.overrides[n]:
			r.overrides++
		case pub:
			r.public++
		case in:
			r.internal++
		case inBase[n]:
			r.base++
			r.undecided = append(r.undecided, n)
		default:
			r.undecided = append(r.undecided, n)
			r.errs = append(r.errs, n+": no decision; add it to publicEnv with a description or internalEnv with a reason")
		}
	}
	for _, n := range sortedKeys(keysOf(t.internal)) {
		if err := config.ValidReason(t.internal[n]); err != nil {
			r.errs = append(r.errs, n+": "+err.Error())
		}
		if !read[n] {
			r.errs = append(r.errs, n+": listed in internalEnv but not read by the code; remove it")
		}
	}
	for _, n := range sortedKeys(keysOf(t.public)) {
		if !read[n] {
			r.errs = append(r.errs, n+": listed in publicEnv but not read by the code; remove it")
		}
	}
	for _, k := range baseline {
		if !read[k] {
			r.errs = append(r.errs, fmt.Sprintf("baseline line %q: no longer read by the code; delete the line", k))
		}
	}
	return r
}

func keysOf(m map[string]string) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// envPage is the published environment reference.
const envPage = "docs/public/reference/environment.md"

type envRow struct{ name, text string }

// renderEnvPage lists the override variables of published config keys and
// the public variables that override no key, each sorted by name, and says
// what the coverage check cannot see.
func renderEnvPage(overrides map[string]string, public []envRow) string {
	var b strings.Builder
	b.WriteString("# Environment variable reference\n\n")
	b.WriteString("vornik reads the environment variables below. An override wins over the key it names in `config.yaml`; `vornikctl config show --provenance` shows which one supplied each value on the running daemon. This list is checked against the daemon's source on every build. It covers names the code spells out in full; a name built at run time is refused by that check, and the agent image's own scripts are outside it.\n\n")
	b.WriteString("## Overrides of configuration keys\n\n")
	if len(overrides) == 0 {
		b.WriteString("No override is documented yet.\n\n")
	} else {
		b.WriteString("| Variable | Overrides |\n|---|---|\n")
		names := make([]string, 0, len(overrides))
		for n := range overrides {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(&b, "| `%s` | `%s` |\n", n, overrides[n])
		}
		b.WriteString("\n")
	}
	b.WriteString("## Other variables\n\n")
	if len(public) == 0 {
		b.WriteString("No other variable is documented yet.\n")
		return b.String()
	}
	rows := append([]envRow(nil), public...)
	sort.Slice(rows, func(i, j int) bool { return rows[i].name < rows[j].name })
	b.WriteString("| Variable | Description |\n|---|---|\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "| `%s` | %s |\n", r.name, escapePipes(r.text))
	}
	return b.String()
}

// envPageInputs gathers the page's rows: overrides whose config key has a
// row on the configuration reference, and the publicEnv entries.
func envPageInputs() (map[string]string, []envRow) {
	documented := map[string]bool{}
	for _, r := range collectDocRows(reflect.ValueOf(config.DefaultConfig())) {
		documented[r.key] = true
	}
	overrides := map[string]string{}
	for n, key := range config.EnvOverrideNames() {
		if documented[key] {
			overrides[n] = key
		}
	}
	var public []envRow
	for _, e := range config.PublicEnv() {
		public = append(public, envRow{e.Name, e.Text})
	}
	return overrides, public
}

func writeEnvPage(root string, deny []string) {
	overrides, public := envPageInputs()
	writePage(filepath.Join(root, envPage), genHeader+renderEnvPage(overrides, public), deny)
}
