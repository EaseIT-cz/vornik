package ui

// GitHub #1089, proposal 1 (ui-phone-first-design.md, "task detail leads
// with the result"): on a finished task the Output started about 1,400 px
// down a 390 px phone, below the story, the rating box and the action bar.
// Found at: production (the #1089 audit and the 2026-12-13 screenshots).
// Regression test at: integration (the task detail template, rendered).
// Lower because: page position on production data is not reproducible in CI;
// order in the HTML is what places a section on screen.

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

func TestTaskDetailLeadsWithResult_1089(t *testing.T) {
	story := []StoryLineRow{{Seq: 1, Kind: "step", Text: "Reviewed the document"}}
	body := renderTaskDetailBody(t, TaskDetailData{
		Task:       &persistence.Task{ID: "task_done", ProjectID: "p1", Status: persistence.TaskStatusCompleted},
		Execution:  &persistence.Execution{ID: "exec1", Result: []byte(`{"message":"all done"}`)},
		StoryLines: story,
	})
	out, sto, rate := strings.Index(body, ">Output<"), strings.Index(body, ">Story<"), strings.Index(body, "Was this any good?")
	if out < 0 || sto < 0 {
		t.Fatalf("Output (%d) and Story (%d) must both render", out, sto)
	}
	if out > sto {
		t.Error("the Output comes after the Story; a finished task leads with its result")
	}
	if rate >= 0 && sto > rate {
		t.Error("the Story comes after the rating box")
	}

	failed := renderTaskDetailBody(t, TaskDetailData{
		Task:       &persistence.Task{ID: "task_failed", ProjectID: "p1", Status: persistence.TaskStatusFailed},
		Execution:  &persistence.Execution{ID: "exec3", Result: []byte(`{"message":"partial"}`)},
		StoryLines: story,
	})
	if strings.Index(failed, ">Output<") > strings.Index(failed, ">Story<") {
		t.Error("a failed task with a result does not lead with it")
	}

	noResult := renderTaskDetailBody(t, TaskDetailData{
		Task:       &persistence.Task{ID: "task_run", ProjectID: "p1", Status: persistence.TaskStatusRunning},
		Execution:  &persistence.Execution{ID: "exec2"},
		StoryLines: story,
	})
	if strings.Contains(noResult, ">Output<") {
		t.Error("a task with no result renders an Output block")
	}
}
