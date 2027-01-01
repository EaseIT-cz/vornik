package api

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1273: the periodic gauge ran 69 of 100 checks and nothing said which
// were missing. The gauge now runs the full report; the support report stays
// shorter and names every check it leaves out.
func TestSupportReport1273_NamesWhatItLeavesOut(t *testing.T) {
	h := NewDoctorHandlers(closedDB(t))
	names := func(r DoctorReport) []string {
		var out []string
		for _, c := range r.Checks {
			out = append(out, c.Name)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	full, short := names(h.fullReport(t.Context(), false)), names(h.RunReportReadOnly(t.Context()))
	require.Greater(t, len(full), 90, "the full report is not the full report")

	var omitted []string
	for _, n := range full {
		if !slices.Contains(short, n) {
			omitted = append(omitted, n)
		}
	}
	require.Equal(t, omitted, supportReportOmits,
		"a check must be in RunReportReadOnly or named in supportReportOmits, sorted")
	require.Contains(t, short, "support_report_scope")
}
