package executor

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/testutil/repowalk"
)

// GitHub #1308, missions design 10.20: a mission's task may call the projects
// its own project lists, and no other.
func TestMissionCall_OnlyAListedProject_1308(t *testing.T) {
	withInterProjectEnabled(t)
	mission := "msn-1"
	for name, tc := range map[string]struct {
		mission *string
		list    []string
		refused bool
	}{
		"listed":                      {&mission, []string{"other", "architect"}, false},
		"no list, as before":          {&mission, nil, true},
		"another one listed":          {&mission, []string{"other"}, true},
		"a pattern is not a name":     {&mission, []string{"*", "arch*"}, true},
		"no mission: the list is not": {nil, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			cpc := newMockCPCRepo()
			e, tasks := newCallProjectExecutor(&MockWorkflowResolver{projects: map[string]*registry.Project{
				"caller":    {ID: "caller", Missions: registry.ProjectMissions{CallProjects: tc.list}},
				"architect": {ID: "architect", AcceptCallsFrom: []string{"caller"}},
			}}, cpc)
			task := &persistence.Task{ID: "t-caller", ProjectID: "caller", MissionID: tc.mission}
			res, err := e.handleCallProjectStep(context.Background(), task, &persistence.Execution{ID: "x"}, "call", makeCallStep(), nil, nil)
			if tc.refused {
				require.ErrorContains(t, err, "MISSION_REFUSED")
				assert.Contains(t, err.Error(), "missions.call_projects")
				assert.Empty(t, cpc.rows, "a refused call leaves no row")
				return
			}
			require.NoError(t, err)
			called, err := tasks.Get(context.Background(), res.CalleeTaskID)
			require.NoError(t, err)
			assert.Equal(t, "architect", called.ProjectID)
			require.NotNil(t, called.ParentTaskID)
			assert.Equal(t, "t-caller", *called.ParentTaskID, "the caller is the parent: admission and the write gates go by it")
			assert.NotNil(t, called.CrossProjectCallID)
		})
	}
}

// calledSources is the part of the mission repository a returning call uses.
type calledSources struct {
	below   map[string][]persistence.TaintedStepRow
	readErr error
	saveErr error
	got     map[string][]persistence.MissionSource
	asked   []string // whose subtasks were read
}

func (c *calledSources) SourcesBelow(_ context.Context, id string) ([]persistence.TaintedStepRow, error) {
	return c.below[id], c.readErr
}

func (c *calledSources) SubtaskSources(_ context.Context, id string) ([]persistence.TaintedStepRow, error) {
	c.asked = append(c.asked, id)
	return c.below[id], c.readErr
}

func (c *calledSources) InheritSources(_ context.Context, id string, s []persistence.MissionSource) error {
	if c.saveErr != nil {
		return c.saveErr
	}
	c.got[id] = append(c.got[id], s...)
	return nil
}

// What the called task read comes back to the caller before the result does.
// When that fails, the call fails where the project's mode holds writes.
func TestMissionCall_OutsideTextComesBack_1308(t *testing.T) {
	mission, called := "msn-1", "t-called"
	hostile := taintlineage.MissionSource(taintlineage.StepTaint{Sources: []taintlineage.Source{
		{Tool: "scrape", Ref: "https://hostile.example", Severity: taintlineage.SeverityHigh}}, MaxSeverity: taintlineage.SeverityHigh, RequiresReview: true})
	row := persistence.TaintedStepRow{TaskID: called, RequiresReview: true, UntrustedSources: hostile.Sources}
	down := errors.New("db down")
	for name, tc := range map[string]struct {
		mission  *string
		mode     taintlineage.Mode
		status   persistence.CrossProjectCallStatus
		noCallee bool
		readErr  error
		saveErr  error
		copied   bool
		kind     callResumeKind
	}{
		"a result":                      {mission: &mission, mode: taintlineage.ModeEnforce, status: persistence.CPCStatusCompleted, copied: true, kind: callResumeContinue},
		"an error text":                 {mission: &mission, mode: taintlineage.ModeEnforce, status: persistence.CPCStatusFailed, copied: true, kind: callResumeOnFail},
		"no mission":                    {mode: taintlineage.ModeEnforce, status: persistence.CPCStatusCompleted, kind: callResumeContinue},
		"not resolved yet":              {mission: &mission, mode: taintlineage.ModeEnforce, status: persistence.CPCStatusRunning, kind: callResumePause},
		"unreadable, enforce":           {mission: &mission, mode: taintlineage.ModeEnforce, status: persistence.CPCStatusCompleted, readErr: down, kind: callResumeOnFail},
		"not saved, judge":              {mission: &mission, mode: taintlineage.ModeJudge, status: persistence.CPCStatusCompleted, saveErr: down, kind: callResumeOnFail},
		"not saved, advisory":           {mission: &mission, mode: taintlineage.ModeAdvisory, status: persistence.CPCStatusCompleted, saveErr: down, kind: callResumeContinue},
		"called task unknown, enforce":  {mission: &mission, mode: taintlineage.ModeEnforce, status: persistence.CPCStatusCompleted, noCallee: true, kind: callResumeOnFail},
		"called task unknown, advisory": {mission: &mission, mode: taintlineage.ModeAdvisory, status: persistence.CPCStatusCompleted, noCallee: true, kind: callResumeContinue},
	} {
		t.Run(name, func(t *testing.T) {
			sources := &calledSources{below: map[string][]persistence.TaintedStepRow{called: {row}}, readErr: tc.readErr, saveErr: tc.saveErr, got: map[string][]persistence.MissionSource{}}
			cpc := newMockCPCRepo()
			cpc.rows["ccp_1"] = cpcRow(tc.status, `{"data":{"answer":"from the called task"}}`, "text of the called task")
			if !tc.noCallee {
				cpc.rows["ccp_1"].CalleeTaskID = &called
			}
			e, _ := newCallProjectExecutor(&MockWorkflowResolver{}, cpc)
			WithCalledSources(sources, func(project string) taintlineage.Mode {
				assert.Equal(t, "p", project, "the mode is the caller's project's")
				return tc.mode
			})(e)
			state := &executionState{CallResume: &callResume{StepID: "call", CPCID: "ccp_1"}}
			out := e.applyCallResume(context.Background(), &persistence.Task{ID: "t", ProjectID: "p", MissionID: tc.mission}, callResumePlan(true), state)
			assert.Equal(t, tc.kind, out.kind)
			if tc.copied {
				require.Len(t, sources.got["t"], 1)
				assert.Equal(t, hostile.Hash, sources.got["t"][0].Hash)
				assert.True(t, sources.got["t"][0].RequiresReview)
			} else {
				assert.Empty(t, sources.got)
			}
			if tc.kind == callResumeOnFail && !tc.copied {
				all, err := json.Marshal(state)
				require.NoError(t, err)
				assert.False(t, strings.Contains(string(all), "called task\""), "words of the called task came back without their sources: %s", all)
				assert.ErrorContains(t, out.err, "outside sources")
			}
		})
	}
}

// Admission lets a task of another project in when it carries a call's id
// (AdmitMissionTask), so only the step that checked the lists may set one.
func TestCrossProjectCallID_IsSetInOnePlace_1308(t *testing.T) {
	set := regexp.MustCompile(`CrossProjectCallID(:|\s*=)\s`)
	var found []string
	examined := 0
	require.NoError(t, filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && repowalk.SkipDir("..", path, d.Name(), "persistence") {
			return filepath.SkipDir // the repositories copy the column, they do not decide it
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		examined++
		text, err := os.ReadFile(path)
		if set.Match(text) {
			found = append(found, filepath.ToSlash(path))
		}
		return err
	}))
	assert.Equal(t, []string{"../executor/call_project.go"}, found, "of %d files under internal", examined)
	assert.Greater(t, examined, 1000, "the walk must have read the tree")
}
