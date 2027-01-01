package telegram

import (
	"context"
	"slices"
	"strconv"
	"time"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
)

// SetIdentityShim wires the Phase-4 compatibility shim
// (oidc-identity-permissions-design §5.1/§5.3). Nil — the default — leaves
// every authorization question answered by the legacy allowlist alone, which
// is the pre-Phase-4 behaviour exactly.
//
// Wired, a LINKED identity is authorized by the resolver and carries its own
// project scope; an unlinked one keeps working off the allowlist for the
// migration window, and lands on the worklist while it does.
func (b *Bot) SetIdentityShim(s *chatauth.Shim) { b.identityShim = s }

// SetLinkCodeExposureGuard wires §5.2b's scrub-and-burn. Nil — the default —
// leaves text untouched, which is the pre-feature behaviour.
func (b *Bot) SetLinkCodeExposureGuard(g *chatauth.ExposureGuard) { b.exposure = g }

// NoProjectText is for a person who may chat and may use no project
// ("<id>": [] in telegram.allowed_users).
const NoProjectText = "You can chat here, but you have no access to a project. The administrator of this Vornik can give you access."

// legacyAccess reads what the hand-maintained list says about a user, in the
// shape the shim consumes. Kept separate from IsAllowed so the legacy rule —
// including "an empty list DENIES unless allow_unlisted_users" — stays in one
// place and is not re-derived per call site.
func (b *Bot) legacyAccess(userID int64) chatauth.Legacy {
	l := chatauth.Legacy{ConfigKey: "telegram.allowed_users"}
	if len(b.config.AllowedUsers) == 0 {
		if b.config.AllowUnlistedUsers {
			l.Allowed, l.Projects = true, []string{authz.AllProjects}
		}
		return l
	}
	ua, ok := b.config.AllowedUsers[userID]
	if !ok || !ua.Allowed {
		return l
	}
	l.Allowed, l.Projects = true, ua.Projects
	return l
}

// authorize runs the OR-matrix for one Telegram user.
//
// BOUNDED by authorizeBudget (GitHub #142 #11, outcome-quality LLD §S6). It
// used to run on context.Background(): every inbound update is authorised on
// the poll loop, so a resolver that hangs (a partitioned database hangs where
// a stopped one fails fast) stalled the whole bot. A resolver cut off by the
// budget is an unavailable resolver, which the shim already handles (the
// legacy list decides unless compat is strict; ResolverUnavailable is set).
func (b *Bot) authorize(userID int64) chatauth.Decision {
	ctx, cancel := context.WithTimeout(context.Background(), authorizeBudget)
	defer cancel()
	return b.authorizeCtx(ctx, userID)
}

// authorizeCtx is authorize with a caller-supplied deadline. See the Slack
// twin: the configuration assistant's chat entrypoint needs a HANGING resolver
// to produce the same refusal a failing one does, rather than blocking the
// handler indefinitely (review-20260915-8717 F3).
func (b *Bot) authorizeCtx(ctx context.Context, userID int64) chatauth.Decision {
	legacy := b.legacyAccess(userID)
	if b.identityShim == nil {
		return chatauth.Decision{Allowed: legacy.Allowed, Projects: legacy.Projects}
	}
	return b.identityShim.Authorize(ctx, "telegram", strconv.FormatInt(userID, 10), legacy)
}

// mayAdminister reports whether the person may do in Telegram what the console
// keeps for an administrator: approve a skill (GitHub #1702), switch a
// project's autonomous work (#1719). With a linked account, the account
// decides. Without one, it is an entry of telegram.allowed_users with every
// project (true or "*"), which is how the operator of an installation without
// linked accounts is written. Admitted for some projects, admitted by
// allow_unlisted_users, a disabled account, an account without a project, or
// accounts that cannot be read: no.
func (b *Bot) mayAdminister(ctx context.Context, userID int64) bool {
	ctx, cancel := context.WithTimeout(ctx, authorizeBudget)
	defer cancel()
	d := b.authorizeCtx(ctx, userID)
	if d.Principal != nil {
		return d.AdminLinked()
	}
	if !d.Allowed || d.NoAccess || d.Disabled || d.ResolverUnavailable {
		return false
	}
	ua := b.config.AllowedUsers[userID]
	return ua.Allowed && ua.Wildcard()
}

// OperatorView is the dispatcher.ChannelReceiver hook that decides whether a
// turn's audience is one admin-linked principal alone, the only case in
// which the task tools hand the model a task's stored error text raw
// (process-spawn-law design, "Amendment 2026-10-21 (#480)", J3 and J4). All
// three must hold:
//   - the turn has a human speaker (a synthesised follow-up has none);
//   - the chat is that speaker's private chat (a private chat's id is the
//     user's id; a group's is negative), since a group's members see every
//     reply and share the history the tool result is stored in;
//   - the speaker resolves, through the identity shim, to an admin principal
//     (chatauth.Decision.AdminLinked). A legacy-allowlist grant is not one.
//
// It reads only the adapter-built SessionID and SpeakerID, never
// ChannelSpecific.
//
// The last two are OperatorAudience (#497 L2), shared with the non-tool
// readers so the two rules cannot drift.
func (b *Bot) OperatorView(ctx context.Context, msg conversation.ChannelMessage) bool {
	if b == nil || msg.SpeakerID == "" || msg.SpeakerID != msg.SessionID {
		return false
	}
	return b.OperatorAudience(ctx, msg.SessionID)
}

// IsAllowed reports whether the user may interact with the bot at
// all. Project scoping (which projects they can /project into) is a
// separate question answered by UserCanAccessProject.
//
// An EMPTY allowlist DENIES (2026-08-05). It used to admit everyone, which
// made an unconfigured bot open to anyone who found it — a Telegram bot is
// publicly addressable by username, so "no allowlist" was not a private
// default. Set telegram.allow_unlisted_users: true to keep the old
// dev-mode behaviour deliberately. Explicit Allowed:false entries are
// treated the same as missing (unauthorized).
func (b *Bot) IsAllowed(userID int64) bool {
	return b.authorize(userID).Allowed
}

// UserCanAccessProject reports whether the given user may /project
// into projectID or see it in list_projects output. Unauthorized users
// return false regardless of projectID.
//
// When no allowlist is configured at all, this follows IsAllowed: denied
// unless allow_unlisted_users opts the deployment back into dev mode.
func (b *Bot) UserCanAccessProject(userID int64, projectID string) bool {
	// The scope is whichever authority granted: the principal's when the
	// resolver did, the allowlist's when it was the legacy list.
	return b.authorize(userID).Reaches(projectID)
}

// mayStillRead checks the access of a private chat's person again when a
// task's result is sent there: it was checked when they asked, and they may
// have lost it since (GitHub #1406). A group has no one person to check.
func (b *Bot) mayStillRead(chatID int64, task *persistence.Task) bool {
	if chatID <= 0 || b.UserCanAccessProject(chatID, task.ProjectID) {
		return true
	}
	b.logger.Info().Str("task_id", task.ID).Int64("chat_id", chatID).
		Msg("notify: this chat's person may not read the task's project now; nothing is sent")
	return false
}

// mayGetNotices reports whether a person of the allowlist gets the notices
// about a project, or, with an empty projectID, those about none. While the
// allowlist admits, its entry decides; under identity.channel_compat: strict the
// person's account does, as for a message (GitHub #1472).
func (b *Bot) mayGetNotices(userID int64, projectID string) bool {
	if !b.identityShim.Strict() {
		ua := b.config.AllowedUsers[userID]
		return ua.Allowed && (projectID == "" || ua.CanAccessProject(projectID))
	}
	d := b.authorize(userID)
	return d.Allowed && (projectID == "" || d.Reaches(projectID))
}

// OperatorChatIDsForProject returns the Telegram chat IDs (a DM chat_id
// equals the user id) of every allowed user who may access projectID —
// wildcard users always, project-scoped users only when projectID is in
// their whitelist. Used to route ownerless-task steering alerts (autonomy /
// routed sub-tasks with no originating chat) to exactly the operators with
// access to that task's project. Returns nil when no allowlist is
// configured (dev mode: no scoped recipients to fan out to).
func (b *Bot) OperatorChatIDsForProject(projectID string) []int64 {
	if len(b.config.AllowedUsers) == 0 {
		return nil
	}
	var out []int64
	for id, ua := range b.config.AllowedUsers {
		if ua.Allowed && ua.CanAccessProject(projectID) && b.mayGetNotices(id, projectID) {
			out = append(out, id)
		}
	}
	return out
}

// AllowedProjectsForUser returns the projects a user may reach, for a
// dispatcher.Request: their ids, or "*" for every one. Empty means none, for a
// person who is not admitted and for one who may only chat (GitHub #1412).
func (b *Bot) AllowedProjectsForUser(userID int64) []string {
	d := b.authorize(userID)
	if !d.Allowed {
		return nil
	}
	return slices.Clone(d.Projects) // the caller may change it
}

// projectsForTurn is the scope of a turn in a chat. A turn that the bot starts
// itself, after a task, has no speaker: in a private chat it has the person's
// access, in a group only the project it is about (GitHub #1412).
func (b *Bot) projectsForTurn(chatID, speaker int64, project string) []string {
	switch {
	case speaker != 0:
		return b.AllowedProjectsForUser(speaker)
	case chatID > 0:
		return b.AllowedProjectsForUser(chatID)
	case project != "":
		return []string{project}
	}
	return nil
}

// CheckRateLimit checks if user has exceeded rate limit.
// Returns true if the request should be allowed, false if rate limited.
func (b *Bot) CheckRateLimit(userID int64) bool {
	// If rate limiting is disabled (0 or negative), allow all
	if b.config.RateLimit <= 0 {
		return true
	}

	b.mu.Lock()
	entry, exists := b.rateLimits[userID]
	if !exists {
		entry = &rateLimitEntry{
			count:       0,
			windowStart: time.Now(),
		}
		b.rateLimits[userID] = entry
	}
	b.mu.Unlock()

	entry.mu.Lock()
	defer entry.mu.Unlock()

	now := time.Now()
	windowDuration := time.Minute

	// Reset window if more than a minute has passed
	if now.Sub(entry.windowStart) >= windowDuration {
		entry.count = 0
		entry.windowStart = now
	}

	// Check if under the limit
	if entry.count >= b.config.RateLimit {
		return false
	}

	entry.count++
	return true
}

// GetRateLimitStatus returns the current rate limit status for a user.
func (b *Bot) GetRateLimitStatus(userID int64) (count int, resetIn time.Duration, limited bool) {
	if b.config.RateLimit <= 0 {
		return 0, 0, false
	}

	b.mu.RLock()
	entry, exists := b.rateLimits[userID]
	b.mu.RUnlock()

	if !exists {
		return 0, time.Minute, false
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()

	now := time.Now()
	windowDuration := time.Minute

	// Calculate time until window reset
	elapsed := now.Sub(entry.windowStart)
	if elapsed >= windowDuration {
		return 0, time.Minute, false
	}

	remaining := windowDuration - elapsed
	return entry.count, remaining, entry.count >= b.config.RateLimit
}

// ClearRateLimits clears all rate limit counters.
func (b *Bot) ClearRateLimits() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rateLimits = make(map[int64]*rateLimitEntry)
}

// AddAllowedUser adds a user to the allowlist with wildcard project
// access. For finer-grained control, edit the YAML config directly.
func (b *Bot) AddAllowedUser(userID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.config.AllowedUsers == nil {
		b.config.AllowedUsers = make(map[int64]UserAccess)
	}
	b.config.AllowedUsers[userID] = UserAccess{Allowed: true, Projects: []string{"*"}}
}

// RemoveAllowedUser removes a user from the allowlist.
func (b *Bot) RemoveAllowedUser(userID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.config.AllowedUsers, userID)
}

// GetAllowedUsers returns a copy of the allowed users list.
func (b *Bot) GetAllowedUsers() []int64 {
	b.mu.RLock()
	defer b.mu.RUnlock()

	users := make([]int64, 0, len(b.config.AllowedUsers))
	for userID := range b.config.AllowedUsers {
		users = append(users, userID)
	}
	return users
}
