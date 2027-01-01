package registry

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1359: who is told of kept work that was not published, and who is not.
func TestUnpublishedNote(t *testing.T) {
	const completed, ended = persistence.TaskStatusCompleted, persistence.ExecutionStatusCompleted
	work := func(fields string) string {
		return `{"unpublishedWork":{"base":"origin/main","ref":"refs/vornik/mission/t1",` + fields + `}}`
	}
	for name, tc := range map[string]struct {
		task  persistence.TaskStatus
		run   persistence.ExecutionStatus
		state string
		want  string // "" is no note
	}{
		"one commit":         {completed, ended, work(`"commits":1`), "has 1 commit that origin/main does not have"},
		"several, closed":    {persistence.TaskStatusClosed, ended, work(`"commits":3`), "has 3 commits that origin/main does not have"},
		"git could not say":  {completed, ended, work(`"commits":0,"uncounted":true`), "could not check"},
		"none":               {completed, ended, work(`"commits":0`), ""},
		"never counted":      {completed, ended, `{}`, ""},
		"unreadable state":   {completed, ended, `{`, ""},
		"the task runs":      {persistence.TaskStatusRunning, ended, work(`"commits":1`), ""},
		"the run failed":     {completed, persistence.ExecutionStatusFailed, work(`"commits":1`), ""},
		"the job published":  {completed, ended, `{"stepResults":{"p":{"state":"opened","cr_url":"https://f.example/1"}},` + work(`"commits":1`)[1:], ""},
		"nothing to publish": {completed, ended, `{"stepResults":{"p":{"state":"no_change"}},` + work(`"commits":1`)[1:], "has 1 commit"},
	} {
		run := &persistence.Execution{Status: tc.run, StateSnapshot: []byte(tc.state),
			WorkflowSnapshot: []byte(`{"steps":{"p":{"type":"system","handler":"forge.open_change_request"}}}`)}
		got := UnpublishedNote(&persistence.Task{ID: "t1", Status: tc.task}, run)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: want %q in %q", name, tc.want, got)
		}
		if got != "" && !strings.Contains(got, "refs/vornik/mission/t1") {
			t.Errorf("%s: the note does not say where the work is: %q", name, got)
		}
	}
	if got := UnpublishedNote(nil, nil); got != "" {
		t.Errorf("no task, no note: %q", got)
	}
}
