package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// errMissionCheckMissing marks the case of an executor built without the check.
var errMissionCheckMissing = errors.New("no check")

type missionLimitFunc func(string) error

func (f missionLimitFunc) CheckDailyLimit(_ context.Context, id string, _ time.Time) error {
	return f(id)
}

// GitHub #1230, design 10.7: a mission's task parks before its next step when
// the mission's tokens for today are used up, also when they cannot be read.
func TestMissionLimit_ParksBeforeTheNextStep_1230(t *testing.T) {
	mission := "msn-1"
	for name, tc := range map[string]struct {
		mission *string
		err     error
		reason  string // "" = the step runs
	}{
		"at the limit":     {&mission, persistence.ErrMissionDailyLimit, "mission_daily_limit"},
		"unreadable":       {&mission, errors.New("db down"), "mission_limit_unavailable"},
		"below the limit":  {&mission, nil, ""},
		"no mission's own": {nil, persistence.ErrMissionDailyLimit, ""},
		"no check wired":   {&mission, errMissionCheckMissing, "mission_limit_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			msg, tr := &fakeMessageRepo{}, newFakeTaskRepo()
			e := newBudgetGateExecutor(nil, msg, tr, nil)
			e.llmUsageRepo = nil // the mission's limit does not depend on the project's budget gate
			WithMissionLimit(missionLimitFunc(func(id string) error {
				if id != mission {
					t.Fatalf("asked for mission %q", id)
				}
				return tc.err
			}))(e)
			if errors.Is(tc.err, errMissionCheckMissing) {
				e.missionLimit = nil
			}
			task := &persistence.Task{ID: "t", ProjectID: "p1", Status: persistence.TaskStatusRunning, MissionID: tc.mission}
			err := e.enforceTaskBudget(context.Background(), task, &persistence.Execution{ID: "e1"}, nil, "step")
			if tc.reason == "" {
				if err != nil || len(tr.calls) != 0 {
					t.Fatalf("the step must run: err %v, transitions %+v", err, tr.calls)
				}
				return
			}
			if !IsLeadHandoff(err) || len(tr.calls) != 1 || tr.calls[0].to != persistence.TaskStatusAwaitingInput {
				t.Fatalf("want a park, got err %v, transitions %+v", err, tr.calls)
			}
			decision, _ := lastCheckpoint(t, msg)["decision"].(map[string]any)
			if decision["kind"] != "mission_limit" || decision["reason"] != tc.reason {
				t.Fatalf("checkpoint decision %v, want %s", decision, tc.reason)
			}
		})
	}
}

// Work in another project, or outside the mission's tasks, is refused when
// the step runs (design 10.5).
func TestMission_RefusesWorkItCannotCountOrStop_1230(t *testing.T) {
	mission := "msn-1"
	task := &persistence.Task{ID: "t", ProjectID: "p1", MissionID: &mission}
	exec := &persistence.Execution{ID: "x"}
	cpc := newMockCPCRepo()
	e := &Executor{logger: zerolog.Nop(), cpcRepo: cpc, workflows: &MockWorkflowResolver{}}
	_, callErr := e.handleCallProjectStep(context.Background(), task, exec, "call", makeCallStep(), nil, nil)
	_, spawnErr := e.handleSpawnProjectStep(context.Background(), task, exec, "spawn", &registry.WorkflowStep{Type: "spawn_project"}, nil)
	for kind, err := range map[string]error{"call_project": callErr, "spawn_project": spawnErr} {
		if err == nil || !strings.Contains(err.Error(), "MISSION_REFUSED") {
			t.Errorf("%s: %v, want MISSION_REFUSED", kind, err)
		}
	}
	if len(cpc.rows) != 0 {
		t.Fatalf("a call was recorded: %v", cpc.rows)
	}
	if err := refuseInMission(&persistence.Task{ID: "t"}, "call_project", "s"); err != nil {
		t.Fatalf("a task without a mission is refused: %v", err)
	}
}
