package ui

import (
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// GitHub #1323 (operator, 2026-12-24): an open page said "Used: mission_ask"
// and "The question is passed on", and never the question. The end of a job
// stood there as the text a model reads.
func TestMissions1323_AnOpenPageShowsTheQuestion(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	why := "the spade broke"
	job := g.task(m, "Dig the hole", persistence.TaskStatusFailed, &persistence.Execution{Status: persistence.ExecutionStatusFailed, ErrorMessage: &why})
	poll := regexp.MustCompile(`hx-get="/ui(/missions/[^"]+)"`).FindStringSubmatch(g.get(missionPath(m)))
	require.NotNil(t, poll)

	asked := func(q string) string {
		return `[{"id":"c1","type":"function","function":{"name":"mission_ask","arguments":"{\"question\":\"` + q + `\"}"}}]`
	}
	g.asks(m, "Buy a new spade, please.",
		persistence.MissionMessage{Kind: persistence.MissionMessageAssistant, ToolCalls: asked("Is the shed open?"), CreatedAt: g.now},
		persistence.MissionMessage{Kind: persistence.MissionMessageEvent, CreatedAt: g.now, Content: "Event at 2026-12-24T19:30:03Z: task " + job.ID +
			" is now FAILED.\n<untrusted_content source=\"task_outcome\">\nError: the spade broke\n</untrusted_content>"},
		persistence.MissionMessage{Kind: persistence.MissionMessageAssistant, ToolCalls: asked("Buy a new spade, please."), CreatedAt: g.now})

	says := regexp.MustCompile(`(?s)id="ml-says">.*?(?:id="ml-ask"|<form)`)
	refreshed := says.FindString(g.get(poll[1]))
	for _, want := range []string{"Buy a new spade, please.", "Answer it", "Is the shed open?", "The job “Dig the hole” ended: Failed.", "In its own words:", "Error: the spade broke"} {
		assert.Contains(t, refreshed, want)
	}
	for _, not := range []string{"untrusted_content", "mission_ask", "is now FAILED"} {
		assert.NotContains(t, refreshed, not)
	}
	assert.NotContains(t, says.FindString(g.get(missionPath(m))), "Buy a new spade", "a fresh page has it over the answer box")

	g.asks(m, "The model failed 3 times in a row.") // the daemon's own words, no mission_ask
	assert.Contains(t, says.FindString(g.get(missionPath(m))), "Buy a new spade", "an answered question stays in the conversation")
}

// "Draft opened" stood on a pull request merged hours ago, and "Done" on a job
// that changed nothing.
func TestMissions1323_AResultSaysWhatWasOpened(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	flow := []byte(`{"Steps":{"publish":{"Type":"system","Handler":"forge.open_change_request"}}}`)
	g.task(m, "Plant the tree", persistence.TaskStatusCompleted, &persistence.Execution{Status: persistence.ExecutionStatusCompleted, WorkflowSnapshot: flow,
		StateSnapshot: []byte(`{"stepResults":{"publish":{"cr_url":"https://forge.example/pull/7","state":"opened"}}}`)})
	g.task(m, "Cut the hedge", persistence.TaskStatusCompleted, &persistence.Execution{Status: persistence.ExecutionStatusCompleted, WorkflowSnapshot: flow, StateSnapshot: []byte(`{"stepResults":{}}`)})
	g.task(m, "Mend the tap", persistence.TaskStatusCompleted, &persistence.Execution{Status: persistence.ExecutionStatusCompleted, WorkflowSnapshot: flow,
		Result:        []byte(`{"message":"the defect is no longer present"}`),
		StateSnapshot: []byte(`{"stepResults":{},"unpublishedWork":{"commits":2,"base":"origin/main","ref":"refs/vornik/mission/x"}}`)})
	results := stageOf(t, g.get(missionPath(m)), "ml-results")
	for _, want := range []string{"Opened pull request #7", "See pull request #7", "merged or closed since", "Done, nothing opened",
		"Done, work not published", "2 commits that origin/main does not have"} {
		assert.Contains(t, results, want)
	}
	assert.NotContains(t, results, "Draft opened")
}

// The headline of a result was the billed part, so work on a self-hosted model
// read $0 although its price is known.
func TestMissions1323_AResultCostsWhatItsModelsCost(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	done := g.task(m, "Plant the tree", persistence.TaskStatusCompleted, &persistence.Execution{Status: persistence.ExecutionStatusCompleted})
	usage := sqlite.NewTaskLLMUsageRepository(g.db.DB)
	for i, u := range []persistence.TaskLLMUsage{{CostUSD: 0.25, CostSource: persistence.CostSourceProvider}, {CostUSD: 1.5, CostSource: persistence.CostSourceNotional}} {
		u.ID, u.TaskID, u.ProjectID, u.StepID, u.Role, u.Model, u.Source, u.RecordedAt = fmt.Sprintf("u%d", i), &done.ID, "garden", "s", "r", "m", "dispatcher", time.Now()
		require.NoError(t, usage.Record(t.Context(), &u))
	}
	results := stageOf(t, g.get(missionPath(m)), "ml-results")
	assert.Regexp(t, `(?s)Plant the tree</h3>.*?\$1\.75</span></summary>`, results)
	assert.Contains(t, results, "$1.50 of it on self-hosted models")
	assert.Contains(t, results, "This mission so far: $1.75")
	assert.Contains(t, g.get("/missions"), "$1.75 so far")
}
