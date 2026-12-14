package architecture

import (
	"regexp"
	"testing"
)

// GitHub #1099 (design 18, "Amendment 2026-12-13 (#1099) — marketplace
// mode"): marketplace hosting is self hosting plus the operations listener.
// Every Managed() call keeps its managed-only meaning, so a new or removed
// Managed() site, a Marketplace() read outside the config package, or an
// OperationsListener() call beyond the listener's creation and the credential
// command fails here until it is reviewed and listed. Counted per file, like
// the managed listener censuses; a method's own declaration is excluded.
var hostingModeSites = map[string]int{
	// Managed(): 27 calls on 2026-12-13, each managed-only.
	"Managed internal/api/credentials_rotate_582.go":      1,
	"Managed internal/api/owner_export_581.go":            2,
	"Managed internal/api/setup_managed_582.go":           1,
	"Managed internal/config/agent_endpoints.go":          2,
	"Managed internal/config/config.go":                   1, // inside OperationsListener
	"Managed internal/config/hosting.go":                  2, // AgentHardening, validateAgentHardening
	"Managed internal/service/agentadmin_models.go":       1,
	"Managed internal/service/agent_hardening.go":         1,
	"Managed internal/service/container_doctor_gauge.go":  1,
	"Managed internal/service/container.go":               2,
	"Managed internal/service/container_http.go":          3,
	"Managed internal/service/container_managed.go":       2, // the listener gate, the session rule
	"Managed internal/service/container_mcp_oauth.go":     2,
	"Managed internal/service/container_observability.go": 1,
	"Managed internal/service/container_owner_export.go":  1,
	"Managed internal/service/container_scheduler.go":     2,
	"Managed internal/service/container_subsystems.go":    2,
	// Marketplace(): only inside OperationsListener.
	"Marketplace internal/config/config.go": 1,
	// OperationsListener(): the listener's creation and the credential command.
	"OperationsListener internal/service/container_managed.go":         1,
	"OperationsListener internal/cli/daemon_operations_credentials.go": 1,
}

func TestMarketplace1099_HostingModeSites(t *testing.T) {
	got := map[string]int{}
	for _, name := range []string{"Managed", "Marketplace", "OperationsListener"} {
		callRe := regexp.MustCompile(`\.` + name + `\(\)`)
		for f, n := range censusCount(t, callRe, nil) {
			if n > 0 {
				got[name+" "+f] = n
			}
		}
	}
	// A method's declaration ("func (h HostingConfig) Managed() bool") does
	// not match `\.Managed\(\)`, so no declaration correction is needed.
	compareCensus(t, "hosting-mode predicate", got, hostingModeSites)
}
