package reminders

import (
	"context"
	"strings"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
)

// noAccess is the error of a reminder whose person lost the project
// (scheduled-reminders design §15, GitHub #1417).
const noAccess = "the person has no access to the project of this reminder now"

// personMayRead asks the reminder's channel, at the moment of sending, whether
// the person who set the reminder still has access. An administrator can set
// one under a name that is not a person of the channel. Telegram is asked all
// the same: a private chat's number is its person's (GitHub #1447). Slack and
// e-mail cannot tell whom such a name means, so there is nobody to ask about.
func personMayRead(ch conversation.Channel, rem *persistence.Reminder) bool {
	return rem.Channel != "telegram" && !strings.HasPrefix(rem.OperatorID, rem.Channel+":") ||
		conversation.MayStillRead(ch, rem.ChannelRef, rem.OperatorID, rem.ProjectID)
}

// refuseAccess records that a due reminder was not sent. It is not retried
// within minutes, as a failed send is: access seldom comes back that soon.
func (r *Runner) refuseAccess(ctx context.Context, rem *persistence.Reminder) {
	r.cfg.Logger.Warn().Str("reminder_id", rem.ID).Str("channel", rem.Channel).
		Msg("reminders: the person has no access now; nothing is sent")
	r.giveUp(ctx, rem, noAccess)
}

// EmailOf is the address of a reminder's person on e-mail, else empty. A
// thread can have several people, and the reminder is for the one who set it.
func EmailOf(channel, person string) string {
	addr, ok := strings.CutPrefix(person, "email:")
	if channel != "email" || !ok {
		return ""
	}
	return addr
}

// addressTo names the reminder's person in an outgoing e-mail.
func addressTo(rem *persistence.Reminder) map[string]string {
	if to := EmailOf(rem.Channel, rem.OperatorID); to != "" {
		return map[string]string{"to": to}
	}
	return nil
}
