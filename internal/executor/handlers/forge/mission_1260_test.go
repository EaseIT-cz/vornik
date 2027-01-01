package forge

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1260; missions design 10.15. The whole path is tested on the daemon's
// loops in internal/missions/issue_1260_test.go.

type missionSource struct{ asked int }

func (m *missionSource) MissionWork(context.Context, *persistence.Task, string) (string, string, string, error) {
	m.asked++
	return "/d", "s", "forge.example/o/r", nil
}
func (m *missionSource) ChangeRequestRepo(_, _, _ string) string { return "o/r" }

// A daemon without the gate, or without the source, publishes nothing for a
// mission, and a task with a job of its own making is refused for good.
func TestMissionJob_RefusedBeforeAnythingHappens(t *testing.T) {
	mission := "msn_1"
	own := taskWithJob(forgeapi.ForgeJob{Kind: forgeapi.KindMission, Repo: "o/r", Number: 7, DefaultBranch: "main"})
	own.MissionID = &mission
	forged := taskWithJob(forgeapi.ForgeJob{Repo: "o/r", Number: 7})
	forged.MissionID = &mission
	for name, tc := range map[string]struct {
		task *persistence.Task
		gate TaintGate
		src  MissionPublisher
		want string
	}{
		"no gate":     {own, nil, &missionSource{}, "untrusted-content gate is missing"},
		"no source":   {own, passes{}, nil, "the source or"},
		"another job": {forged, passes{}, &missionSource{}, "only the job it was created with"},
	} {
		prov := &fakeProvider{openURL: "https://forge/o/r/pull/1"}
		h := NewOpenChangeRequestHandler(fakeResolver{p: prov}, fakeSource{dir: "/d", sha: "s"}, nil, tc.gate, realDiscloser())
		if tc.src != nil {
			h.WithMissions(tc.src)
		}
		_, err := h.Execute(context.Background(), executor.SystemStepInput{Task: tc.task})
		require.ErrorContains(t, err, tc.want, name)
		require.Empty(t, prov.pushedBranch, name)
	}
}

type passes struct{}

func (passes) ReviewForgeWrite(context.Context, executor.ForgeWrite) (*executor.TaintReviewSignal, error) {
	return nil, nil
}

func TestMissionBody_QuotesAndCutsByCharacter(t *testing.T) {
	b := missionBody(forgeapi.ForgeJob{Number: 7, Body: strings.Repeat("ř", 700)})
	require.Contains(t, b, "```text\n"+strings.Repeat("ř", 600)+"…\n```")
	require.NotContains(t, b, "Closes")
	require.NotContains(t, missionBody(forgeapi.ForgeJob{Number: 7}), "```")
	require.Equal(t, "mission/issue-7-short", missionBranch(forgeapi.ForgeJob{Number: 7}, "short"))
}
