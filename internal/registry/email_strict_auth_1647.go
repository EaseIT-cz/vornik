package registry

import (
	"slices"
	"sort"
	"strings"

	"github.com/rs/zerolog"
)

// StrictAuthUntrustedProjects names, in ID order, projects whose strict
// inbound-auth check has no trusted_auth_servers (GitHub #1647). With
// no trusted servers every Authentication-Results header counts,
// including one the sender added, so a forged dkim=pass satisfies
// strict. The setting is kept (refusing it would turn working e-mail
// off); the warning is the remedy.
func StrictAuthUntrustedProjects(projects []*Project) []string {
	var ids []string
	for _, p := range projects {
		if p == nil || !p.Email.VerifyInboundAuth ||
			!strings.EqualFold(strings.TrimSpace(p.Email.AuthPolicy), "strict") {
			continue
		}
		if !slices.ContainsFunc(p.Email.TrustedAuthServers, func(s string) bool { return strings.TrimSpace(s) != "" }) {
			ids = append(ids, p.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// WarnStrictAuthWithoutTrustedServers logs a warning (never an error)
// for each project StrictAuthUntrustedProjects names.
func WarnStrictAuthWithoutTrustedServers(logger zerolog.Logger, projects []*Project) {
	for _, id := range StrictAuthUntrustedProjects(projects) {
		logger.Warn().Str("project", id).
			Msg("email auth_policy strict without trusted_auth_servers: every Authentication-Results header counts, including one the sender added, so a forged dkim=pass satisfies strict; set trusted_auth_servers to your terminating relay")
	}
}
