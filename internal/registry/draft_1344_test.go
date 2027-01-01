package registry

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1344; missions design 10.24: only the daemon's own step proves a draft.
func TestDraftOf(t *testing.T) {
	const publish = `{"steps":{"fix":{"type":"agent"},"publish":{"type":"system","handler":"forge.open_change_request"}}}`
	result := func(step, state string) string {
		return `{"stepResults":{"` + step + `":{"cr_url":"https://h/o/r/pull/41","branch":"b","sha":"abc","state":"` + state + `"}}}`
	}
	draft := Draft{URL: "https://h/o/r/pull/41", Branch: "b", SHA: "abc"}
	added := draft
	added.Updated = true
	for name, tc := range map[string]struct {
		state string
		want  Draft
		could bool
	}{
		"opened":               {result("publish", "opened"), draft, false},
		"a round":              {result("publish", "updated"), added, false},
		"nothing changed":      {result("publish", "no_change"), Draft{}, true},
		"an agent's own claim": {result("fix", "opened"), Draft{}, true},
		"held":                 {`{}`, Draft{}, true},
	} {
		run := &persistence.Execution{WorkflowSnapshot: []byte(publish), StateSnapshot: []byte(tc.state)}
		got, could := DraftOf(run)
		require.Equal(t, tc.want, got, name)
		require.Equal(t, tc.could, could, name)
		address, _ := OpenedDraft(run)
		require.Equal(t, tc.want.URL, address, name)
	}
	unsafe := &persistence.Execution{WorkflowSnapshot: []byte(publish), StateSnapshot: []byte(strings.Replace(result("publish", "opened"), "https:", "javascript:", 1))}
	address, could := OpenedDraft(unsafe)
	require.Empty(t, address)
	require.False(t, could)
}

func TestMaxDraftRounds(t *testing.T) {
	require.Equal(t, 3, ProjectMissions{}.DraftRounds())
	require.Equal(t, 5, ProjectMissions{MaxDraftRounds: 5}.DraftRounds())
	for n, ok := range map[int]bool{-1: false, 0: true, 10: true, 11: false} {
		p := &Project{ID: "p", SwarmID: "s", DefaultWorkflowID: "w", Missions: ProjectMissions{MaxDraftRounds: n}}
		err := p.Validate("p.yaml")
		if ok {
			require.NoError(t, err, n)
		} else {
			require.ErrorContains(t, err, "max_draft_rounds", n)
		}
	}
}
