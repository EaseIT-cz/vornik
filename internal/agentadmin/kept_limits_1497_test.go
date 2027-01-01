package agentadmin

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1497 (found at review): #1432 kept an operator's yes/no restrictions
// when a verb renders a file again. The others were dropped, so an assistant's
// set_budget lifted "taint_lineage.mode: enforce" or the project's tool list.
// Test at: integration (the real templates, rendered and parsed back).
func TestKeptLimits1497_NoVerbLiftsOne(t *testing.T) {
	tr := built1432(t)
	edits := map[string]struct{ before, text string }{
		"projects/": {"broker: true\n", "maxCallDepth: 2\n" +
			"retention:\n  chat_audit_days: 7\n  memory_require_approval: true\n" +
			"rate_limit:\n  tasks_per_hour: 5\n" +
			"firewall:\n  mode: enforce\n" +
			"taint_lineage:\n  mode: enforce\n"},
		"workflows/": {"steps:\n", "maxStepVisits: 2\nmaxIterations: 9\nmaxWallClock: 30m\n"},
	}
	for path, text := range tr.files {
		if e, ok := edits[dir1432(path)]; ok {
			text = strings.Replace(text, "\n"+e.before, "\n"+e.text+e.before, 1)
			tr.files[path] = strings.Replace(text, "  monthly_hard_usd:", "  daily_hard_usd: 0.5\n  monthly_hard_usd:", 1)
			tr.files[path] = strings.Replace(tr.files[path], "\npermissions:\n", "\npermissions:\n  allowedTools: [\"file_read\", \"mcp__bank__*\"]\n  api_providers: [\"acme\"]\n", 1)
		}
	}
	check := func(when string) {
		t.Helper()
		st := tr.state()
		p := st.Projects["hermes--finance"].Loaded
		got, _ := json.Marshal([]any{p.MaxCallDepth, p.Permissions.AllowedTools, p.Permissions.APIProviders, p.Retention.ChatAuditDays,
			p.Retention.MemoryRequireApproval, p.RateLimit.TasksPerHour, p.Firewall.Mode, p.TaintLineage.Mode, p.Budget.DailyHardUSD})
		if want := `[2,["file_read","mcp__bank__*"],["acme"],7,true,5,"enforce","enforce",0.5]`; string(got) != want {
			t.Errorf("%s: the project has %s, want %s", when, got, want)
		}
		w := st.Workflows["hermes--finance--digest"].Loaded
		got, _ = json.Marshal([]any{w.MaxStepVisits, w.MaxIterations, w.MaxWallClock})
		if want := `[2,9,"30m"]`; string(got) != want {
			t.Errorf("%s: the workflow has %s, want %s", when, got, want)
		}
	}
	check("the operator's edit")
	tr.apply(tr.render(VerbDefineWorkflow, digest1432("another digest")))
	check("define_workflow")
	tr.apply(tr.render(VerbSetBudget, SetBudgetInput{Project: "finance", MonthlyUSD: 1}))
	check("set_budget")
	tr.apply(tr.render(VerbUpdateProject, UpdateProjectInput{Project: "finance", Purpose: json.RawMessage(`"Other."`)}))
	check("update_project")
	refused1432(t, tr.render(VerbRemove, RemoveInput{Kind: "workflow", ID: "finance--digest"}), "maxIterations: 9")
}

// A misspelt entry would keep nothing.
func TestKeptLimits1497_EveryEntryIsASetting(t *testing.T) {
	left := maps.Clone(keptLimits)
	for _, v := range []any{registry.Project{}, registry.ProjectPermissions{}, registry.ProjectBudget{}, registry.ProjectRateLimit{},
		registry.ProjectFirewall{}, registry.ProjectTaintLineage{}, registry.ProjectRetention{}, registry.Workflow{},
		registry.SwarmRoleRuntime{}, registry.MemorySearchPolicy{}, registry.WorkflowStep{}} {
		ty := reflect.TypeOf(v)
		for i := 0; i < ty.NumField(); i++ {
			key, _, _ := strings.Cut(ty.Field(i).Tag.Get("yaml"), ",")
			delete(left, ty.Name()+"."+key)
		}
	}
	if len(left) > 0 {
		t.Errorf("no file has %v", left)
	}
}
