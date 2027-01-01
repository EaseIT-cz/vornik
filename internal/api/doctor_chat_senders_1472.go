package api

import (
	"context"
	"fmt"
)

// ChatAllowlistSenders is what the accounts say about the people that the chat
// allowlists name (telegram.allowed_users, slack.sender_allowlist).
type ChatAllowlistSenders struct {
	Strict   bool // identity.channel_compat: strict; the lists admit nobody
	Examined int
	Unlinked int // no account linked
	NoAccess int // a linked account that is disabled or lacks the access
}

// SetChatAllowlistSenders wires chat_senders_without_access. Nil leaves it
// SKIPPED.
func (h *DoctorHandlers) SetChatAllowlistSenders(fn func(context.Context) (ChatAllowlistSenders, error)) {
	h.chatAllowlistSenders = fn
}

// checkChatSendersWithoutAccess warns when a chat allowlist still admits
// somebody whose account was refused access (GitHub #1472). It counts them and
// names nobody: a report is copied around, and these are people.
func (h *DoctorHandlers) checkChatSendersWithoutAccess(ctx context.Context) DoctorCheck {
	const name = "chat_senders_without_access"
	if h.chatAllowlistSenders == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "account store not wired"}
	}
	s, err := h.chatAllowlistSenders(ctx)
	if err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: "could not read the accounts of the chat senders: " + err.Error()}
	}
	scope := fmt.Sprintf("%d entries of the Telegram and Slack allowlists examined", s.Examined)
	switch {
	case s.Strict:
		return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("%s; identity.channel_compat is strict, so only a linked account with access is admitted: %d without an account and %d without access are refused",
			scope, s.Unlinked, s.NoAccess)}
	case s.NoAccess > 0:
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("%s; %d belong to a linked account without access, and the allowlist still admits them. "+
			"Take them off telegram.allowed_users or the project's slack.sender_allowlist, or set identity.channel_compat: strict, which also refuses the %d without an account",
			scope, s.NoAccess, s.Unlinked)}
	}
	return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("%s; none belongs to an account without access, %d have no account", scope, s.Unlinked)}
}
