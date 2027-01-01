package service

import (
	"context"
	"errors"
	"strconv"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/authz"
)

// chatAllowlistSenders compares the running chat allowlists with the accounts
// (doctor's chat_senders_without_access, GitHub #1472).
func (c *Container) chatAllowlistSenders(ctx context.Context) (api.ChatAllowlistSenders, error) {
	out := api.ChatAllowlistSenders{Strict: !c.liveConfig().Identity.LegacyCompat()}
	accounts := authz.NewService(c.repos.Identity)
	examine := func(channel, id string, hasAccess func(*authz.Principal) bool) error {
		out.Examined++
		p, err := accounts.Resolve(ctx, channel, id)
		switch {
		case errors.Is(err, authz.ErrUnknownIdentity):
			out.Unlinked++
		case errors.Is(err, authz.ErrUserDisabled):
			out.NoAccess++
		case err != nil:
			// The error names the person; the doctor's report must not.
			c.Logger.Warn().Err(err).Msg("doctor: a chat sender's account could not be read")
			return errors.New("the account store gave an error; the daemon's log has it")
		case !hasAccess(p):
			out.NoAccess++
		}
		return nil
	}
	// c.Config: telegram.allowed_users is applied by a restart only.
	if c.Config.Telegram.Enabled {
		for id, access := range c.Config.Telegram.AllowedUsers {
			if _, err := strconv.ParseInt(id, 10, 64); err != nil || !access.Allowed {
				continue
			}
			if err := examine("telegram", id, func(p *authz.Principal) bool { return len(p.Projects) > 0 }); err != nil {
				return out, err
			}
		}
	}
	if c.Registry != nil {
		for _, project := range c.Registry.ListProjects() {
			if !project.Slack.Enabled() {
				continue
			}
			for _, id := range project.Slack.SenderAllowlist {
				if err := examine("slack", id, func(p *authz.Principal) bool { return p.CanAccessProject(project.ID) }); err != nil {
					return out, err
				}
			}
		}
	}
	return out, nil
}
