package registry

import (
	"strings"
	"testing"
)

// GitHub #1180: customer_lines_enabled needs a cap, and the cap is bounded
// like every grooming cap.
func TestCustomerLinesConfig_1180(t *testing.T) {
	for name, tc := range map[string]struct {
		p    ProjectForgeIssues
		want string
	}{
		"on without a cap": {ProjectForgeIssues{CustomerLinesEnabled: true}, "max_customer_lines_per_run"},
		"cap over 500":     {ProjectForgeIssues{CustomerLinesEnabled: true, MaxCustomerLinesPerRun: 501}, "max_customer_lines_per_run"},
		"on with a cap":    {ProjectForgeIssues{CustomerLinesEnabled: true, MaxCustomerLinesPerRun: 40}, ""},
		"off":              {ProjectForgeIssues{}, ""},
	} {
		err := tc.p.Validate()
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err %v, want %q", name, err, tc.want)
		}
	}
	if !(ProjectForgeIssues{WritesWithoutApproval: true, CustomerLinesEnabled: true}).WritesEffective() {
		t.Error("customer lines are an unapproved write, so they make writes effective")
	}
}
