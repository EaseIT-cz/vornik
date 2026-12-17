package slack

// Which app owns a Slack session (GitHub #1119; slack-channel-continuity.md,
// Amendment 2026-12-15). Since #1084 one daemon can serve two apps on one
// team, so a push that is not a reply must find the app whose bot can post
// there: the app whose channel_allowlist lists a shared channel, or the app
// whose bot is the other side of a DM.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// dmOwnerTimeout bounds one conversations.info call.
const dmOwnerTimeout = 5 * time.Second

// SessionTeamChannel returns the team and channel ids of a session id
// ("T/C#thread"); ok is false for anything else.
func SessionTeamChannel(sessionID string) (teamID, channelID string, ok bool) {
	teamID, channelID, _, err := parseSlackSessionID(sessionID)
	return teamID, channelID, err == nil
}

// ServesTeam reports whether this channel has an installation for teamID.
func (c *Channel) ServesTeam(teamID string) bool {
	_, ok := c.installationsByID[teamID]
	return ok
}

// AllowsSharedChannel reports whether teamID's installation admits the shared
// or private channel channelID under its current (hot-reloaded) allowlist.
func (c *Channel) AllowsSharedChannel(teamID, channelID string) bool {
	inst, ok := c.installationsByID[teamID]
	if !ok {
		return false
	}
	return inst.allowlists.Load().allowsChannel(channelID)
}

// OwnsDirectMessage reports whether DM channelID on teamID is this app's bot's
// DM. It asks Slack once with this app's own token (conversations.info, scope
// im:read): ok means the bot is in the DM, channel_not_found means it is not.
// Both answers are cached; any other outcome is not, and reports false, so
// the caller refuses rather than guesses.
func (c *Channel) OwnsDirectMessage(ctx context.Context, teamID, channelID string) bool {
	key := teamID + "/" + channelID
	if v, ok := c.dmOwners.Load(key); ok {
		return v.(bool)
	}
	inst, ok := c.installationsByID[teamID]
	if !ok || strings.TrimSpace(inst.botToken) == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, dmOwnerTimeout)
	defer cancel()
	form := url.Values{"channel": {channelID}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBaseURL+"/conversations.info", strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+inst.botToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logger.Warn().Err(err).Str("session_channel", channelID).Msg("slack: DM owner check failed")
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	var parsed struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxOutboundResponseBytes))
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &parsed) != nil {
		return false
	}
	switch {
	case parsed.OK:
		c.dmOwners.Store(key, true)
		return true
	case parsed.Error == "channel_not_found":
		c.dmOwners.Store(key, false)
	}
	return false
}
