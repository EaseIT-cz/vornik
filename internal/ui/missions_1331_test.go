package ui

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1331: the question's answers and reasons stood in one block of text
// that filled the conversation.
func TestMissions1331_AQuestionComesInItsParts(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	g.asks(m, "Which bed first?\n\nYou can answer:\n- <b>left</b>\n- The right")
	page := g.get(missionPath(m))
	assert.Contains(t, page, `data-on-click="mission-answer" data-text="&lt;b&gt;left&lt;/b&gt;"`)
	assert.NotContains(t, page, "<b>left")
	g.asks(m, missions.OutsideWarning+"\n\nWhich bed first?\n\nYou can answer:\n- The left")
	page = g.get(missionPath(m))
	assert.Contains(t, page, "<li>The left</li>")
	assert.NotContains(t, page, "mission-answer", "outside words are not one click from the operator's own")
}

func TestMissions1331_FinishedJobsAreCountedByKind(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	run := func(state string) *persistence.Execution {
		return &persistence.Execution{Status: persistence.ExecutionStatusCompleted, WorkflowSnapshot: []byte(`{"Steps":{"publish":{"Type":"system","Handler":"forge.open_change_request"}}}`), StateSnapshot: []byte(state)}
	}
	g.task(m, "Plant the tree", persistence.TaskStatusCompleted, run(`{"stepResults":{"publish":{"cr_url":"https://forge.example/pull/7","state":"opened"}}}`))
	g.task(m, "Cut the hedge", persistence.TaskStatusCompleted, run(`{}`))
	g.task(m, "Dig the hole", persistence.TaskStatusCancelled, run(`{}`))
	page := g.get(missionPath(m))
	for _, want := range []string{`>All <span>3</span>`, `>Drafts <span>1</span>`, `>Other <span>2</span>`} {
		assert.Contains(t, page, want)
	}
	assert.NotContains(t, page, "Failed <span>", "a filter that would show nothing is left out")
	assert.Regexp(t, `data-kind="draft"><summary>.*Plant the tree`, page)
}
