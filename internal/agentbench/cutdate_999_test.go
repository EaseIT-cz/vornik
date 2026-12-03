package agentbench

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// GitHub #999 (public agent benchmark design §6): every published task set
// has a cut date, keyed by its digest, so a new set cannot ship without one
// and an edited set cannot keep a stale one.

// isTaskSetFile999 tells a task set (a JSON array) from the gold manifests and
// cut-dates.json beside it (JSON objects).
func isTaskSetFile999(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '['
}

func loadSetFile999(t *testing.T, path string) []TaskSpec {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []TaskSpec
	if err := json.Unmarshal(raw, &tasks); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	base := filepath.Dir(path)
	for i := range tasks {
		tasks[i] = tasks[i].WithAttachmentBase(base)
	}
	return tasks
}

func TestCutDatesCoverEveryTaskSet999(t *testing.T) {
	files, err := filepath.Glob("tasksets/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no task sets found: %v", err)
	}
	dateRE := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	shaRE := regexp.MustCompile(`^[0-9a-f]{40}$`)
	seen := map[string]bool{}
	for _, f := range files {
		if !isTaskSetFile999(t, f) {
			continue
		}
		digest, err := DigestTasks(loadSetFile999(t, f))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		e, ok := CutDate(digest)
		if !ok {
			t.Errorf("%s (digest %s) has no entry in tasksets/%s: add the day it is published", f, digest, cutDatesFile)
			continue
		}
		if e.File != filepath.Base(f) {
			t.Errorf("%s: its digest's entry names %q", f, e.File)
		}
		if !shaRE.MatchString(e.FirstCommit) {
			t.Errorf("%s: firstCommit %q is not a full commit sha: the date needs its evidence", f, e.FirstCommit)
		}
		if !dateRE.MatchString(e.Cut) {
			t.Errorf("%s: cut date %q is not YYYY-MM-DD", f, e.Cut)
		}
		seen[digest] = true
	}
	for digest, e := range cutDates() {
		if !seen[digest] {
			t.Errorf("entry %s (%s, %s) matches no task set's current digest: the set changed or was removed", digest, e.File, e.Cut)
		}
	}
}

func TestCutDateEditedCopyHasNone999(t *testing.T) {
	tasks := loadSetFile999(t, "tasksets/dev-swarm-tasks-v1.json")
	digest, err := DigestTasks(tasks)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := CutDate(digest); !ok || e.Cut != "2026-08-14" {
		t.Fatalf("published set: got %+v %v, want cut 2026-08-14", e, ok)
	}
	tasks[0].Prompt += " (edited)"
	edited, err := DigestTasks(tasks)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := CutDate(edited); ok {
		t.Fatalf("an edited copy was never published, yet has %+v", e)
	}
}

func TestDigestTasksRefusesDuplicateIDs999(t *testing.T) {
	if _, err := DigestTasks([]TaskSpec{{ID: "a", Workflow: "w", Prompt: "p"}, {ID: "a", Workflow: "w", Prompt: "q"}}); err == nil {
		t.Fatal("a duplicate id must be refused: the digest would cover only one")
	}
}

func TestRunManifestRecordsCutDate999(t *testing.T) {
	tasks := loadSetFile999(t, "tasksets/dev-swarm-tasks-v1.json")
	digest, err := DigestTasks(tasks)
	if err != nil {
		t.Fatal(err)
	}
	m := newRunManifestDates(digest, "2026-12-03")
	if m.TaskSetCutDate != "2026-08-14" || m.StartedOn != "2026-12-03" {
		t.Fatalf("got cut %q started %q", m.TaskSetCutDate, m.StartedOn)
	}
	if m := newRunManifestDates("deadbeef", "2026-12-03"); m.TaskSetCutDate != "" {
		t.Fatalf("an unpublished set got cut %q", m.TaskSetCutDate)
	}
}

func TestMergeKeepsEarliestStart999(t *testing.T) {
	if got := earlierDate("2026-12-03", "2026-12-01"); got != "2026-12-01" {
		t.Fatalf("got %q", got)
	}
	if got := earlierDate("", "2026-12-01"); got != "2026-12-01" {
		t.Fatalf("an empty date must not win: got %q", got)
	}
	if got := earlierDate("2026-12-01", ""); got != "2026-12-01" {
		t.Fatalf("an empty date must not win: got %q", got)
	}
}

// Review 133b F1: the digest reads parsed tasks in any order, so a reordered
// copy keeps its date; a batch (a subset) is a different set and has none.
func TestCutDateSurvivesReorderNotSubset999(t *testing.T) {
	tasks := loadSetFile999(t, "tasksets/dev-swarm-tasks-v1.json")
	if len(tasks) < 2 {
		t.Fatal("need two tasks")
	}
	want, _ := DigestTasks(tasks)
	rev := make([]TaskSpec, len(tasks))
	for i, x := range tasks {
		rev[len(tasks)-1-i] = x
	}
	got, err := DigestTasks(rev)
	if err != nil || got != want {
		t.Fatalf("reordered digest %s, want %s (%v)", got, want, err)
	}
	sub, _ := DigestTasks(tasks[:1])
	if e, ok := CutDate(sub); ok {
		t.Fatalf("a one-task batch digested alone has %+v; only --task-set-full gives it the set's date", e)
	}
}
