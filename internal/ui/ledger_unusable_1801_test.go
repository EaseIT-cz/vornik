package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1801, found at review on 2026-12-31: the console recorded what a model
// call cost only when it could use the answer, and the help text of a connection
// without a project not at all.

// paid1801 charges 100 tokens for each scripted answer; "" is a reply without
// choices. The person leaves the page while the last one is on its way.
type paid1801 struct {
	chat.Provider
	answers []string
	calls   int
	leave   context.CancelFunc
}

func (p *paid1801) Model() string { return "asked" }
func (p *paid1801) Complete(context.Context, []chat.Message) (*chat.ChatResponse, error) {
	resp := &chat.ChatResponse{Model: "served", Recipient: "openai:model.example"}
	resp.Usage.PromptTokens = 100
	if text := p.answers[p.calls]; text != "" {
		resp.Choices = append(resp.Choices, struct {
			Index        int          `json:"index"`
			Message      chat.Message `json:"message"`
			FinishReason string       `json:"finish_reason"`
		}{Message: chat.Message{Role: "assistant", Content: text}})
	}
	if p.calls++; p.calls == len(p.answers) {
		p.leave()
	}
	return resp, nil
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

func TestLedger1801_ConsoleCallsAreRecorded(t *testing.T) {
	wizard := func(s *Server, w http.ResponseWriter, r *http.Request) { s.WizardGenerate(w, r, "wizdemo") }
	help := func(s *Server, w http.ResponseWriter, r *http.Request) { s.IntegrationAssist(w, r, "telegram") }
	field := url.Values{"field": {"bot_token"}}
	draft := url.Values{"kind": {"swarm_role"}, "projectId": {"wizdemo"}, "targetId": {"seed-swarm"},
		"subjectId": {"lead"}, "action": {"draft"}, "currentValue": {"x"}}
	for name, tc := range map[string]struct {
		answers []string
		form    url.Values
		call    func(*Server, http.ResponseWriter, *http.Request)
		project string
		status  int
	}{
		"swarm that is not JSON":     {[]string{"sorry"}, nil, wizard, "wizdemo", http.StatusBadGateway},
		"swarm without an answer":    {[]string{""}, nil, wizard, "wizdemo", http.StatusBadGateway},
		"workflow that is not JSON":  {[]string{validSwarmJSON("wizdemo-swarm"), "sorry"}, nil, wizard, "wizdemo", http.StatusBadGateway},
		"draft without an answer":    {[]string{""}, draft, (*Server).AssistantSuggest, "wizdemo", http.StatusBadGateway},
		"help without a project":     {[]string{"Ask BotFather."}, field, help, "", http.StatusOK},
		"help, but no answer for it": {[]string{""}, field, help, "", http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			root := writeWizardFixture(t)
			reg := registry.New()
			require.NoError(t, reg.Load(root))
			llm, err := NewProviderAssistant(&paid1801{answers: tc.answers, leave: cancel})
			require.NoError(t, err)
			usage := strict1801{sqlite.NewTaskLLMUsageRepository(sqlitetest.Memory(t).DB)}
			s := NewServer(WithProjectRegistry(reg), WithConfigReloader(&reloadingReloader{reg: reg, root: root}),
				WithAssistantLLM(llm), WithAssistantDefaultModel("asked"), WithLLMUsageRepository(usage))

			req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(tc.form.Encode())).WithContext(ctx)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			tc.call(s, rec, withAuthOff(req))
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Error(t, ctx.Err())

			rows, err := usage.List(context.Background(), persistence.TaskLLMUsageFilter{})
			require.NoError(t, err)
			require.Len(t, rows, len(tc.answers), "each paid call has one row")
			for _, r := range rows {
				require.Equal(t, []any{"_authoring", tc.project, "served", int64(100)}, []any{r.Source, r.ProjectID, r.Model, r.PromptTokens})
			}
		})
	}
}
