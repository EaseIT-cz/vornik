package registry

import (
	"sort"
	"strings"

	"github.com/rs/zerolog"
)

// WarnWeakGitLabSetup logs a warning (never an error, so an install that runs
// today still starts) for two settings GitHub #1174 found unchecked:
//
//   - forge.gitlab.base_url over plain http: the access token travels
//     unencrypted;
//   - a standard_webhooks source whose secret_env does not hold a signing
//     token: every delivery is refused. An inline secret is checked at load,
//     but only the running daemon can read secret_env.
//
// lookup resolves an environment variable or stored credential. No value is
// logged.
func WarnWeakGitLabSetup(logger zerolog.Logger, projects []*Project, lookup func(string) string) {
	sorted := make([]*Project, 0, len(projects))
	for _, p := range projects {
		if p != nil {
			sorted = append(sorted, p)
		}
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for _, p := range sorted {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.Forge.GitLab.BaseURL)), "http://") {
			logger.Warn().Str("project", p.ID).
				Msg("forge.gitlab.base_url uses http: the GitLab access token travels unencrypted; use https")
		}
		for _, src := range p.Webhooks.Sources {
			env := strings.TrimSpace(src.SecretEnv)
			if src.Verify != WebhookVerifyStandardWebhooks || strings.TrimSpace(src.Secret) != "" || env == "" {
				continue
			}
			if !ValidStandardWebhookSecret(lookup(env)) {
				logger.Warn().Str("project", p.ID).Str("source", src.Name).Str("secret_env", env).
					Msg("webhook source refuses every delivery: secret_env does not hold a signing token (whsec_ followed by a base64 key)")
			}
		}
	}
}
