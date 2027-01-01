package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/autonomy"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/leaderelection"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/taskcreate"
	"vornik.io/vornik/internal/ui"
)

// missionsState is the missions loop's handles on the container (GitHub
// #1230; LLD 2026-12-23-missions-design.md, section 10).
type missionsState struct {
	service *missions.Service
	elector *leaderelection.Elector
	cancel  context.CancelFunc
	done    chan struct{}
}

func (c *Container) initMissions() {
	if !c.Config.Missions.Enabled {
		return
	}
	service, err := c.buildMissions()
	if err != nil {
		c.Logger.Error().Err(err).Msg("missions are enabled but cannot run")
		return
	}
	st := &missionsState{service: service, elector: c.initWorkerElector("missions")}
	if st.elector != nil {
		service.Leader = st.elector.IsLeader
	}
	c.missions = st
}

// buildMissions wires the missions service to the daemon's own parts.
func (c *Container) buildMissions() (*missions.Service, error) {
	if c.Dispatcher == nil || c.repos == nil || c.repos.Missions == nil || c.Registry == nil {
		return nil, errors.New("missions need a chat model, a database and a project registry")
	}
	// The detector runs whatever secrets.enabled says: a mission stores its
	// conversation for good and nobody reads it first.
	detector, _, err := buildSecretsDetector(c.Config.Secrets)
	if err != nil {
		return nil, fmt.Errorf("the secrets detector: %w", err)
	}
	judge := c.newWriteJudge()
	talk := c.newMissionTalk()
	d := missions.Deps{
		Missions:   c.repos.Missions,
		Tasks:      c.repos.Tasks,
		Executions: c.repos.Executions,
		Artifacts:  c.repos.Artifacts,
		Project:    c.Registry.GetProject,
		Config:     c.Registry,
		Turn:       c.Dispatcher.Process,
		CreateTask: func(ctx context.Context, p taskcreate.Params) (*persistence.Task, error) {
			if c.taskCreator == nil { // built with the HTTP server
				return nil, errors.New("the task creator is not ready")
			}
			return c.taskCreator.Create(ctx, p)
		},
		CircuitOpen: autonomy.CircuitOpen,
		Notify:      talk.Notify,
		Replies:     talk.SendReplies,
		Reaches:     func(projectID string) bool { return c.operatorAlertNotifier().Reaches(projectID) },
		Channel:     func() string { return c.operatorAlertNotifier().Channel() },
		Origin:      func() string { return c.Config.PublicOrigin() },
		Scrub: func(s string) string {
			return string(secrets.Redact([]byte(s), detector.Scan([]byte(s))))
		},
		Steer: func(ctx context.Context, m *persistence.Mission, msgs []persistence.MissionMessage, question string) (string, error) {
			if c.taintModeForProject(m.ProjectID) != taintlineage.ModeJudge {
				return "", nil
			}
			return judge.Steer(ctx, m, msgs, question)
		},
		Tools: func(projectID string) (names []string) {
			if c.mcpManager != nil {
				for _, t := range c.mcpManager.Tools(projectID) {
					names = append(names, t.Function.Name)
				}
			}
			return names
		},
		ReadOnlyTool: func(projectID, tool string) bool {
			return c.mcpManager != nil && c.mcpManager.DeclaredRead(projectID, tool, c.operatorDeclaresRead(projectID))
		},
		CostCap: func(ctx context.Context, project *registry.Project, now time.Time) (string, error) {
			decision, err := budget.Check(ctx, c.repos.LLMUsage, project, now)
			if err != nil || !decision.Blocked {
				return "", err
			}
			return decision.Reason, nil
		},
		ModelKnown: c.missionModelKnown,
		Window:     c.missionModelWindow,
		Log:        c.Logger.With().Str("component", "missions").Logger(),
	}
	if r := c.newForgeResolver(); r != nil {
		workspace := resolveProjectWorkspacePath(c.Config.Runtime.ProjectWorkspacePath)
		d.Issue, d.Issues = c.missionIssue(workspace, r.ForgeProvider), missionIssues(workspace, r.ForgeProvider)
		d.Draft = c.missionDraft(workspace, r.ForgeProvider)
	}
	if c.Executor != nil {
		d.Teardown = c.Executor
	}
	service := missions.New(d)
	talk.Missions = service
	c.missionTalk = talk
	if c.TelegramBot != nil {
		c.TelegramBot.SetMissionTalk(talk)
	}
	return service, nil
}

// missionModelKnown reports whether the daemon's catalogue has the model: the
// pricing table, or runtime.agent_llm.model_limits for a local one.
func (c *Container) missionModelKnown(model string) bool {
	if _, limited := c.Config.Runtime.AgentLLM.ModelLimits[model]; limited {
		return true
	}
	if c.pricingTable == nil {
		return false
	}
	_, known := c.pricingTable.Lookup(model)
	return known
}

// missionFacts is what the mission pages show of the daemon's own settings
// (GitHub #1379): the ones it started with, which are the ones in force.
func (c *Container) missionFacts() ui.MissionDaemon {
	return ui.MissionDaemon{
		ChatModel:       c.Config.Chat.Model,
		IncludeSubtasks: c.Config.TaintLineage.IncludeSubtasks,
		Models: func(ctx context.Context) []ui.MissionModel {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			return c.missionModels(chat.ListedModels(ctx, c.ChatClient))
		},
		Messages: func(ctx context.Context, projectID string) (string, []string) {
			return c.operatorAlertNotifier().Recipients(ctx, projectID)
		},
	}
}

// missionModels keeps the listed models that missionModelKnown accepts, with
// their prices. It reads the table's names: Lookup warns about each it lacks.
func (c *Container) missionModels(listed []string) (out []ui.MissionModel) {
	priced := c.pricingTable.IDs()
	for _, id := range listed {
		_, limited := c.Config.Runtime.AgentLLM.ModelLimits[id]
		m := ui.MissionModel{ID: id, Priced: slices.Contains(priced, id)}
		if !m.Priced && !limited {
			continue
		}
		if m.Priced {
			e, _ := c.pricingTable.Lookup(id)
			m.In, m.Out, m.SelfHosted = e.InputUSDPerMillion, e.OutputUSDPerMillion, e.Notional != nil && *e.Notional
		}
		out = append(out, m)
	}
	return out
}

// missionModelWindow is the model's context size, 0 when it is not known.
func (c *Container) missionModelWindow(model string) int {
	own := model
	if own == "" {
		own = c.Config.Chat.Model
	}
	if limit, ok := c.Config.Runtime.AgentLLM.ModelLimits[own]; ok && limit.ContextSize > 0 {
		return limit.ContextSize
	}
	if own == c.Config.Chat.Model {
		return c.Config.Chat.ContextSize
	}
	return 0
}

// startMissions starts the loop; startConstructedWork is its only caller.
func (c *Container) startMissions() {
	st := c.missions
	if st == nil || st.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	st.cancel, st.done = cancel, make(chan struct{})
	if st.elector != nil {
		st.elector.BootstrapAcquire(ctx)
		go st.elector.Run(ctx)
	}
	go func() {
		defer close(st.done)
		st.service.Run(ctx)
	}()
	c.Logger.Info().Msg("missions started")
}

// missionStopBudget bounds the wait at shutdown, so a turn that does not let
// go leaves the executor its time.
const missionStopBudget = 5 * time.Second

// stopMissions ends the loop and lets running turns give their lease back.
func (c *Container) stopMissions(ctx context.Context) {
	st := c.missions
	if st == nil || st.cancel == nil {
		return
	}
	st.cancel()
	ctx, done := context.WithTimeout(ctx, missionStopBudget)
	defer done()
	select {
	case <-st.done:
	case <-ctx.Done():
		c.Logger.Warn().Msg("missions did not stop within their shutdown budget; the next daemon takes over when the lease runs out")
	}
}

// missionsElector is the loop's elector for allElectors; nil when it is off.
func (c *Container) missionsElector() *leaderelection.Elector {
	if c.missions == nil {
		return nil
	}
	return c.missions.elector
}

// operatorDeclaresRead answers from the project's configuration: a server with
// broker_read_only declares that every tool in its allowed_tools only reads.
// In an agent's project the daemon wrote both, from the tools' names, so there
// nothing is declared by an operator.
func (c *Container) operatorDeclaresRead(projectID string) func(server, tool string) bool {
	_, agent := agentns.FromID(projectID)
	return func(server, tool string) bool {
		if agent {
			return false
		}
		project := c.Registry.GetProject(projectID)
		if project == nil {
			return false
		}
		for _, s := range project.MCP.Servers {
			if s.Name == server {
				return s.BrokerReadOnly && slices.Contains(s.AllowedTools, tool)
			}
		}
		return false
	}
}
