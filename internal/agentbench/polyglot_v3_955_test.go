package agentbench

// GitHub #955 (benchmark design §12.45.1): v3's admitted tasks pass the same
// admission checks as v1 and v2 (#650 reference passes and stub fails;
// #956 no stub contradicts its suite), and its split files partition it.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func loadTaskSet955(t *testing.T, name string) []TaskSpec {
	t.Helper()
	raw, err := os.ReadFile("tasksets/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var tasks []TaskSpec
	if err := json.Unmarshal(raw, &tasks); err != nil {
		t.Fatal(err)
	}
	return tasks
}

func TestPolyglotV3_955_AdmittedTasksPassTheReferenceAndFailTheStub(t *testing.T) {
	if testing.Short() {
		t.Skip("runs every polyglot suite twice")
	}
	tasks := loadTaskSet955(t, "polyglot-go-python-v3")
	if err := ValidateTaskTargets(tasks, true); err != nil {
		t.Fatal(err)
	}
	checkPolyglotSuites650(t, tasks)
}

func TestPolyglotV3_955_NoStubContradictsItsSuite(t *testing.T) {
	if testing.Short() {
		t.Skip("builds or imports every polyglot stub")
	}
	if bad := stubContradictions(t, "tasksets/polyglot-go-python-v3.json"); len(bad) > 0 {
		t.Errorf("v3 stubs that contradict their hidden suite:\n%s", strings.Join(bad, "\n"))
	}
}

func TestPolyglotV3_955_TheSplitPartitionsTheSetAndCarriesV2(t *testing.T) {
	all := loadTaskSet955(t, "polyglot-go-python-v3")
	warm := loadTaskSet955(t, "polyglot-go-python-v3-warmup")
	cal := loadTaskSet955(t, "polyglot-go-python-v3-calibrate")
	if len(warm) != 40 || len(warm)+len(cal) != len(all) {
		t.Fatalf("warm-up %d, calibration %d, all %d: want 40 and a partition", len(warm), len(cal), len(all))
	}
	seen := map[string]bool{}
	for _, s := range [][]TaskSpec{warm, cal} {
		for _, task := range s {
			if seen[task.ID] {
				t.Errorf("%s is in both split files", task.ID)
			}
			seen[task.ID] = true
		}
	}
	byID := map[string]TaskSpec{}
	for _, task := range all {
		byID[task.ID] = task
		if !seen[task.ID] {
			t.Errorf("%s is in neither split file", task.ID)
		}
	}
	v2raw, _ := os.ReadFile("tasksets/polyglot-go-python-v2.json")
	var v2 []map[string]any
	if err := json.Unmarshal(v2raw, &v2); err != nil {
		t.Fatal(err)
	}
	v3raw, _ := os.ReadFile("tasksets/polyglot-go-python-v3.json")
	var v3 []map[string]any
	if err := json.Unmarshal(v3raw, &v3); err != nil {
		t.Fatal(err)
	}
	v3m := map[string]string{}
	for _, task := range v3 {
		b, _ := json.Marshal(task)
		v3m[task["id"].(string)] = string(b)
	}
	carried := 0
	for _, task := range v2 {
		b, _ := json.Marshal(task)
		if got, ok := v3m[task["id"].(string)]; ok {
			carried++
			if got != string(b) {
				t.Errorf("%s differs from v2", task["id"])
			}
		}
	}
	if carried == 0 {
		t.Error("no v2 task was carried into v3")
	}
}
