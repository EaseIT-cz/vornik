package service

// GitHub #1819 (2026-07-25-vornik-report-design.md section 14): the chat could
// prepare a bug report only, and the one a person made said "unstamped" and
// "unknown". Driven as in chat_adjust_task_1818_test.go: a Telegram message
// through the real receiver and dispatcher.

import (
	"net/url"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/observability"
)

func (w *adjustWorld) reports(args map[string]any) (answer string, links []*url.URL) {
	w.t.Helper()
	w.Dispatcher.SetProblemReportBuilder(&problemReportBuilder{version: "2027.1.1", edition: "enterprise", buildDate: "2027-01-06",
		hostname: func() (string, error) { return "greenhouse", nil }})
	w.model.tool, w.model.args = "report_problem", args
	answer = w.says(w.typed("about Vornik itself"))
	for _, m := range regexp.MustCompile(`\]\((https://[^)]+)\)`).FindAllStringSubmatch(answer, -1) {
		u, err := url.Parse(m[1])
		require.NoError(w.t, err)
		require.Regexp(w.t, `^https://github\.com/EaseIT-cz/vornik/`, m[1], "the public repository on every edition")
		links = append(links, u)
	}
	return answer, links
}

func TestChatReport1819_Bug(t *testing.T) {
	answer, links := newAdjustWorld(t).reports(map[string]any{"summary": "answers stopped on greenhouse after the upgrade"})
	require.Contains(t, answer, "nothing has been submitted yet")
	require.Len(t, links, 2)
	q := links[0].Query()
	require.Equal(t, "bug_report.yml", q.Get("template"))
	require.Equal(t, "2027.1.1", q.Get("version"))
	require.Contains(t, q.Get("what_happened"), "- **build:** 2027-01-06")
	require.Contains(t, q.Get("what_happened"), "after the upgrade")
	require.NotContains(t, answer, "greenhouse", "the host's name is public nowhere")
	require.Equal(t, "is:issue answers stopped upgrade", links[1].Query().Get("q"))
}

func TestChatReport1819_Feature(t *testing.T) {
	answer, links := newAdjustWorld(t).reports(map[string]any{"kind": "feature", "summary": "A calendar view on greenhouse, mail me@example.org"})
	require.Len(t, links, 2)
	q := links[0].Query()
	require.Equal(t, "feature_request.yml", q.Get("template"))
	require.Contains(t, q.Get("problem"), "A calendar view on")
	require.Contains(t, q.Get("problem"), "Vornik 2027.1.1 (enterprise (EE))")
	require.NotContains(t, answer, "greenhouse")
	require.NotContains(t, answer, "me@example.org")
	require.NotContains(t, answer, "support-report", "a wish needs no logs")
}

func TestChatReport1819_Fix(t *testing.T) {
	_, links := newAdjustWorld(t).reports(map[string]any{"kind": "fix"})
	require.Len(t, links, 2)
	require.Equal(t, "/EaseIT-cz/vornik/blob/main/docs/public/contributing.md", links[0].Path)
	require.Equal(t, "/EaseIT-cz/vornik/compare", links[1].Path)
}

// The container is built as service.Run builds it. On 2026-11-26 the report was
// wired with the version the container had then: none.
func TestChatReport1819_TheRunningVersion(t *testing.T) {
	model := &toolModel{tool: "report_problem", args: map[string]any{"summary": "answers stopped after the upgrade"}}
	cfg := newContainerForOrderTest(t)
	cfg.Chat = config.ChatConfig{Enabled: true, Provider: "http", Endpoint: model.url(t), APIKey: "k", Model: "m"}
	c, err := newUnitTestContainer(t, cfg, isolatedConfigPath(t),
		WithEdition("enterprise"), WithBuild("2027.1.1-release", "2027-01-06T10:00:00Z"))
	require.NoError(t, err)
	// The second pass of NewContainerWithObservability wires the report.
	c.Observability, err = observability.New(observability.Config{}, c.Logger)
	require.NoError(t, err)
	c.wireComponentMetrics()

	c.Dispatcher.Process(t.Context(), dispatcher.Request{OperatorID: "webchat:1", OriginatingChannel: "web-chat",
		Messages: []chat.Message{{Role: "user", Content: "report this"}}})
	require.Len(t, model.answers, 1)
	require.Contains(t, model.answers[0], "- **version:** 2027.1.1-release\n")
	require.Contains(t, model.answers[0], "- **build:** 2027-01-06T10:00:00Z\n")
	require.Contains(t, model.answers[0], "version=2027.1.1-release")
}
