package hostdoctor

import (
	"context"
	"strconv"
	"testing"
)

// GitHub #1218 (onboarding hardening design D8): every keep-id form is
// judged through agentuser.ParseKeepID. The mapped uid is uid= when given,
// else the daemon's; an empty run_as_user now works under every form, since
// the runtime synthesises the mapped pair.
func TestAgentImageUID1218_EveryKeepIDForm(t *testing.T) {
	daemon := strconv.Itoa(d5UID)
	cases := []struct {
		userns, runAs string
		wantErr       bool
		mentions      []string
	}{
		{"keep-id:uid=1000", "1001:1001", true, []string{"uid 1000", "set it to 1000", "leave runtime.run_as_user empty"}},
		{"keep-id:uid=1000", "1000:1000", false, nil},
		{"keep-id:uid=1000,gid=1000", "1001:1001", true, []string{"uid 1000"}},
		{"keep-id:gid=1000", "1000:1000", true, []string{"uid " + daemon}},
		{"keep-id:gid=1000", daemon + ":1000", false, nil},
	}
	for _, c := range cases {
		h := d5Checker(t, &d5Calls{})
		h.usernsMode = c.userns
		h.runAsUser = c.runAs
		got := h.checkAgentImageUID(context.Background())
		if !c.wantErr {
			if got.Status == "ERROR" {
				t.Errorf("%s with %s: %s %q, want no ERROR", c.userns, c.runAs, got.Status, got.Message)
			}
			continue
		}
		wantStatus(t, got, "ERROR", c.mentions...)
	}
}
