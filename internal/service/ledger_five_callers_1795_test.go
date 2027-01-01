package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/controlplane"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1795, found at review on 2026-12-31: five kinds of model call wrote no
// usage row, so their cost was in no report and counted towards no limit. Here
// the container wires four of them over a real SQLite ledger, and each makes one
// call whose answer cannot be used, which is paid all the same. The fifth, the
// skill distiller, is in TestDistillE2E_UIFormGoalIsDistilled.

const cost1795 = 0.25

// model1795 charges cost1795 for every call and says "no" to it. A chat turn
// first asks for one tool.
type model1795 struct{ turns int }

func (m *model1795) reply(content string, calls ...chat.ToolCall) *chat.ChatResponse {
	cost := cost1795
	resp := &chat.ChatResponse{Model: "m-1795", Recipient: "openai:model.example"}
	resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.ProviderCostUSD = 1000, 10, &cost
	resp.Choices = append(resp.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: chat.Message{Role: "assistant", Content: content, ToolCalls: calls}, FinishReason: "stop"})
	return resp
}

func (m *model1795) Complete(context.Context, []chat.Message) (*chat.ChatResponse, error) {
	return m.reply("no"), nil
}

func (m *model1795) CompleteWithTools(context.Context, []chat.Message, []chat.Tool) (*chat.ChatResponse, error) {
	if m.turns++; m.turns > 1 {
		return m.reply("no"), nil
	}
	call := chat.ToolCall{ID: "c1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "bash", `{"command":"pip install x"}` // medium risk
	return m.reply("", call), nil
}

func (m *model1795) CompleteWithToolsStream(ctx context.Context, msgs []chat.Message, tools []chat.Tool, _ chat.StreamCallback) (*chat.ChatResponse, error) {
	return m.CompleteWithTools(ctx, msgs, tools)
}
func (*model1795) Model() string            { return "m-1795" }
func (*model1795) SetMetrics(*chat.Metrics) {}

type observer1795 struct{}

func (observer1795) Observe(context.Context, string) (*controlplane.DiagnoseBundle, error) {
	return &controlplane.DiagnoseBundle{Focus: "p1795", ProjectID: "p1795"}, nil
}

func TestLedger1795_EveryCallerIsRecorded(t *testing.T) {
	ctx := context.Background()
	for source, tc := range map[string]struct {
		role string
		call func(t *testing.T, c *Container)
	}{
		persistence.TaskLLMUsageSourceAutonomy: {"autonomy_lead", func(t *testing.T, c *Container) {
			c.initAutonomy()
			require.NotNil(t, c.autonomyManager)
			t.Cleanup(c.autonomyManager.Stop)
			c.autonomyManager.Start()
		}},
		persistence.TaskLLMUsageSourceIntentJudge: {"intent_judge", func(t *testing.T, c *Container) {
			c.initDispatcher()
			require.NotNil(t, c.Dispatcher)
			c.Dispatcher.Process(ctx, dispatcher.Request{Project: "p1795", AllowedProjects: []string{"*"},
				Messages: []chat.Message{{Role: "user", Content: "install x"}}})
		}},
		persistence.TaskLLMUsageSourceDiagnose: {"diagnose", func(t *testing.T, c *Container) {
			d := c.newDiagnoser()
			require.NotNil(t, d)
			d.Observe = observer1795{}
			_, _, err := d.Diagnose(ctx, "p1795", false)
			require.Error(t, err, "the answer must be one that cannot be used")
		}},
		persistence.TaskLLMUsageSourceReminderParser: {"reminder_parser", func(t *testing.T, c *Container) {
			s := api.NewServer(api.WithLogger(zerolog.Nop()), api.WithChatProvider(c.ChatClient),
				api.WithReminderRepository(c.repos.Reminders), api.WithLLMUsageRepository(c.repos.LLMUsage))
			rec := httptest.NewRecorder()
			s.CreateReminderFromText(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reminders/from-text",
				strings.NewReader(`{"text":"tomorrow","operator_id":"o","channel":"telegram","channel_ref":"1","project_id":"p1795"}`)))
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, "the answer must be one that cannot be used: %s", rec.Body)
		}},
	} {
		t.Run(source, func(t *testing.T) {
			c, db := container1795(t)
			tc.call(t, c)
			var row *persistence.TaskLLMUsage
			require.Eventually(t, func() bool {
				rows, err := c.repos.LLMUsage.List(ctx, persistence.TaskLLMUsageFilter{Source: &source})
				require.NoError(t, err)
				if len(rows) > 0 {
					row = rows[0]
				}
				return row != nil
			}, 5*time.Second, 10*time.Millisecond, "the call left no row in the ledger")
			require.Equal(t, []any{"p1795", tc.role, "m-1795", int64(1000), cost1795},
				[]any{row.ProjectID, row.Role, row.Model, row.PromptTokens, row.CostUSD})
			var recipient string
			require.NoError(t, db.QueryRow(`SELECT recipient FROM task_llm_usage WHERE source = ?`, source).Scan(&recipient))
			require.Equal(t, "openai:model.example", recipient)
			require.Nil(t, row.TaskID)
			spent, err := c.repos.LLMUsage.SumCostByProject(ctx, "p1795", time.Now().Add(-time.Hour), time.Time{})
			require.NoError(t, err)
			require.GreaterOrEqual(t, spent, cost1795, "the call must count towards the project's limits")
		})
	}
}

func container1795(t *testing.T) (*Container, *sqlite.DB) {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"workflows/w1.md": "---\nworkflowId: \"w1\"\ndisplayName: \"W\"\nentrypoint: \"go\"\nsteps:\n  go:\n    type: \"agent\"\n    role: \"coder\"\n    on_success: \"done\"\nterminals:\n  done:\n    status: \"COMPLETED\"\n---\n\n## Prompts\n\n### go\n\nDo the thing.\n",
		"swarms/s1.md":    "---\nswarmId: \"s1\"\ndisplayName: \"S\"\nroles:\n  - name: \"coder\"\n    runtime:\n      image: \"test:latest\"\n---\n",
		"projects/p1795.yaml": "projectId: \"p1795\"\ndisplayName: \"P\"\nswarmId: \"s1\"\ndefaultWorkflowId: \"w1\"\n" +
			"autonomy:\n  enabled: true\n  mode: llm\n  goal: \"tick\"\n  pollInterval: \"1h\"\n",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(body), 0o644))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	db := sqlitetest.Memory(t)
	c := &Container{
		Logger: zerolog.Nop(), ChatClient: &model1795{}, Config: &config.Config{}, Registry: reg,
		repos: &storage.Repositories{
			Tasks: sqlite.NewTaskRepository(db.DB), Executions: sqlite.NewExecutionRepository(db.DB),
			ToolAudit: sqlite.NewToolAuditRepository(db.DB), LLMUsage: sqlite.NewTaskLLMUsageRepository(db.DB),
			AutonomyEvaluations: sqlite.NewAutonomyEvaluationRepository(db.DB), IntentVerdicts: sqlite.NewIntentVerdictRepository(db.DB),
			Proposals: sqlite.NewProposalRepository(db.DB), Reminders: sqlite.NewReminderRepository(db.DB),
		},
	}
	c.providers.ControlPlaneDiagnosis = true
	return c, db
}
