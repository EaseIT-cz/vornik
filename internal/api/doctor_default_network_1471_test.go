package api

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #1471: runtime.default_network: host gives every role that names no
// network the host's own, past the guard a role's network: host has, and
// nothing said so. GitHub #1755: without the key they get the open internet,
// and nothing said so either. Found at: review, observed at production (the
// doctor).
func TestDoctorReportsADefaultHostNetwork_1471(t *testing.T) {
	report := func(listen, defaultNetwork string) map[string][]DoctorCheck {
		cfg := &config.Config{}
		cfg.Server.Address = listen
		cfg.Runtime.DefaultNetwork = defaultNetwork
		h := NewDoctorHandlers(closedDB(t))
		h.SetServerConfig(cfg)
		return map[string][]DoctorCheck{"full": h.Report(t.Context()).Checks, "read-only": h.RunReportReadOnly(t.Context()).Checks}
	}
	for value, want := range map[string]string{
		"host": "WARNING", "\thost\t": "WARNING",
		"": "WARNING", " ": "WARNING", // #1755: open internet, and nobody chose it
		"egress": "OK", "daemon-only": "OK", "none": "OK",
		"Host": "OK", // not a mode: the runtime falls back to daemon-only
	} {
		for name, checks := range report("0.0.0.0:8080", value) {
			found := false
			for _, c := range checks {
				if c.Name != "agent_daemon_reach" {
					continue
				}
				found = true
				if c.Status != want {
					t.Errorf("%s report, %q: %s %q, want %s", name, value, c.Status, c.Message, want)
				}
				parts := []string{"runtime.default_network", "127.0.0.1", `"egress"`, `"daemon-only"`}
				if strings.TrimSpace(value) == "" {
					parts = []string{"runtime.default_network is absent or empty", "internet", "default_network: daemon-only", "default_network: egress", "server.unix_socket"}
				}
				for _, part := range parts {
					if want == "WARNING" && !strings.Contains(c.Message, part) {
						t.Errorf("the warning does not name %s: %q", part, c.Message)
					}
				}
			}
			if !found {
				t.Errorf("%s report: no agent_daemon_reach", name)
			}
		}
	}
	// An error about reaching the daemon stays an error, and says both.
	got := withDefaultNetworkWarning(DoctorCheck{Status: "ERROR", Message: "first"}, "host")
	if got.Status != "ERROR" || !strings.HasPrefix(got.Message, "first") || !strings.Contains(got.Message, "runtime.default_network") {
		t.Errorf("an error beside the warning: %+v", got)
	}
}
