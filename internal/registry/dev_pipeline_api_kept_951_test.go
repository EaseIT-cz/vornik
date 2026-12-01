package registry

// GitHub #951: the shipped dev-pipeline's test step checks the task kept the
// public API it started with, against VORNIK_TASK_BASE_COMMIT, judging what the
// task asked for only from CURRENT_TASK.md; its gates are unchanged.
// Design: https://docs.vornik.io

import (
	"os"
	"strings"
	"testing"
)

func TestShippedDevPipeline951_TestStepChecksTheStartingAPI(t *testing.T) {
	raw, err := os.ReadFile("../../configs/workflows/dev-pipeline.md")
	if err != nil {
		t.Fatal(err)
	}
	wf, err := ParseWorkflowMarkdown(raw, "dev-pipeline.md")
	if err != nil {
		t.Fatal(err)
	}
	test := wf.Steps["test"]
	for _, want := range []string{"VORNIK_TASK_BASE_COMMIT", "testing.passed=false", "CURRENT_TASK.md", "skip"} {
		if !strings.Contains(test.Prompt, want) {
			t.Errorf("the test step's prompt lacks %q", want)
		}
	}
	if n := len([]rune(test.Prompt)); n > 4000 {
		t.Errorf("the test prompt is %d characters, over the 4,000 a healing candidate may give a step (#952)", n)
	}
	if len(test.Gates) != 2 || test.OnSuccess != "" || test.OnFail != "recover-checkpoint" {
		t.Errorf("the test step's routing changed: %d gates, on_success %q, on_fail %q", len(test.Gates), test.OnSuccess, test.OnFail)
	}
}
