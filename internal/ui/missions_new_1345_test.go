package ui

// GitHub #1345 (missions design 10.22): a mission is started in the console
// from a ready-made starting point, over the router and the real service.

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

func newStartRig(t *testing.T) *missionRig {
	t.Helper()
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "team", DefaultWorkflowID: "research"}, "p2": {ID: "p2"}})
	registry.SeedSwarmsForTest(reg, map[string]*registry.Swarm{"team": {ID: "team", Roles: []registry.SwarmRole{{Name: "researcher"}}}})
	registry.SeedWorkflowsForTest(reg, map[string]*registry.Workflow{"research": {ID: "research",
		Steps: map[string]registry.WorkflowStep{"s": {Type: "agent", Role: "researcher"}}}})
	g := newMissionRig(t, WithProjectRegistry(reg))
	g.svc.Config, g.svc.Project = reg, reg.GetProject
	return g
}

func TestMissionNew1345_FromAQuestionToAMission(t *testing.T) {
	g := newStartRig(t)

	list := g.do(http.MethodGet, "/missions/new?project=p1", nil, nil, "same-origin")
	require.Equal(t, http.StatusOK, list.Code)
	for _, want := range []string{"Watch a topic", "Prepare a decision", "Follow a goal", "Write your own", "from=watch-topic"} {
		require.Contains(t, list.Body.String(), want)
	}

	require.Contains(t, list.Body.String(), "Cannot start</span> This one needs the workflow &#34;build-list&#34;", "GitHub #1372: said in the list already")

	ask := g.get("/missions/new?project=p1&from=watch-topic")
	require.Contains(t, ask, "answer_topic")
	require.Contains(t, ask, "web reader", "what the project lacks is said before the start")
	require.Contains(t, ask, "mcp.servers", "with the way to fix it")

	form := url.Values{"project": {"p1"}, "from": {"watch-topic"}, "do": {"fill"}, "answer_topic": {"The river <b>level</b>"}}
	refused := g.do(http.MethodPost, "/missions/new", nil, form, "same-origin")
	require.Equal(t, http.StatusBadRequest, refused.Code)
	require.Contains(t, refused.Body.String(), "still to answer: sources")
	require.Contains(t, refused.Body.String(), "The river &lt;b&gt;level&lt;/b&gt;", "what was typed stays, as text")

	form.Set("answer_sources", "https://a.example\r\nhttps://b.example")
	filled := g.do(http.MethodPost, "/missions/new", nil, form, "same-origin")
	require.Equal(t, http.StatusOK, filled.Code)
	require.Contains(t, filled.Body.String(), "- https://a.example\n- https://b.example")
	require.Empty(t, g.all(t), "nothing starts before the person has read the charter")

	start := url.Values{"project": {"p1"}, "from": {"watch-topic"}, "do": {"start"}, "charter": {"My own words."}, "daily_tokens_m": {"0.5"}}
	done := g.do(http.MethodPost, "/missions/new", nil, start, "same-origin")
	require.Equal(t, http.StatusSeeOther, done.Code)
	all := g.all(t)
	require.Len(t, all, 1)
	require.Equal(t, "My own words.", all[0].Charter, "the edited text starts, not the template")
	require.EqualValues(t, 500_000, all[0].DailyTokenLimit)
	require.True(t, strings.HasPrefix(all[0].CreatedBy, "console:"), all[0].CreatedBy)
	require.Equal(t, "/ui/missions/p1/"+all[0].ID+"?done=started", done.Header().Get("Location"))

	start.Set("model", "nope")
	bad := g.do(http.MethodPost, "/missions/new", nil, start, "same-origin")
	require.Equal(t, http.StatusBadRequest, bad.Code)
	require.Contains(t, bad.Body.String(), "My own words.", "a refused start keeps the text")
}

// The start is the operator's, as every mission route: who gets nothing from
// the list gets nothing here, and a cross-site form starts nothing.
func TestMissionNew1345_OnlyTheOperator(t *testing.T) {
	g := newStartRig(t)
	nobody := keysSessionBackend{role: auth.RoleUser, uid: "u-member", projects: []string{"p1"}}
	start := url.Values{"project": {"p1"}, "do": {"start"}, "from": {"own"}, "charter": {"x"}, "daily_tokens_m": {"1"}}
	require.NotEqual(t, http.StatusOK, g.do(http.MethodGet, "/missions/new", &nobody, nil, "same-origin").Code)
	require.NotEqual(t, http.StatusSeeOther, g.do(http.MethodPost, "/missions/new", &nobody, start, "same-origin").Code)
	require.NotEqual(t, http.StatusSeeOther, g.do(http.MethodPost, "/missions/new", nil, start, "cross-site").Code)
	require.Empty(t, g.all(t))
}

func (g *missionRig) all(t *testing.T) []*persistence.Mission {
	t.Helper()
	all, err := g.repo.ListAll(t.Context())
	require.NoError(t, err)
	return all
}
