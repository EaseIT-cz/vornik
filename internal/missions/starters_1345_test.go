package missions

// GitHub #1345 (design 10.22): the ready-made starting points.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/registry"
)

type starterRig struct {
	svc     *Service
	project *registry.Project
	tools   []string
	reaches bool
}

func newStarterRig() *starterRig {
	g := &starterRig{tools: []string{"mcp__scraper__web_fetch", "mcp__mail__send"}, reaches: true,
		project: &registry.Project{ID: "p1", SwarmID: "team", DefaultWorkflowID: "write"}}
	step := func(role string) map[string]registry.WorkflowStep {
		return map[string]registry.WorkflowStep{"s": {Type: "agent", Role: role}}
	}
	reg := registry.New()
	registry.SeedSwarmsForTest(reg, map[string]*registry.Swarm{"team": {ID: "team", Roles: []registry.SwarmRole{
		{Name: "researcher", Permissions: registry.SwarmRolePermissions{AllowedTools: []string{"file_read", "file_write", "mcp__scraper__web_fetch"}}},
		{Name: "writer", Permissions: registry.SwarmRolePermissions{AllowedTools: []string{"file_read"}}}}}})
	registry.SeedWorkflowsForTest(reg, map[string]*registry.Workflow{
		"write": {ID: "write", Steps: step("writer")}, "research": {ID: "research", Steps: step("researcher")},
		"build": {ID: "build", Steps: step("coder")}})
	g.svc = New(Deps{Config: reg, Scrub: func(s string) string { return strings.ReplaceAll(s, "sk-secret", "***") }, Log: zerolog.Nop(),
		Project: func(id string) *registry.Project {
			if id == g.project.ID {
				return g.project
			}
			return nil
		},
		Tools: func(string) []string { return g.tools }, Reaches: func(string) bool { return g.reaches }})
	return g
}

func (g *starterRig) offer(t *testing.T, id string) StarterOffer {
	t.Helper()
	list, err := g.svc.Starters("p1")
	require.NoError(t, err)
	for _, o := range list.Starters {
		if o.ID == id {
			o.Needs = append(o.Needs, list.Needs...)
			return o
		}
	}
	t.Fatalf("no starting point %s", id)
	return StarterOffer{}
}

// Every shipped starting point is whole: 2 or 3 questions, each used in the
// charter and no blank without one, and no more tokens than the default.
func TestStarters1345_TheShippedOnesAreWhole(t *testing.T) {
	list, err := newStarterRig().svc.Starters("p1")
	require.NoError(t, err)
	all := list.Starters
	var names []string
	blank := regexp.MustCompile(`\{([a-z]+)\}`)
	ids := map[string]bool{}
	for _, st := range all {
		require.False(t, ids[st.ID], st.ID)
		ids[st.ID] = true
		names = append(names, st.ID)
		for _, text := range []string{st.Name, st.Purpose, st.Does, st.Asks} {
			require.NotEmpty(t, text, st.ID)
		}
		require.Positive(t, st.DailyTokens, st.ID)
		require.LessOrEqual(t, st.DailyTokens, int64(DefaultDailyTokens), st.ID)
		for _, u := range st.Uses {
			require.Contains(t, []string{usesWeb, usesFiles}, u, st.ID)
		}
		require.GreaterOrEqual(t, len(st.Questions), 2, st.ID)
		require.LessOrEqual(t, len(st.Questions), 3, st.ID)
		asked := map[string]bool{"workflow": true}
		for _, q := range st.Questions {
			require.NotEmpty(t, q.Ask, st.ID)
			require.NotEmpty(t, q.Example+q.Default, st.ID+" "+q.ID)
			require.Contains(t, st.Charter, "{"+q.ID+"}", st.ID)
			asked[q.ID] = true
		}
		for _, m := range blank.FindAllStringSubmatch(st.Charter, -1) {
			require.True(t, asked[m[1]], "%s has the blank %s and no question for it", st.ID, m[0])
		}
	}
	require.Equal(t, []string{"watch-topic", "compare-options", "keep-page", "follow-goal", "build-list", "match-goals"}, names)
}

func TestStarters1345_AnswersMakeACharter(t *testing.T) {
	g := newStarterRig()
	got, err := g.svc.FillStarter("p1", "watch-topic", "", map[string]string{
		"topic": " The {sources} of\nthe river ", "sources": "https://a.example\n\n  https://b.example "})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(got.Charter, "Watch: The {sources} of the river\n"), "an answer is not filled in again: %s", got.Charter)
	require.Contains(t, got.Charter, "- https://a.example\n- https://b.example\n")
	require.Contains(t, got.Charter, "once a day at 06:00 UTC", "an empty answer takes the default")
	require.Contains(t, got.Charter, `the workflow "research"`)
	require.NotContains(t, got.Charter, "{workflow}")

	for name, tc := range map[string]struct {
		project, id, workflow string
		answers               map[string]string
		says                  string
	}{
		"open question":     {"p1", "watch-topic", "", map[string]string{"topic": "x"}, "sources"},
		"unknown question":  {"p1", "watch-topic", "", map[string]string{"topic": "x", "sources": "y", "topc": "z"}, `"topc"`},
		"unknown starter":   {"p1", "nope", "", nil, "watch-topic"},
		"unknown project":   {"p2", "watch-topic", "", nil, `"p2"`},
		"foreign workflow":  {"p1", "watch-topic", "build", map[string]string{"topic": "x", "sources": "y"}, "research"},
		"secret in answers": {"p1", "watch-topic", "", map[string]string{"topic": "sk-secret", "sources": "y"}, "secret"},
	} {
		_, err := g.svc.FillStarter(tc.project, tc.id, tc.workflow, tc.answers)
		require.ErrorIs(t, err, ErrInvalid, name)
		require.ErrorContains(t, err, tc.says, name)
	}
}

// What the project lacks is said before the start, with a way to fix it.
func TestStarters1345_NeedsOfAProject(t *testing.T) {
	g := newStarterRig()
	o := g.offer(t, "watch-topic")
	require.Empty(t, o.Needs)
	require.Equal(t, []string{"research", "write"}, o.Workflows, "the swarm has no coder")

	says := func(id, text string, blocks bool) {
		t.Helper()
		for _, n := range g.offer(t, id).Needs {
			require.NotEmpty(t, n.Fix)
			if strings.Contains(n.Text, text) {
				require.Equal(t, blocks, n.Blocks)
				return
			}
		}
		t.Fatalf("%s does not say %q: %+v", id, text, g.offer(t, id).Needs)
	}

	g.tools = []string{"mcp__other__web_fetch"} // connected, but no role may use it
	says("watch-topic", "web pages", false)
	require.Empty(t, g.offer(t, "follow-goal").Needs, "it needs no web tool")
	g.tools = []string{"mcp__scraper__web_fetch"}

	g.project.Permissions.AllowedTools = []string{"file_read"} // the project's list takes it away
	says("watch-topic", "web pages", false)
	g.project.Permissions.AllowedTools = nil

	g.project.Permissions.AllowedTools = []string{"mcp__scraper__web_fetch"} // reads, but cannot save
	says("keep-page", "write files", false)
	require.Empty(t, g.offer(t, "watch-topic").Needs, "it writes no file")
	g.project.Permissions.AllowedTools = nil

	g.reaches = false
	says("follow-goal", "Needs you", false)
	g.reaches = true

	g.project.Autonomy.RequireApproval = true
	says("compare-options", "approval", false)
	g.project.Autonomy.RequireApproval = false

	g.project.Missions.Workflows = []string{"write"}
	require.Equal(t, []string{"write"}, g.offer(t, "keep-page").Workflows)
	says("keep-page", "web pages", false)

	g.project.Missions.Workflows = []string{"build"}
	says("keep-page", "no workflow", true)
	_, err := g.svc.FillStarter("p1", "follow-goal", "", map[string]string{"goal": "x", "start": "y"})
	require.ErrorContains(t, err, "no workflow")
}

// GitHub #1361: qwen4 asked "Shall we stop here?" with the answer "Stop", read
// "Stop", wrote "Ending the mission", and the mission stayed ACTIVE: only the
// operator can end one. So no text makes it offer that; both rules name the way.
func TestStarters1361_AMissionSaysHowItIsEnded(t *testing.T) {
	require.Contains(t, systemPrompt("Water the garden.", false, false), endHint)
	list, err := newStarterRig().svc.Starters("p1")
	require.NoError(t, err)
	for _, st := range list.Starters {
		for _, text := range []string{st.Asks, st.Charter, systemPrompt(st.Charter, false, false)} {
			require.NotContains(t, text, "whether to stop", st.ID)
			require.NotContains(t, text, "whether it may stop", st.ID)
		}
	}
}

// GitHub #1361: a list shows the start of a charter as the mission's title, and
// every watching mission was "Watch this for me and report only w...". So the
// person's own words come within the first 12 characters.
func TestStarters1361_TheTitleIsThePersonsWords(t *testing.T) {
	list, err := newStarterRig().svc.Starters("p1")
	require.NoError(t, err)
	for _, st := range list.Starters {
		at := strings.Index(st.Charter, "{"+st.Questions[0].ID+"}")
		require.True(t, at >= 0 && at <= 12, "%s begins with %q", st.ID, strings.SplitN(st.Charter, "\n", 2)[0])
	}
}

// GitHub #1361: with one of its two sources answering 404, a job removed that
// source's facts from the page, and the report did not mention it.
func TestStarters1361_AnUnreadSourceTakesNothingOffThePage(t *testing.T) {
	list, err := loadStarters()
	require.NoError(t, err)
	for _, s := range list {
		if s.ID == "keep-page" {
			require.Contains(t, s.Charter, "When a source cannot be read, what the page has from it stays")
			return
		}
	}
	t.Fatal("no starter keep-page")
}
