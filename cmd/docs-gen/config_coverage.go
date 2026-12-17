package main

// docs-gen coverage (#1118; docs-publishing-design.md, Amendment
// 2026-12-14, "The change" §2 and §4): every configuration key has exactly
// one decision. A doc tag publishes it; an internal:"<reason>" tag keeps it
// off the page with a reason; during the transition, a line in its
// surface's baseline file defers the decision. The gate prints how many
// keys it examined, so a pass is never silent about what it covered.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"vornik.io/vornik/internal/config"
)

type surfaceResult struct {
	name                                           string
	examined, withheld, documented, internal, base int
	rendered                                       int      // -1 when the surface has no page yet
	undecided                                      []string // keys with neither tag, in or out of the baseline
	withheldIn                                     map[string]bool
	errs                                           []string
}

// line is the gate's one-line report for a surface.
func (r surfaceResult) line() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s coverage: examined %d", r.name, r.examined)
	if r.withheld > 0 {
		var secs []string
		for sec := range r.withheldIn {
			secs = append(secs, sec)
		}
		sort.Strings(secs)
		fmt.Fprintf(&b, " (withheld %d: %s)", r.withheld, strings.Join(secs, ", "))
	}
	fmt.Fprintf(&b, ", documented %d", r.documented)
	if r.rendered >= 0 {
		fmt.Fprintf(&b, ", rendered %d", r.rendered)
	}
	fmt.Fprintf(&b, ", internal %d, baseline %d", r.internal, r.base)
	return b.String()
}

// coverSurface checks every key WalkKeys (list and map elements open)
// yields for v against the tags and the surface's baseline. withheld, when
// not nil, reports keys the page leaves out; they are examined like any
// other key, since the withholding applies only to the page.
func coverSurface(name string, v reflect.Value, baseline []string, withheld func(key string) bool) surfaceResult {
	r := surfaceResult{name: name, rendered: -1}
	inBase := map[string]bool{}
	for _, k := range baseline {
		inBase[k] = true
	}
	seen := map[string]bool{}
	config.WalkKeys(v, true, func(key string, f reflect.StructField, _ reflect.Value) {
		seen[key] = true
		r.examined++
		if withheld != nil && withheld(key) {
			r.withheld++
			if r.withheldIn == nil {
				r.withheldIn = map[string]bool{}
			}
			r.withheldIn[config.TopLevelKey(key)] = true
		}
		doc, hasDoc := f.Tag.Lookup("doc")
		reason, hasInternal := f.Tag.Lookup("internal")
		hasDoc = hasDoc && doc != ""
		switch {
		case hasDoc && hasInternal:
			r.errs = append(r.errs, key+": both a doc and an internal tag; keep one")
		case hasInternal:
			if err := config.ValidReason(reason); err != nil {
				r.errs = append(r.errs, key+": "+err.Error())
				return
			}
			r.internal++
			if inBase[key] {
				r.errs = append(r.errs, fmt.Sprintf("baseline line %q: the key now has a tag; delete the line", key))
			}
		case hasDoc:
			r.documented++
			if inBase[key] {
				r.errs = append(r.errs, fmt.Sprintf("baseline line %q: the key now has a tag; delete the line", key))
			}
		case inBase[key]:
			r.base++
			r.undecided = append(r.undecided, key)
		default:
			r.undecided = append(r.undecided, key)
			r.errs = append(r.errs, key+": neither a doc nor an internal tag; add a description (doc) or a reason (internal)")
		}
	})
	for _, k := range baseline {
		if !seen[k] {
			r.errs = append(r.errs, fmt.Sprintf("baseline line %q: no longer a key; delete the line", k))
		}
	}
	return r
}

// readBaseline reads one key per line; a missing file is an empty baseline.
func readBaseline(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(raw)), nil
}

// writeBaseline writes a missing baseline file, sorted; it never overwrites
// one, because a baseline only shrinks, by hand.
func writeBaseline(path string, keys []string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("baseline %s exists; shorten it by hand", path)
	}
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	return os.WriteFile(path, []byte(strings.Join(sorted, "\n")+"\n"), 0o644)
}

// releaseCheck refuses a release while any baseline has a line.
func releaseCheck(baselines map[string][]string) error {
	var open []string
	for name, lines := range baselines {
		if len(lines) > 0 {
			open = append(open, fmt.Sprintf("%s (%d lines)", name, len(lines)))
		}
	}
	if len(open) == 0 {
		return nil
	}
	sort.Strings(open)
	return fmt.Errorf("release refused: baselines still have undecided keys: %s", strings.Join(open, ", "))
}

// baselineDir holds one baseline file per surface while the transition runs.
const baselineDir = "scripts/config-doc-baseline"

// runCoverage is the verb: `docs-gen coverage [--write-baseline|--release]`.
// Plain, it checks every surface and fails on an undecided key outside the
// baseline, a key with both tags, an empty reason, or a stale baseline
// line. --write-baseline writes the baseline files that do not exist yet;
// --release also refuses while any baseline file has a line. Exit status 0
// passes, 1 fails, 2 is a usage error.
// say and sayf write one report line; a failed write to the terminal has
// nowhere better to go, so it is dropped on purpose.
func say(w io.Writer, a ...any)                 { _, _ = fmt.Fprintln(w, a...) }
func sayf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

func runCoverage(root string, args []string, stdout, stderr io.Writer) int {
	var writeBase, release bool
	for _, a := range args {
		switch a {
		case "--write-baseline":
			writeBase = true
		case "--release":
			release = true
		default:
			say(stderr, "usage: docs-gen coverage [--write-baseline|--release]")
			return 2
		}
	}
	if writeBase && release {
		say(stderr, "docs-gen coverage: --write-baseline is refused together with --release")
		return 2
	}
	type surface struct {
		name     string
		v        reflect.Value
		withheld func(string) bool
		rendered func() int
	}
	defaults := reflect.ValueOf(config.DefaultConfig())
	withheld := func(k string) bool { return publicDocExcludedSections[config.TopLevelKey(k)] }
	surfaces := []surface{
		{"config", defaults, withheld, func() int { return len(collectDocRows(defaults)) }},
	}
	for _, p := range registryPages {
		v := p.v
		name := strings.TrimSuffix(filepath.Base(p.path), "-file.md")
		surfaces = append(surfaces, surface{name, v, withheld, func() int { return countDocRows(v) }})
	}
	failed := false
	baselines := map[string][]string{}
	for _, s := range surfaces {
		path := filepath.Join(root, baselineDir, s.name+".txt")
		base, err := readBaseline(path)
		if err != nil {
			say(stderr, "docs-gen coverage:", err)
			return 1
		}
		r := coverSurface(s.name, s.v, base, s.withheld)
		r.rendered = s.rendered()
		if writeBase && len(base) == 0 {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				say(stderr, "docs-gen coverage:", err)
				return 1
			}
			if err := writeBaseline(path, r.undecided); err != nil {
				say(stderr, "docs-gen coverage:", err)
				return 1
			}
			sayf(stdout, "wrote %s (%d keys)\n", path, len(r.undecided))
			base = r.undecided
			r = coverSurface(s.name, s.v, base, s.withheld)
			r.rendered = s.rendered()
		}
		baselines[s.name] = base
		say(stdout, r.line())
		for _, e := range r.errs {
			sayf(stderr, "docs-gen coverage: %s: %s\n", s.name, e)
		}
		if len(r.errs) > 0 {
			failed = true
		}
	}
	// Environment variables: the names the non-test code reads.
	envPath := filepath.Join(root, baselineDir, "env.txt")
	envBase, err := readBaseline(envPath)
	if err != nil {
		say(stderr, "docs-gen coverage:", err)
		return 1
	}
	scan, err := scanEnvLiterals(root, []string{"internal", "cmd"})
	if err != nil {
		say(stderr, "docs-gen coverage:", err)
		return 1
	}
	tables := loadEnvTables()
	er := coverEnv(scan, tables, envBase)
	if writeBase && len(envBase) == 0 {
		if err := writeBaseline(envPath, er.undecided); err != nil {
			say(stderr, "docs-gen coverage:", err)
			return 1
		}
		sayf(stdout, "wrote %s (%d names)\n", envPath, len(er.undecided))
		envBase = er.undecided
		er = coverEnv(scan, tables, envBase)
	}
	baselines["env"] = envBase
	say(stdout, er.line())
	for _, e := range er.errs {
		sayf(stderr, "docs-gen coverage: env: %s\n", e)
	}
	if len(er.errs) > 0 {
		failed = true
	}
	if release {
		if err := releaseCheck(baselines); err != nil {
			say(stderr, "docs-gen coverage:", err)
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

// countDocRows is the number of rows a registry page renders.
func countDocRows(v reflect.Value) int {
	n := 0
	docRowsOf(v, func(string, reflect.StructField, reflect.Value, bool) { n++ })
	return n
}
