package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// answers1803 gives the fix-it doctor an answer it can use, at cost1795 a turn.
type answers1803 struct{ model1795 }

func (m *answers1803) Complete(context.Context, []chat.Message) (*chat.ChatResponse, error) {
	return m.reply(`{"message":"looking into it","resolved":false}`), nil
}

func (m *answers1803) WithModel(string) chat.Provider { return m }

// GitHub #1803, found at review on 2026-12-31: a fix-it chat was refused at its
// project's hard limit, but its own cost had no project, so it never brought
// the project nearer to that limit.
func TestFixItDoctor1803_ItsCostCountsTowardsTheProjectOfTheChat(t *testing.T) {
	ctx := context.Background()
	c, db := container1795(t)
	c.ChatClient = &answers1803{}
	c.repos.FixItSessions = sqlite.NewFixItSessionRepository(db.DB)
	c.repos.StepOutcomes = sqlite.NewExecutionStepOutcomeRepository(db.DB)
	require.NoError(t, c.repos.Tasks.Create(ctx, &persistence.Task{ID: "t1803", ProjectID: "p1795",
		Status: persistence.TaskStatusFailed, Payload: []byte(`{}`)}))
	c.Registry.GetProject("p1795").Budget.DailyHardUSD = cost1795 // one turn reaches it
	d := buildFixItDoctorOrNil(c, nil)
	require.NotNil(t, d)
	projects := func() []string {
		rows, err := c.repos.LLMUsage.List(ctx, persistence.TaskLLMUsageFilter{})
		require.NoError(t, err)
		var out []string
		for _, r := range rows {
			out = append(out, r.ProjectID)
		}
		return out
	}

	// A chat about a feature of the installation has no project to charge.
	_, err := d.Converse(ctx, "", "op", "degraded_feature", "instinct", "", "why?")
	require.NoError(t, err)
	require.Equal(t, []string{""}, projects())

	first, err := d.Converse(ctx, "", "op", "failed_task", "t1803", "p1795", "why?")
	require.NoError(t, err, "the installation's chat must not use up the project's limit")
	require.ElementsMatch(t, []string{"", "p1795"}, projects())

	// The project comes from the stored chat; the caller cannot name another.
	_, err = d.Converse(ctx, first.SessionID, "op", "failed_task", "t1803", "", "and now?")
	require.ErrorContains(t, err, "budget exceeded")
	require.Len(t, projects(), 2, "a refused turn calls no model")
}
