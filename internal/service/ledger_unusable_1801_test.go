package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// GitHub #1801, found at review on 2026-12-31: callers recorded a model call
// only when its answer could be used, and the check of a model before it is
// saved recorded none. The container wires each here over a real SQLite ledger.

// model1801 charges for an answer that cannot be used, and the caller's context
// ends meanwhile. Without choices the answer is not even a text.
type model1801 struct {
	model1795
	noChoices bool
	leave     context.CancelFunc
}

func (m *model1801) Complete(ctx context.Context, msgs []chat.Message) (*chat.ChatResponse, error) {
	resp, err := m.model1795.Complete(ctx, msgs)
	resp.Choices[0].Message.Content = `{"message":""}`
	if m.noChoices {
		resp.Choices = nil
	}
	m.leave()
	return resp, err
}

func (m *model1801) CompleteWithTools(ctx context.Context, msgs []chat.Message, _ []chat.Tool) (*chat.ChatResponse, error) {
	return m.Complete(ctx, msgs)
}

// strict1801 refuses a write whose context has ended, as PostgreSQL's does and
// SQLite's does not.
type strict1801 struct {
	persistence.TaskLLMUsageRepository
}

func (r strict1801) Record(ctx context.Context, u *persistence.TaskLLMUsage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.TaskLLMUsageRepository.Record(ctx, u)
}

func (m *model1801) WithModel(string) chat.Provider { return m }

func TestLedger1801_AnUnusableAnswerIsRecorded(t *testing.T) {
	for source, tc := range map[string]struct {
		role, project string
		call          func(t *testing.T, ctx context.Context, c *Container)
	}{
		"project_wizard": {"project_wizard", "", func(t *testing.T, ctx context.Context, c *Container) {
			w := buildProjectWizard(c)
			require.NotNil(t, w)
			_, err := w.Converse(ctx, "", "op", "make a project")
			require.Error(t, err)
		}},
		"fix_it_doctor": {"fix_it_doctor", "p1795", func(t *testing.T, ctx context.Context, c *Container) {
			d := buildFixItDoctorOrNil(c, nil)
			require.NotNil(t, d)
			_, err := d.Converse(ctx, "", "op", "failed_task", "t1801", "p1795", "why?")
			require.Error(t, err)
		}},
		persistence.TaskLLMUsageSourcePostMortem: {"post_mortem", "p1795", func(t *testing.T, ctx context.Context, c *Container) {
			e := c.buildPostMortemExplainer()
			require.NotNil(t, e)
			_, err := e.Generate(ctx, "t1801", false)
			require.Error(t, err)
		}},
		persistence.TaskLLMUsageSourceModelCheck: {"model_check", "", func(t *testing.T, ctx context.Context, c *Container) {
			require.False(t, c.modelChecker().Check(ctx, "another-model").OK)
		}},
	} {
		for name, noChoices := range map[string]bool{"text": false, "no choices": true} {
			if source == persistence.TaskLLMUsageSourcePostMortem && !noChoices {
				continue // any text is a usable explanation
			}
			t.Run(source+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c, db := container1795(t)
				c.repos.LLMUsage = strict1801{c.repos.LLMUsage}
				c.ChatClient = &model1801{noChoices: noChoices, leave: cancel}
				c.Config.Chat.Model = "m-1795"
				c.ConfigPath = t.TempDir() + "/config.yaml"
				t.Setenv("VORNIK_TEMPLATES_DIR", t.TempDir())
				c.repos.ProjectWizardSessions = sqlite.NewProjectWizardSessionRepository(db.DB)
				c.repos.FixItSessions = sqlite.NewFixItSessionRepository(db.DB)
				c.repos.PostMortems = sqlite.NewTaskPostMortemRepository(db.DB)
				c.repos.StepOutcomes = sqlite.NewExecutionStepOutcomeRepository(db.DB)
				require.NoError(t, c.repos.Tasks.Create(ctx, &persistence.Task{ID: "t1801", ProjectID: "p1795",
					Status: persistence.TaskStatusFailed, Payload: []byte(`{}`)}))

				tc.call(t, ctx, c)
				require.Error(t, ctx.Err(), "the caller must have left before the row is written")
				rows, err := c.repos.LLMUsage.List(context.Background(), persistence.TaskLLMUsageFilter{})
				require.NoError(t, err)
				require.Len(t, rows, 1, "the call left no row, or more than one")
				r := rows[0]
				require.Equal(t, []any{source, tc.role, tc.project, "m-1795", int64(1000), cost1795},
					[]any{r.Source, r.Role, r.ProjectID, r.Model, r.PromptTokens, r.CostUSD})
			})
		}
	}
}
