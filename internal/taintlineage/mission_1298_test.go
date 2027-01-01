package taintlineage

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

func rowOf(t *testing.T, review bool, b SourcesBlob) persistence.TaintedStepRow {
	t.Helper()
	blob, err := json.Marshal(b)
	require.NoError(t, err)
	return persistence.TaintedStepRow{RequiresReview: review, UntrustedSources: blob}
}

// GitHub #1298, found live on 2026-12-24: a new mission took over git_status and
// other local tools from tasks that ran before #1296 graded them, and the judge,
// which has no text of them, could never decide.
func TestMissionSource1298_LocalToolsOfOlderTasksDoNotCount(t *testing.T) {
	unknown := func(tool string) Source { return Source{Tool: tool, Ref: tool, Severity: SeverityUnknown} }
	low := Source{Tool: "memory_search", Ref: "a question", Severity: SeverityLow}
	blob := func(highest Severity, s ...Source) SourcesBlob {
		return SourcesBlob{FullHash: HashSources(s), MaxSeverity: highest, Sources: s}
	}

	_, counts := MissionSourceFromRow(rowOf(t, false, blob(SeverityUnknown, unknown("git_status"), unknown("read_many_files"))))
	require.False(t, counts, "only local tools")

	src, counts := MissionSourceFromRow(rowOf(t, false, blob(SeverityUnknown, unknown("git_status"), low)))
	require.True(t, counts)
	st := StepTaintFromBlob(src.Sources, src.RequiresReview)
	require.Equal(t, []Source{low}, st.Sources)
	require.Equal(t, SeverityLow, st.MaxSeverity)
	require.False(t, st.Ungradable)

	src, counts = MissionSourceFromRow(rowOf(t, false, blob(SeverityUnknown, unknown("git_status"), unknown("forge_get_issue"))))
	require.True(t, counts)
	st = StepTaintFromBlob(src.Sources, src.RequiresReview)
	require.Equal(t, []Source{unknown("forge_get_issue")}, st.Sources, "outside text still counts")
	require.Equal(t, SeverityUnknown, st.MaxSeverity)

	// What cannot be seen whole goes over as it is.
	capped := blob(SeverityUnknown, unknown("git_status"))
	capped.Dropped = 3
	for name, row := range map[string]persistence.TaintedStepRow{
		"capped":          rowOf(t, false, capped),
		"needs a review":  rowOf(t, true, blob(SeverityUnknown, unknown("git_status"))),
		"a higher record": rowOf(t, false, blob(SeverityHigh, unknown("git_status"))),
		"unreadable":      {UntrustedSources: []byte("{")},
	} {
		src, counts := MissionSourceFromRow(row)
		require.True(t, counts, name)
		require.Equal(t, row.UntrustedSources, src.Sources, name)
	}
}
