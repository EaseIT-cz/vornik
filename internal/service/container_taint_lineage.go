package service

// Container wiring for taint-lineage tracking (taint-lineage-tracking-design.md).
// Resolves the effective enforcement mode (project override → daemon default)
// and builds the forge-write TaintReviewer the open_change_request handler
// consults. The pure classification/decision logic lives in
// internal/taintlineage; this is config + repo glue.

import (
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/modelfamily"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/writejudge"
)

// taintDefaultMode returns the daemon-default enforcement mode string
// (off|advisory|enforce|judge). The value was hard-validated at config load, so an
// error here is unreachable; default to the observe-first "advisory".
func (c *Container) taintDefaultMode() string {
	if c == nil {
		return "advisory"
	}
	mode, err := c.Config.TaintLineage.TaintLineageMode()
	if err != nil {
		return "advisory"
	}
	return mode
}

// taintModeForProject resolves the effective enforcement mode for a project:
// a non-empty per-project override wins, else the daemon default. Registry
// lookup is in-memory; no DB call. Invalid overrides coerce to advisory
// (fail-safe) — the daemon default was already validated at load.
func (c *Container) taintModeForProject(projectID string) taintlineage.Mode {
	mode, _ := c.taintSetting(projectID)
	return mode
}

// taintSetting is a project's mode and judge model, with the daemon's values
// where it sets none.
func (c *Container) taintSetting(projectID string) (taintlineage.Mode, string) {
	var p *registry.Project
	if c != nil && c.Registry != nil && projectID != "" {
		p = c.Registry.GetProject(projectID)
	}
	return c.projectTaintSetting(p)
}

func (c *Container) projectTaintSetting(p *registry.Project) (taintlineage.Mode, string) {
	var own, daemon taintlineage.Setting
	if p != nil {
		own = taintlineage.Setting{Mode: p.TaintLineage.Mode, JudgeModel: p.TaintLineage.JudgeModel}
	}
	daemon.Mode = c.taintDefaultMode()
	if c != nil && c.Config != nil {
		daemon.JudgeModel = c.Config.TaintLineage.JudgeModel
	}
	return taintlineage.Effective(own, daemon)
}

// taintIncludesSubtasks is taint_lineage.include_subtasks for a project: on when
// the daemon or the project says so, so a project can only add it (GitHub #1311).
func (c *Container) taintIncludesSubtasks(projectID string) bool {
	if c.Config.TaintLineage.IncludeSubtasks {
		return true
	}
	if c.Registry == nil {
		return false
	}
	p := c.Registry.GetProject(projectID)
	return p != nil && p.TaintLineage.IncludeSubtasks
}

// newWriteJudge builds the judge of mode judge (GitHub #1288); nil when the
// database handle is missing, and then held writes wait as in enforce.
func (c *Container) newWriteJudge() *writejudge.Judge {
	if c.writeJudge != nil || c.repos == nil || c.repos.WriteJudgments == nil {
		return c.writeJudge
	}
	detector, _, err := buildSecretsDetector(c.Config.Secrets)
	if err != nil {
		c.Logger.Error().Err(err).Msg("write judge: no secrets detector; mode judge holds every write as enforce does")
		return nil
	}
	c.writeJudge = writejudge.New(writejudge.Deps{
		Store: c.repos.WriteJudgments, Tasks: c.repos.Tasks, Tainted: c.repos.StepOutcomes, Observed: c.repos.ObservedSources,
		Missions: c.repos.Missions, Usage: c.repos.LLMUsage,
		Project: c.Registry.GetProject, Workflow: c.Registry.GetWorkflow,
		Model: func(projectID string) string {
			_, model := c.taintSetting(projectID)
			return model
		},
		Provider: func() chat.Provider { return c.ChatClient },
		Spend:    c.llmSpend(persistence.TaskLLMUsageSourceWriteJudge, "write_judge"),
		Redact:   func(s string) string { return string(secrets.Redact([]byte(s), detector.Scan([]byte(s)))) },
		Log:      c.Logger.With().Str("component", "write_judge").Logger(),
	})
	return c.writeJudge
}

// recordForgeTaintWrite routes a forge-surface taint outcome (flagged/parked)
// to the shared vornik_taint_writes_total counter, so both write surfaces land
// on ONE metric (single registration). Read lazily at call time: the counter is
// wired during HTTP setup, always before any task runs. No-op until wired.
func (c *Container) recordForgeTaintWrite(mode taintlineage.Mode, outcome string) {
	if c == nil || c.taintWriteMetrics == nil || c.taintWriteMetrics.WritesTotal == nil {
		return
	}
	c.taintWriteMetrics.WritesTotal.WithLabelValues(string(mode), "forge", outcome).Inc()
}

// newTaintReviewer builds the forge-write taint gate. Nil-safe on missing repos
// (the reviewer degrades to "no park", keeping the feature inert until fully
// wired).
func (c *Container) newTaintReviewer() *executor.TaintReviewer {
	if c == nil || c.repos == nil {
		return nil
	}
	var texts executor.TextHashes
	if c.repos.WriteJudgments != nil {
		texts = c.repos.WriteJudgments
	}
	reviewer := executor.NewTaintReviewer(
		c.repos.StepOutcomes,
		c.repos.Tasks,
		c.repos.Messages,
		texts,
		c.taintModeForProject,
		c.recordForgeTaintWrite,
	)
	if j := c.newWriteJudge(); j != nil {
		reviewer.WithJudge(j)
	}
	return reviewer
}

// writeJudgeState says for doctor which projects in mode judge have a judge
// that would leave every write open.
func (c *Container) writeJudgeState(projects []*registry.Project, swarm func(string) *registry.Swarm) api.WriteJudgeState {
	var st api.WriteJudgeState
	for _, p := range projects {
		asked, _ := taintlineage.NormalizeMode(p.TaintLineage.Mode)
		mode, judge := c.projectTaintSetting(p)
		if mode == taintlineage.ModeEnforce && asked == taintlineage.ModeJudge {
			st.Projects++
			st.Problems = append(st.Problems, "project "+p.ID+" has no judge model and runs in enforce")
			continue
		}
		if mode != taintlineage.ModeJudge {
			continue
		}
		st.Projects++
		s := swarm(p.SwarmID)
		if s == nil {
			continue
		}
		for _, role := range s.Roles {
			model := role.Model
			if model == "" {
				model = c.Config.ResolvedAgentLLM().Model
			}
			if problem, _ := modelfamily.PairProblem(model, judge); problem != "" {
				st.Problems = append(st.Problems, "project "+p.ID+", role "+role.Name+": "+problem)
			}
		}
	}
	return st
}
