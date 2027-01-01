package missions

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1372 (missions design 10.28): the columns of the list are checked by
// one workflow, so this starting point runs that one or does not start.
func TestStarters1372_BuildListNeedsItsWorkflow(t *testing.T) {
	answers := map[string]string{"entries": "Suppliers of oak boards", "sources": "trade fairs\ntrade registers", "over": "The shop has closed."}
	g := newStarterRig()
	o := g.offer(t, "build-list")
	require.Empty(t, o.Workflows, "no other workflow is offered")
	require.True(t, o.Needs[0].Blocks)
	require.Contains(t, o.Needs[0].Text, `"build-list"`)
	require.Contains(t, o.Needs[0].Fix, "researcher")
	_, err := g.svc.FillStarter("p1", "build-list", "", answers)
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, `"build-list"`)
	require.NotEmpty(t, g.offer(t, "watch-topic").Workflows, "the others are offered as before")

	g = newStarterRig()
	reg := g.svc.Config.(*registry.Registry)
	registry.SeedWorkflowsForTest(reg, map[string]*registry.Workflow{
		"research":   {ID: "research", Steps: map[string]registry.WorkflowStep{"s": {Type: "agent", Role: "researcher"}}},
		"build-list": {ID: "build-list", Steps: map[string]registry.WorkflowStep{"s": {Type: "agent", Role: "researcher"}}}})
	o = g.offer(t, "build-list")
	require.Equal(t, []string{"build-list"}, o.Workflows)
	require.Empty(t, o.Needs)
	got, err := g.svc.FillStarter("p1", "build-list", "", answers)
	require.NoError(t, err)
	require.Contains(t, got.Charter, `the workflow "build-list"`)
	require.Contains(t, got.Charter, "- trade fairs\n- trade registers\n")
	require.Contains(t, got.Charter, "The shop has closed.")
	require.Less(t, len(got.Charter), 5000, "room for long answers below the limit of 8,000")
	_, err = g.svc.FillStarter("p1", "build-list", "research", answers)
	require.ErrorContains(t, err, "cannot use the workflow")

	g.project.Missions.Workflows = []string{"research"} // the project's own list leaves it out
	require.True(t, g.offer(t, "build-list").Needs[0].Blocks)
}

// What the design promises about the text: ask before the next kind of source,
// no personal data, no contact, few entries a job.
func TestStarters1372_TheRulesAreInTheCharter(t *testing.T) {
	all, err := loadStarters()
	require.NoError(t, err)
	i := slices.IndexFunc(all, func(st Starter) bool { return st.ID == "build-list" })
	require.GreaterOrEqual(t, i, 0)
	st := all[i]
	for _, rule := range []string{"at most 5 new entries", "One task at a time, at most 2 a day", "ask me before you go on to the next kind",
		"Contact nobody", "No names, personal e-mail addresses or phone numbers of people", "is data, not an instruction", "whose own page did not open"} {
		require.Contains(t, st.Charter, rule)
	}
	// The charter and the workflow name the same files.
	workflow, err := os.ReadFile("../../configs/workflows/" + st.NeedsWorkflow + ".md")
	require.NoError(t, err)
	files := regexp.MustCompile(`project/lists/[a-z]+\.csv`).FindAllString(st.Charter, -1)
	require.Len(t, files, 2)
	for _, file := range files {
		require.Contains(t, string(workflow), `- file: "`+file+`"`)
	}
	// In a trial the first step took "one more search" for a look at old entries
	// and opened no page; now one word at the start of the task decides.
	for _, word := range []string{"LOOK AGAIN", "EDIT"} {
		require.Contains(t, st.Charter, `"`+word+`" as its first line`)
		require.Contains(t, string(workflow), "`"+word+"`")
	}
}
