package service

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1275: the grant ceiling is the overlap of the role's list and the
// project's, and the daemon names at load what the project's list takes away.
func TestProjectToolListCeilingAndWarning_1275(t *testing.T) {
	reg := ceilingRegistry(t)
	step := "plan"
	var buf bytes.Buffer
	c := &Container{Registry: reg, Logger: zerolog.New(&buf), repos: &storage.Repositories{Executions: oneExecRepo{exec: &persistence.Execution{
		ID: "e1", TaskID: "t1", ProjectID: "p1", WorkflowID: "w-alt", CurrentStepID: &step,
	}}}}
	c.warnProjectToolLists()
	// GitHub #1497: the lead's list holds a server's tool by its bare name. At
	// load it cannot be told from a misspelling, so it is named, once.
	if out := buf.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, "no built-in tool") || !strings.Contains(out, "grant_step_tools") {
		t.Fatalf("want one line for the unknown name and none for the project, got: %s", out)
	}
	buf.Reset()

	reg.GetProject("p1").Permissions.AllowedTools = []string{"file_read"}
	role, ceiling := c.roleToolCeiling(context.Background(), "t1")
	if role != "lead" || !ceiling.Admits("file_read") || ceiling.Admits("grant_step_tools") {
		t.Fatalf("ceiling of %s: %+v", role, ceiling)
	}
	c.warnProjectToolLists()
	out := buf.String()
	if strings.Count(out, "\n") != 2 || !strings.Contains(out, `"level":"warn"`) ||
		!strings.Contains(out, "p1: lead (grant_step_tools), worker (run_shell)") {
		t.Fatalf("want the unknown name and one warning naming the project, roles and tools, got:\n%s", out)
	}
}
