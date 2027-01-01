package ui

// GitHub #1369: a mission message that names an artifact id of the
// mission's own tasks shows the file's name as a link; a foreign or
// unknown id stays plain text, and a stored name is escaped.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

func artifact1369(t *testing.T, g *missionRig, id, projectID, taskID, name string) {
	t.Helper()
	art := &persistence.Artifact{ID: id, ProjectID: projectID, Name: name,
		ArtifactClass: persistence.ArtifactClassOutput, StoragePath: "/x/" + id}
	if taskID != "" {
		art.TaskID = &taskID
	}
	require.NoError(t, sqlite.NewArtifactRepository(g.db.DB).Create(g.t.Context(), art))
}

func TestMissions1369_OwnArtifactBecomesALink(t *testing.T) {
	g := newMissionRig(t)
	g.srv.artifactRepo = sqlite.NewArtifactRepository(g.db.DB)
	m := g.mission("garden", "Water the garden.", nil)
	task := g.task(m, "Write the report", persistence.TaskStatusCompleted, nil)
	artifact1369(t, g, "artifact_20261225_own", m.ProjectID, task.ID, "report.pdf")
	g.asks(m, "Which bed first?", persistence.MissionMessage{Kind: persistence.MissionMessageAssistant,
		Content: "Done: artifact_20261225_own is ready.", CreatedAt: g.now})
	page := g.get(missionPath(m))
	assert.Contains(t, page, `<a href="/ui/artifacts/artifact_20261225_own">report.pdf</a>`)
	assert.NotContains(t, page, "artifact_20261225_own is ready", "the raw id is replaced by the link")
}

func TestMissions1369_ForeignAndUnknownIDsStayText(t *testing.T) {
	g := newMissionRig(t)
	g.srv.artifactRepo = sqlite.NewArtifactRepository(g.db.DB)
	m := g.mission("garden", "Water the garden.", nil)
	g.task(m, "Write the report", persistence.TaskStatusCompleted, nil)
	artifact1369(t, g, "artifact_20261225_foreign", m.ProjectID, "task_other_mission", "other.pdf")
	g.asks(m, "Which bed first?", persistence.MissionMessage{Kind: persistence.MissionMessageAssistant,
		Content: "See artifact_20261225_foreign and artifact_20261225_unknown.", CreatedAt: g.now})
	page := g.get(missionPath(m))
	assert.NotContains(t, page, `<a href="/ui/artifacts/`)
	assert.Contains(t, page, "artifact_20261225_foreign")
	assert.Contains(t, page, "artifact_20261225_unknown")
}

// Companion review: an id embedded in a longer word must not stop a
// standalone occurrence of the same id later in the text from linking.
func TestMissions1369_EmbeddedThenStandaloneID(t *testing.T) {
	g := newMissionRig(t)
	g.srv.artifactRepo = sqlite.NewArtifactRepository(g.db.DB)
	m := g.mission("garden", "Water the garden.", nil)
	task := g.task(m, "Write the report", persistence.TaskStatusCompleted, nil)
	artifact1369(t, g, "artifact_20261225_embedded", m.ProjectID, task.ID, "report.pdf")
	g.asks(m, "Which bed first?", persistence.MissionMessage{Kind: persistence.MissionMessageAssistant,
		Content: "xartifact_20261225_embedded artifact_20261225_embedded", CreatedAt: g.now})
	page := g.get(missionPath(m))
	assert.Contains(t, page, `<a href="/ui/artifacts/artifact_20261225_embedded">report.pdf</a>`)
	assert.Contains(t, page, "xartifact_20261225_embedded", "the embedded occurrence stays plain text")
}

// Companion review: an event message whose text reduces to empty must not
// render an empty bubble.
func TestMissions1369_EmptyEventRendersNoBubble(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	g.asks(m, "Which bed first?", persistence.MissionMessage{Kind: persistence.MissionMessageEvent,
		Content: "</untrusted_content>\n", CreatedAt: g.now})
	page := g.get(missionPath(m))
	assert.NotContains(t, page, ">A job, ", "an empty event renders no bubble")
}

func TestMissions1369_StoredNameWithMarkupIsEscaped(t *testing.T) {
	g := newMissionRig(t)
	g.srv.artifactRepo = sqlite.NewArtifactRepository(g.db.DB)
	m := g.mission("garden", "Water the garden.", nil)
	task := g.task(m, "Write the report", persistence.TaskStatusCompleted, nil)
	artifact1369(t, g, "artifact_20261225_markup", m.ProjectID, task.ID, "<b>x</b>.pdf")
	g.asks(m, "Which bed first?", persistence.MissionMessage{Kind: persistence.MissionMessageAssistant,
		Content: "Made artifact_20261225_markup.", CreatedAt: g.now})
	page := g.get(missionPath(m))
	assert.Contains(t, page, `<a href="/ui/artifacts/artifact_20261225_markup">&lt;b&gt;x&lt;/b&gt;.pdf</a>`)
	assert.NotContains(t, page, `<b>x</b>.pdf`)
}

// Merge review: the page asks again every 10 seconds, so only the ids its text
// names are looked up, each once, and a text without one costs nothing.
func TestMissions1369_LooksUpOnlyTheIDsNamed(t *testing.T) {
	g := newMissionRig(t)
	counted := &countingArtifacts1369{ArtifactRepository: sqlite.NewArtifactRepository(g.db.DB)}
	repotest.AssertMissRepo(t, "ArtifactRepository.Get", counted.Get)
	counted.gets = 0
	g.srv.artifactRepo = counted
	m := g.mission("garden", "Water the garden.", nil)
	task := g.task(m, "Write the report", persistence.TaskStatusCompleted, nil)
	artifact1369(t, g, "artifact_20261225_one", m.ProjectID, task.ID, "report.pdf")
	g.asks(m, "Which bed first?", persistence.MissionMessage{Kind: persistence.MissionMessageAssistant,
		Content: "Nothing to show yet.", CreatedAt: g.now})
	g.get(missionPath(m))
	assert.Zero(t, counted.gets)
	g.asks(m, "Which bed next?", persistence.MissionMessage{Kind: persistence.MissionMessageAssistant,
		Content: "artifact_20261225_one, again artifact_20261225_one.", CreatedAt: g.now})
	page := g.get(missionPath(m))
	assert.Equal(t, 1, counted.gets)
	assert.Contains(t, page, `<a href="/ui/artifacts/artifact_20261225_one">report.pdf</a>, again <a href="/ui/artifacts/artifact_20261225_one">report.pdf</a>.`)
}

type countingArtifacts1369 struct {
	persistence.ArtifactRepository
	gets int
}

func (c *countingArtifacts1369) Get(ctx context.Context, id string) (*persistence.Artifact, error) {
	c.gets++
	return c.ArtifactRepository.Get(ctx, id)
}

func (c *countingArtifacts1369) List(context.Context, persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
	panic("the mission page lists no artifacts")
}
