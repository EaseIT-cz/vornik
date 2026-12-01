package agentbench

// GitHub #956 (found at: e2e-lane, the #809 bench journals, 2026-11-28): the
// polyglot prompt says "keeping every existing function name and signature",
// but four imported stubs declared a signature their hidden suite cannot call
// (octal, trinary, hexadecimal, proverb). Three were measured tasks; they
// passed 0 times in every arm. The #650 test let them through: a stub that
// does not build fails its suite, which is all that test asks.
// Design: 2026-08-13-agent-quality-benchmark-design.md §12.44.
//
// The rule: a seed may leave a declaration for the model to write only when
// the seed or the prompt names it (the model never sees the suite); it may
// never declare a signature its suite cannot call. Applying it found five more:
// protein-translation (ErrStop, ErrInvalidBase) and go-counting (WHITE, BLACK,
// NONE) need names, and palindrome-products (Product.Factorizations),
// phone-number (area_code, pretty) and dot-dsl (Graph.nodes, Graph.edges) need
// members, that neither the seed nor the prompt shows.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// goVetError is one "./file.go:L:C: message" line of go vet's type check,
// which go vet prefixes with "vet: " when type checking fails.
var goVetError = regexp.MustCompile(`(?m)^(?:vet: )?\./[^:]+:\d+:\d+: (.*)$`)

// Members the reference declares and the suite uses (hiddenMembers). Go: a
// struct field or a method; Error and String are the error and Stringer
// interfaces, which every model knows. Python: a method or a self attribute.
var (
	goRefField  = regexp.MustCompile(`(?m)^\s+([A-Z]\w*)\s+[\[\]*\w.]`)
	goRefMethod = regexp.MustCompile(`(?m)^func \([^)]*\) ([A-Z]\w*)\(`)
	goSelector  = regexp.MustCompile(`\.([A-Z]\w*)`)
	pyRefMethod = regexp.MustCompile(`(?m)^\s+def ([a-z]\w*)\(`)
	pyRefAttr   = regexp.MustCompile(`self\.([a-z]\w*)\s*=`)
	pySelector  = regexp.MustCompile(`\b([a-z_]\w*)\.([a-z_]\w*)`)
)

// hiddenMembers lists the members the suite uses and the reference declares
// that neither the seed nor the prompt names: a model cannot know them.
func hiddenMembers(t *testing.T, task TaskSpec, suiteText string, visible func(string) bool) []string {
	t.Helper()
	suite, err := task.AcceptanceDir()
	if err != nil {
		t.Fatal(err)
	}
	ref := readTree(t, filepath.Join(filepath.Dir(suite), "reference"))
	declared := map[string]bool{}
	used := map[string]bool{}
	if strings.HasPrefix(task.ID, "pg-go-") {
		for _, re := range []*regexp.Regexp{goRefField, goRefMethod} {
			for _, m := range re.FindAllStringSubmatch(ref, -1) {
				declared[m[1]] = true
			}
		}
		delete(declared, "Error")
		delete(declared, "String")
		for _, m := range goSelector.FindAllStringSubmatch(suiteText, -1) {
			used[m[1]] = true
		}
	} else {
		for _, re := range []*regexp.Regexp{pyRefMethod, pyRefAttr} {
			for _, m := range re.FindAllStringSubmatch(ref, -1) {
				declared[m[1]] = true
			}
		}
		for _, m := range pySelector.FindAllStringSubmatch(suiteText, -1) {
			if m[1] != "self" && !strings.HasPrefix(m[2], "assert") {
				used[m[2]] = true
			}
		}
	}
	var hidden []string
	for name := range used {
		if declared[name] && !visible(name) {
			hidden = append(hidden, name)
		}
	}
	sort.Strings(hidden)
	return hidden
}

// pyMissingName is a name the suite imports that the seed lacks.
var pyMissingName = regexp.MustCompile(`cannot import name '(\w+)'`)

// pyArgError is a call the stub's signature cannot take.
var pyArgError = regexp.MustCompile(`TypeError: .*(positional argument|unexpected keyword argument|takes \d+|missing \d+ required)`)

// stubContradiction reports why task's seed contradicts its suite, or "".
func stubContradiction(t *testing.T, task TaskSpec) string {
	t.Helper()
	seed, err := task.SeedDir()
	if err != nil {
		t.Fatal(err)
	}
	suite, err := task.AcceptanceDir()
	if err != nil {
		t.Fatal(err)
	}
	seedText := readTree(t, seed)
	// visible reports whether the model can see it must declare name.
	visible := func(name string) bool {
		w := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`)
		return w.MatchString(seedText) || w.MatchString(task.Prompt)
	}
	if hidden := hiddenMembers(t, task, readTree(t, suite), visible); len(hidden) > 0 {
		return "the suite uses " + strings.Join(hidden, ", ") + ", named in neither the seed nor the prompt"
	}
	dir := t.TempDir()
	copyTree(t, seed, dir)
	copyTree(t, suite, dir)
	if strings.HasPrefix(task.ID, "pg-go-") {
		cmd := exec.Command("go", "vet", "./...")
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOPROXY=off")
		cmd.Dir = dir
		out, _ := cmd.CombinedOutput()
		for _, m := range goVetError.FindAllStringSubmatch(string(out), -1) {
			name, missing := strings.CutPrefix(m[1], "undefined: ")
			if !missing {
				return m[1]
			}
			if !visible(name) {
				return "the suite needs " + name + ", named in neither the seed nor the prompt"
			}
		}
		return ""
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*_test.py"))
	args := []string{"-m", "unittest"}
	for _, f := range files {
		args = append(args, filepath.Base(f))
	}
	cmd := exec.Command("python3", args...)
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	cmd.Dir = dir
	out, _ := cmd.CombinedOutput()
	for _, m := range pyMissingName.FindAllStringSubmatch(string(out), -1) {
		if !visible(m[1]) {
			return "the suite needs " + m[1] + ", named in neither the seed nor the prompt"
		}
	}
	if m := pyArgError.FindString(string(out)); m != "" {
		return m
	}
	return ""
}

// readTree concatenates a seed directory's files.
func readTree(t *testing.T, dir string) string {
	t.Helper()
	files, err := SeedFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	return b.String()
}

func stubContradictions(t *testing.T, taskSet string) []string {
	t.Helper()
	raw, err := os.ReadFile(taskSet)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []TaskSpec
	if err := json.Unmarshal(raw, &tasks); err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, task := range tasks {
		task := task.WithAttachmentBase("tasksets")
		if why := stubContradiction(t, task); why != "" {
			bad = append(bad, task.ID+": "+why)
		}
	}
	sort.Strings(bad)
	t.Logf("%s: %d tasks examined, %d stubs contradict their suite", filepath.Base(taskSet), len(tasks), len(bad))
	return bad
}

func TestPolyglotStubs956_DoNotContradictTheirSuites(t *testing.T) {
	if testing.Short() {
		t.Skip("builds or imports every polyglot stub")
	}
	if bad := stubContradictions(t, "tasksets/polyglot-go-python-v2.json"); len(bad) > 0 {
		t.Errorf("v2 stubs that contradict their hidden suite:\n%s", strings.Join(bad, "\n"))
	}
}

// v1 stays as imported (the v9 study is bound to its digest); the rule finds
// exactly the nine seeds v2 corrects.
func TestPolyglotStubs956_V1HasExactlyTheNineKnown(t *testing.T) {
	if testing.Short() {
		t.Skip("builds or imports every polyglot stub")
	}
	bad := stubContradictions(t, "tasksets/polyglot-go-python-v1.json")
	var ids []string
	for _, b := range bad {
		ids = append(ids, strings.SplitN(b, ":", 2)[0])
	}
	want := []string{"pg-go-hexadecimal", "pg-go-octal", "pg-go-palindrome-products", "pg-go-protein-translation",
		"pg-go-trinary", "pg-python-dot-dsl", "pg-python-go-counting", "pg-python-phone-number", "pg-python-proverb"}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Errorf("v1 contradictions = %v, want %v:\n%s", ids, want, strings.Join(bad, "\n"))
	}
}

// v2 is v1 with nine seed paths moved, nothing else: same ids, order, prompts,
// suites and split, so a v2 result measures the same exercises.
func TestPolyglotTaskSet956_V2DiffersFromV1OnlyInTheNineSeeds(t *testing.T) {
	moved := map[string]bool{"pg-go-hexadecimal": true, "pg-go-octal": true, "pg-go-palindrome-products": true,
		"pg-go-protein-translation": true, "pg-go-trinary": true, "pg-python-dot-dsl": true,
		"pg-python-go-counting": true, "pg-python-phone-number": true, "pg-python-proverb": true}
	for _, suffix := range []string{"", "-measure", "-warmup"} {
		var v1, v2 []map[string]any
		for path, into := range map[string]*[]map[string]any{
			"tasksets/polyglot-go-python-v1" + suffix + ".json": &v1,
			"tasksets/polyglot-go-python-v2" + suffix + ".json": &v2,
		} {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, into); err != nil {
				t.Fatal(err)
			}
		}
		if len(v1) != len(v2) {
			t.Fatalf("v2%s has %d tasks, v1 %d", suffix, len(v2), len(v1))
		}
		for i := range v1 {
			id, _ := v1[i]["id"].(string)
			if v2[i]["id"] != id {
				t.Fatalf("v2%s task %d is %v, v1 has %s", suffix, i, v2[i]["id"], id)
			}
			want := v1[i]["seed"].(string)
			if moved[id] {
				want = strings.Replace(want, "testdata/polyglot/", "testdata/polyglot-fixes/", 1)
			}
			if v2[i]["seed"] != want {
				t.Errorf("v2%s %s: seed %v, want %s", suffix, id, v2[i]["seed"], want)
			}
			for k, v := range v1[i] {
				if k == "seed" {
					continue
				}
				a, _ := json.Marshal(v)
				b, _ := json.Marshal(v2[i][k])
				if string(a) != string(b) {
					t.Errorf("v2%s %s: field %s differs from v1", suffix, id, k)
				}
			}
			if len(v1[i]) != len(v2[i]) {
				t.Errorf("v2%s %s: %d fields, v1 has %d", suffix, id, len(v2[i]), len(v1[i]))
			}
		}
	}
}
