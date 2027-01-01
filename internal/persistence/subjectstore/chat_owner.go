package subjectstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// webChatOwnersSQL reads who the turns of one web chat were recorded for: the
// audit row's user, and the account or key of each task the chat started (the
// only record for turns before GitHub #1398). Both reads go through an index:
// chat_audit_log (chat_id, ts) and tasks (chat_turn_id).
const webChatOwnersSQL = `
SELECT c.user_id FROM chat_audit_log c WHERE c.chat_id = $1 AND c.chat_id <> '' AND c.user_id <> ''
UNION
SELECT COALESCE(t.created_by_actor, 'api_key:' || t.created_by_api_key_id)
  FROM chat_audit_log c JOIN tasks t ON t.chat_turn_id = c.id
 WHERE c.chat_id = $1 AND c.chat_id <> '' AND COALESCE(t.created_by_actor, t.created_by_api_key_id) IS NOT NULL`

// sessionIDOf is the session id in a channel_sessions row id; a legacy link
// holds the bare id.
func sessionIDOf(rowID string) string {
	if _, sid, err := datasubject.ParseChannelSessionRowID(rowID); err == nil {
		return sid
	}
	return rowID
}

// SessionOwner says whose conversation a session row is, for the resolution
// page.
func (r *Repository) SessionOwner(ctx context.Context, subjectID, rowID string) (datasubject.ChatOwner, error) {
	kind, sessionID, err := datasubject.ParseChannelSessionRowID(rowID)
	if err != nil {
		return datasubject.ChatOwner{}, err
	}
	links, err := r.ListLinks(ctx, subjectID)
	if err != nil {
		return datasubject.ChatOwner{}, err
	}
	var s datasubject.PersonScope
	if err := r.scopeIdentities(ctx, subjectID, links, &s); err != nil {
		return datasubject.ChatOwner{}, err
	}
	ids, err := r.ListIdentifiers(ctx, subjectID)
	if err != nil {
		return datasubject.ChatOwner{}, err
	}
	return r.sessionOwner(ctx, kind, sessionID, s, ids)
}

// sessionOwner reads the owner of a session. s holds the subject's accounts and
// chat identities.
func (r *Repository) sessionOwner(ctx context.Context, kind, sessionID string, s datasubject.PersonScope, ids []datasubject.Identifier) (datasubject.ChatOwner, error) {
	var owner datasubject.ChatOwner
	var err error
	if datasubject.ChannelSessionSingleSpeaker(kind) {
		owner, err = r.webChatOwner(ctx, sessionID, s, ids)
	} else {
		owner, err = r.privateChatOfOther(ctx, kind, sessionID, s, ids)
	}
	owner.Kind = kind
	return owner, err
}

// privateChatOfOther names the owner of a chat with exactly one person who is
// known not to be the subject: their account is another one, or the subject has
// a recorded identity on that channel and it is not this one. Anything less
// certain has no owner: the subject may have written in it.
func (r *Repository) privateChatOfOther(ctx context.Context, kind, sessionID string, s datasubject.PersonScope, ids []datasubject.Identifier) (datasubject.ChatOwner, error) {
	who, err := r.onlyPersonIn(ctx, kind, sessionID)
	if err != nil || who == "" {
		return datasubject.ChatOwner{}, err
	}
	owner, err := r.ownerOf(ctx, []string{who}, s, ids)
	if err != nil || owner.Ownership == datasubject.ChatOwnedByOther {
		return owner, err
	}
	if owner.Ownership == datasubject.ChatOwnerUnknown && slices.ContainsFunc(s.Speakers, func(id string) bool { return strings.HasPrefix(id, kind+":") }) {
		return datasubject.ChatOwner{Ownership: datasubject.ChatOwnedByOther}, nil
	}
	return datasubject.ChatOwner{}, nil
}

// onlyPersonIn is the one person of a private chat, as "<channel>:<id>", or ""
// for a chat that can hold more people or does not say who it is with.
func (r *Repository) onlyPersonIn(ctx context.Context, kind, sessionID string) (string, error) {
	switch kind {
	case "telegram": // a private chat has its person's own number, a group a negative one
		if n, err := strconv.ParseInt(sessionID, 10, 64); err == nil && n > 0 {
			return "telegram:" + sessionID, nil
		}
	case "slack": // "<team>/<channel>#<thread>"; a direct message's channel starts with D
		place, thread, _ := strings.Cut(sessionID, "#")
		if user, ok := strings.CutPrefix(thread, "slash:"); ok && user != "" {
			return "slack:" + user, nil
		}
		if _, channel, _ := strings.Cut(place, "/"); !strings.HasPrefix(channel, "D") {
			return "", nil
		}
		speakers, err := r.strings(ctx, `SELECT DISTINCT user_id FROM chat_audit_log WHERE chat_id = $1 AND user_id <> ''`, []any{"slack:" + sessionID})
		if err != nil {
			return "", fmt.Errorf("subjectstore: speakers of a direct message: %w", err)
		}
		if len(speakers) == 1 {
			return speakers[0], nil
		}
	}
	return "", nil
}

// webChatOwner: the chat is the subject's when everybody recorded for it is one
// of their accounts or keys, or when an identifier of theirs names it.
func (r *Repository) webChatOwner(ctx context.Context, sessionID string, s datasubject.PersonScope, ids []datasubject.Identifier) (datasubject.ChatOwner, error) {
	if hasIdentifier(ids, datasubject.KindWebChat, sessionID) {
		return datasubject.ChatOwner{Ownership: datasubject.ChatOwnedBySubject}, nil
	}
	recorded, err := r.strings(ctx, webChatOwnersSQL, []any{persistence.WebChatAuditPrefix + sessionID})
	if err != nil {
		return datasubject.ChatOwner{}, fmt.Errorf("subjectstore: owner of web chat: %w", err)
	}
	// The browser names nobody.
	recorded = slices.DeleteFunc(recorded, func(who string) bool { return strings.HasPrefix(who, persistence.WebChatAuditPrefix) })
	return r.ownerOf(ctx, recorded, s, ids)
}

func hasIdentifier(ids []datasubject.Identifier, kind, value string) bool {
	return slices.ContainsFunc(ids, func(id datasubject.Identifier) bool { return id.Kind == kind && id.Value == value })
}

// ownerOf decides from everybody recorded for a conversation. One other account
// makes it somebody else's; one that no account explains, not recorded.
func (r *Repository) ownerOf(ctx context.Context, recorded []string, s datasubject.PersonScope, ids []datasubject.Identifier) (datasubject.ChatOwner, error) {
	own, unknown := false, false
	for _, who := range recorded {
		_, bare, _ := strings.Cut(who, ":")
		if slices.Contains(s.TurnSpeakers(), who) || strings.HasPrefix(who, "telegram:") && hasIdentifier(ids, datasubject.KindChannel, bare) {
			own = true
			continue
		}
		account, err := r.accountOfActor(ctx, who)
		if err != nil {
			return datasubject.ChatOwner{}, err
		}
		switch {
		case account == "":
			unknown = true
		case slices.Contains(s.Accounts, account):
			own = true
		default:
			var name string
			if err := r.q().QueryRowContext(ctx, `SELECT display_name FROM users WHERE id = $1`, account).Scan(&name); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return datasubject.ChatOwner{}, fmt.Errorf("subjectstore: name of account %s: %w", account, err)
			}
			return datasubject.ChatOwner{Ownership: datasubject.ChatOwnedByOther, AccountID: account, Name: name}, nil
		}
	}
	if own && !unknown {
		return datasubject.ChatOwner{Ownership: datasubject.ChatOwnedBySubject}, nil
	}
	return datasubject.ChatOwner{Ownership: datasubject.ChatOwnerUnknown}, nil
}

// accountOfActor is the account behind a stored "user:<id>", "api_key:<id>" or
// "<channel>:<id at the channel>", or "" when it names none.
func (r *Repository) accountOfActor(ctx context.Context, who string) (string, error) {
	channel, id, _ := strings.Cut(who, ":")
	if channel == "user" {
		return id, nil
	}
	var account string
	err := r.q().QueryRowContext(ctx, `SELECT user_id FROM user_identities WHERE channel = $1 AND external_id = $2`, channel, id).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		var operator string
		err = r.q().QueryRowContext(ctx, `SELECT operator_id FROM operator_identity_link WHERE channel_speaker_id = $1`, who).Scan(&operator)
		account, _ = strings.CutPrefix(operator, "account:")
		if !strings.HasPrefix(operator, "account:") {
			account = ""
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("subjectstore: account of %s: %w", channel, err)
	}
	return account, nil
}
