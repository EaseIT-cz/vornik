package executor

// GitHub #953 (found at: e2e-lane, the v9 study's arm D warm-up): a workflow
// could not bound a step's tool calls, so workflow healing's repair for a
// tool-call loop was prompt text asking the model to stop; 7 of 106 measured
// runs were still killed by the runtime. A step's maxToolIterations lowers,
// never raises, the budget its role would get.
// Design: dynamic-tool-budget-design.md §15.

import (
	"testing"

	"vornik.io/vornik/internal/toolbudget"
)

func TestStepToolBudget953(t *testing.T) {
	off := enabledBudgetCfg()
	off.Enabled = false
	warm := roleWithBudget("30")
	warm.RuntimePolicy = "warm"
	for _, c := range []struct {
		name       string
		stepCap    int
		role       string
		cfg        toolbudget.Config
		tier       toolbudget.Tier
		wantEff    int
		wantInject bool
	}{
		{"a step lowers the role's static budget", 12, "30", off, "", 12, true},
		{"a step cannot raise it", 40, "30", off, "", 30, true},
		{"a step lowers a scaled budget", 20, "30", enabledBudgetCfg(), toolbudget.TierComplex, 20, true},
		{"unset with tool_budget off injects nothing", 0, "30", off, "", 0, false},
		{"unset with tool_budget on keeps the scaled budget", 0, "30", enabledBudgetCfg(), toolbudget.TierComplex, 45, true},
		{"the entrypoint default is the ceiling for a role without one", 50, "", off, "", defaultAgentToolIterations, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			eff, inject := stepToolBudget(c.stepCap, roleWithBudget(c.role), c.tier, false, c.cfg)
			if eff != c.wantEff || inject != c.wantInject {
				t.Errorf("stepToolBudget = (%d, %v), want (%d, %v)", eff, inject, c.wantEff, c.wantInject)
			}
		})
	}
	if _, inject := stepToolBudget(12, warm, "", false, off); inject {
		t.Error("a warm role's running container cannot take a per-step budget; nothing may be injected")
	}
}

// The autonomy ceiling applies before the step cap (review 5fa7 F4): a step
// cap above what an autonomous task may have does not raise it.
func TestStepToolBudget953_AutonomyCeilingFirst(t *testing.T) {
	cfg := enabledBudgetCfg()
	autonomous, _ := resolveRoleToolBudget(roleWithBudget("30"), toolbudget.TierOpenEnded, true, cfg)
	eff, inject := stepToolBudget(autonomous+10, roleWithBudget("30"), toolbudget.TierOpenEnded, true, cfg)
	if !inject || eff != autonomous {
		t.Errorf("stepToolBudget = (%d, %v), want the autonomy-capped %d", eff, inject, autonomous)
	}
	if eff, _ := stepToolBudget(5, roleWithBudget("30"), toolbudget.TierOpenEnded, true, cfg); eff != 5 {
		t.Errorf("a cap of 5 under the autonomy ceiling gave %d", eff)
	}
}

// Review c776 F7: a warm role gets nothing with tool_budget on, too.
func TestStepToolBudget953_WarmRoleWithToolBudgetOn(t *testing.T) {
	warm := roleWithBudget("30")
	warm.RuntimePolicy = "warm"
	if _, inject := stepToolBudget(12, warm, toolbudget.TierComplex, false, enabledBudgetCfg()); inject {
		t.Error("a warm role was given a budget with tool_budget on")
	}
}
