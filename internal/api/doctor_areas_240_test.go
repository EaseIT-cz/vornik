package api

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #240: /health in Telegram names the part of the installation, never
// the check. A new check needs a line in doctorAreas, and a removed one leaves
// it.
func TestDoctorArea240_EveryCheckHasOne(t *testing.T) {
	ran := map[string]bool{}
	for _, c := range NewDoctorHandlers(closedDB(t)).Report(t.Context()).Checks {
		ran[c.Name] = true
		require.NotEqual(t, "Other", DoctorArea(c.Name), "add the check %q to doctorAreas", c.Name)
	}
	require.Greater(t, len(ran), 90)
	seen := map[string]bool{}
	for area, checks := range doctorAreas {
		for _, c := range checks {
			require.True(t, ran[c], "%s lists %q, which no report runs", area, c)
			require.False(t, seen[c], "%q is in two areas", c)
			seen[c] = true
		}
	}
	require.Equal(t, "Other", DoctorArea("doctor_gauge"))
}
