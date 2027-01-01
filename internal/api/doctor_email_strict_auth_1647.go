package api

import (
	"fmt"
	"strings"
)

// SetEmailStrictAuthUntrusted gives checkEmailStrictAuth the projects
// whose strict inbound-auth check has no trusted_auth_servers. Asked
// at each run.
func (h *DoctorHandlers) SetEmailStrictAuthUntrusted(f func() []string) {
	if h != nil {
		h.emailStrictAuthUntrusted = f
	}
}

// checkEmailStrictAuth names projects whose strict auth_policy trusts
// every Authentication-Results header (GitHub #1647). The setting
// still runs; this is a warning, not an error.
func (h *DoctorHandlers) checkEmailStrictAuth() DoctorCheck {
	if h.emailStrictAuthUntrusted == nil {
		return DoctorCheck{Name: "email_strict_auth_trusted_servers", Status: "SKIPPED", Message: "no check for strict e-mail auth without trusted_auth_servers"}
	}
	ids := h.emailStrictAuthUntrusted()
	if len(ids) == 0 {
		return DoctorCheck{Name: "email_strict_auth_trusted_servers", Status: "OK", Message: "every project using strict e-mail auth lists trusted_auth_servers"}
	}
	return DoctorCheck{Name: "email_strict_auth_trusted_servers", Status: "WARNING",
		Message: fmt.Sprintf("%d project(s) use email auth_policy strict without trusted_auth_servers (%s): every Authentication-Results header counts, including one the sender added, so a forged dkim=pass satisfies strict. Set trusted_auth_servers to your terminating relay", len(ids), strings.Join(ids, ", "))}
}
