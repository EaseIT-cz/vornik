package webchat

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1416, #1445: the cookie is the browser's to set, so no value of it may
// make the key of one view, person or project equal another's.
func TestHistoryKey_NoCookieNamesAnother(t *testing.T) {
	type who struct {
		operator        bool
		person, project string
	}
	var all []who
	for _, operator := range []bool{false, true} {
		for _, person := range []string{"", "a", "b"} {
			for _, project := range []string{"", "alpha", "beta", "al:pha", "al#pha", "a/b"} {
				all = append(all, who{operator, person, project})
			}
		}
	}
	key := func(w who, cookie string) string { return HistoryKey(w.operator, w.person, w.project, cookie) }
	for _, victim := range all {
		own := key(victim, "c")
		require.Equal(t, victim.project, HistoryProject(own))
		// What the project wipe matches in SQL (persistence.ProjectDataTablesPartial).
		who, _, _ := strings.Cut(own, ":")
		require.Equal(t, victim.project != "", strings.Contains(who, "#"), own)
		require.Equal(t, victim.operator, OperatorHistory(own), own)
		for _, other := range all {
			if other == victim {
				continue
			}
			for i := range own {
				require.NotEqual(t, own, key(other, own[i:]), "%+v reaches %+v", other, victim)
			}
		}
	}
	require.Equal(t, "member@a#alpha:c", key(who{false, "a", "alpha"}, "c"))
	require.Equal(t, "operator:c", key(who{operator: true}, "c"), "a chat from before the project joined the key")
	require.Empty(t, HistoryProject("member:c#beta"), "the cookie names no project")
}
