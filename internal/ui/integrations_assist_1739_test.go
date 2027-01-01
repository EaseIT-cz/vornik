package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
)

// GitHub #1739 (security audit #1697): the integrations helper sent any text to
// the installation's model, without a limit and on no project's budget.

func ask1739(s *Server, form url.Values, as func(*http.Request) *http.Request) *httptest.ResponseRecorder {
	form.Set("field", "team_id")
	form.Set("project", "form-demo")
	rec := httptest.NewRecorder()
	s.integrationsRouter(rec, as(formRequest("/integrations/slack/assist", form)))
	return rec
}

func member1739(key string) func(*http.Request) *http.Request {
	return func(r *http.Request) *http.Request {
		r = withProjectScope(r, "form-demo")
		return r.WithContext(api.ContextWithAPIKeyForTesting(r.Context(), key))
	}
}

func TestIntegrationAssist_LongQuestionIsRefused_Issue1739(t *testing.T) {
	reg, _ := integrationsProjectRegistry(t)
	llm := &fakeAssistantLLM{result: &AssistantResult{Text: "Under Settings."}}
	s := NewServer(WithProjectRegistry(reg), WithAssistantLLM(llm))

	rec := ask1739(s, url.Values{"question": {strings.Repeat("ž", assistMaxQuestionChars+1)}}, member1739("sk-one"))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "too long")
	assert.Zero(t, llm.calls)

	rec = ask1739(s, url.Values{"question": {strings.Repeat("ž", assistMaxQuestionChars)}}, member1739("sk-one"))
	assert.Equal(t, http.StatusOK, rec.Code, "characters are counted, not bytes")
	assert.Equal(t, 1, llm.calls)
}

func TestIntegrationAssist_EachCallerHasALimit_Issue1739(t *testing.T) {
	reg, _ := integrationsProjectRegistry(t)
	llm := &fakeAssistantLLM{result: &AssistantResult{Text: "Under Settings."}}
	s := NewServer(WithProjectRegistry(reg), WithAssistantLLM(llm))

	for i := range assistCallsPerWindow {
		rec := ask1739(s, url.Values{}, member1739("sk-one"))
		require.Equal(t, http.StatusOK, rec.Code, "question %d", i+1)
		require.Contains(t, rec.Body.String(), "Under Settings.")
	}
	rec := ask1739(s, url.Values{}, member1739("sk-one"))
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Contains(t, rec.Body.String(), "try again in a minute")
	assert.Equal(t, assistCallsPerWindow, llm.calls, "a refused question must not reach the model")

	assert.Equal(t, http.StatusOK, ask1739(s, url.Values{}, member1739("sk-two")).Code, "another caller")
	assert.Equal(t, http.StatusOK, ask1739(s, url.Values{}, withAuthOff).Code, "an installation without sign-in")
}

func TestIntegrationAssist_ProjectBudget_Issue1739(t *testing.T) {
	reg, _ := integrationsProjectRegistry(t)
	reg.GetProject("form-demo").Budget.DailyHardUSD = 5
	llm := &fakeAssistantLLM{result: &AssistantResult{Text: "Under Settings.", PromptTokens: 100, CompletionTokens: 20}}
	usage := &fakeUsageRepo{Spend: 4}
	s := NewServer(WithProjectRegistry(reg), WithAssistantLLM(llm), WithLLMUsageRepository(usage))

	require.Equal(t, http.StatusOK, ask1739(s, url.Values{}, member1739("sk-one")).Code)
	require.Len(t, usage.Recorded, 1, "the cost of the answer counts on the project")
	assert.Equal(t, "form-demo", usage.Recorded[0].ProjectID)

	usage.Spend = 5
	rec := ask1739(s, url.Values{}, member1739("sk-one"))
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Contains(t, rec.Body.String(), "daily budget exceeded")
	assert.Equal(t, 1, llm.calls)
}
