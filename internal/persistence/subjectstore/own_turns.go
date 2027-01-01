package subjectstore

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// A person's own chat turns, the conversations they belong to and the notes about
// the person (GitHub #1484): the turn names its speaker, and nothing links it.
//
// see LLD § https://docs.vornik.io §15.28

// webChatKind is the channel_sessions.kind of a web chat.
const webChatKind = "webchat"

type ownTurn struct{ id, project, chat string }

// ownTurns reads the turns the subject wrote, or only turnID when it is set. A
// turn without a name, or with a browser's cookie, is theirs only in a web chat
// that an administrator recorded as theirs.
func (r *Repository) ownTurns(ctx context.Context, s datasubject.PersonScope, turnID string) ([]ownTurn, error) {
	var out []ownTurn
	for _, q := range []struct {
		where string
		vals  []string
	}{
		{"user_id IN (%s)", s.TurnSpeakers()},
		{"chat_id IN (%s) AND (user_id = '' OR user_id LIKE '" + persistence.WebChatAuditPrefix + "%%')", withPrefix(persistence.WebChatAuditPrefix, s.WebChats)},
	} {
		for b := range slices.Chunk(q.vals, reachBatch) {
			a := &args{}
			where := fmt.Sprintf(q.where, in(a, b))
			if turnID != "" {
				where += fmt.Sprintf(" AND id = $%d", a.add(turnID))
			}
			got, err := r.turnsWhere(ctx, where, a)
			if err != nil {
				return nil, fmt.Errorf("subjectstore: chat turns of the subject: %w", r.d.mapErr(err))
			}
			out = append(out, got...)
		}
	}
	return out, nil
}

func (r *Repository) turnsWhere(ctx context.Context, where string, a *args) (out []ownTurn, err error) {
	rows, err := r.q().QueryContext(ctx, `SELECT id, COALESCE(project_id, ''), chat_id FROM chat_audit_log WHERE `+where+` ORDER BY ts, id`, a.v...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var t ownTurn
		if err := rows.Scan(&t.id, &t.project, &t.chat); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// conversationOf is the channel_sessions row id of a turn's chat_id, which is a
// Telegram number or "<channel>:<session id>"; "" when the channel keeps none.
func conversationOf(chatID string) string {
	kind, session, ok := strings.Cut(chatID, ":")
	switch {
	case !ok:
		kind, session = "telegram", chatID
	case kind+":" == persistence.WebChatAuditPrefix:
		kind = webChatKind
	}
	rowID := kind + "/" + session
	if _, _, err := datasubject.ParseChannelSessionRowID(rowID); err != nil {
		return ""
	}
	return rowID
}

// theirChats returns a link to each turn of the subject, to each conversation
// those turns belong to, and to the notes about the subject. With turnID it is that turn
// and its conversation, stored or not. exclusivity is ExclusiveRow for an access report,
// which shows the person their own turns. Otherwise a turn is exclusive only in a
// conversation with the subject alone.
func (r *Repository) theirChats(ctx context.Context, subjectID string, s datasubject.PersonScope, exclusivity datasubject.Exclusivity, turnID string) ([]datasubject.Link, error) {
	ids, err := r.ListIdentifiers(ctx, subjectID)
	if err != nil {
		return nil, err
	}
	turns, err := r.ownTurns(ctx, s, turnID)
	if err != nil {
		return nil, err
	}
	if turnID != "" && len(turns) == 0 {
		return nil, nil
	}
	alone := map[string]datasubject.Exclusivity{}
	exclusivityOf := func(conversation string) (datasubject.Exclusivity, error) {
		if e, ok := alone[conversation]; ok {
			return e, nil
		}
		e := datasubject.SharedRow
		only, err := r.onlyTheirs(ctx, conversation, s, ids)
		if only {
			e = datasubject.ExclusiveRow
		}
		alone[conversation] = e
		return e, err
	}
	var out []datasubject.Link
	var conversations []string
	for _, t := range turns {
		conversation := conversationOf(t.chat)
		e, err := exclusivityOf(conversation)
		if err != nil {
			return nil, err
		}
		if !exclusivity.TreatAsShared() {
			e = exclusivity
		}
		out = append(out, datasubject.Link{Table: datasubject.TableChatAuditLog, RowID: t.id, ProjectID: t.project, Exclusivity: e})
		conversations = append(conversations, conversation)
	}
	if turnID == "" {
		conversations = slices.Concat(conversations, withPrefix("telegram/", telegramChats(s)), withPrefix(webChatKind+"/", s.WebChats))
	}
	slices.Sort(conversations)
	conversations = slices.DeleteFunc(slices.Compact(conversations), func(c string) bool { return c == "" })
	if turnID == "" || !r.d.ChannelSessions {
		if conversations, err = r.storedConversations(ctx, conversations); err != nil {
			return nil, err
		}
	}
	for _, c := range conversations {
		e, err := exclusivityOf(c)
		if err != nil {
			return nil, err
		}
		out = append(out, datasubject.Link{Table: datasubject.TableChannelSessions, RowID: c, Exclusivity: e})
	}
	profiles, err := r.theirProfiles(ctx, s)
	if err != nil {
		return nil, err
	}
	for _, id := range profiles {
		out = append(out, datasubject.Link{Table: datasubject.TableOperatorProfile, RowID: id, Exclusivity: datasubject.ExclusiveRow})
	}
	return out, nil
}

// onlyTheirs: nobody else writes in the conversation.
func (r *Repository) onlyTheirs(ctx context.Context, conversation string, s datasubject.PersonScope, ids []datasubject.Identifier) (bool, error) {
	kind, session, err := datasubject.ParseChannelSessionRowID(conversation)
	if err != nil {
		return false, nil // a channel that keeps no conversation: not known
	}
	if datasubject.ChannelSessionSingleSpeaker(kind) {
		owner, err := r.webChatOwner(ctx, session, s, ids)
		return owner.Ownership == datasubject.ChatOwnedBySubject, err
	}
	who, err := r.onlyPersonIn(ctx, kind, session)
	return who != "" && slices.Contains(s.Speakers, who), err
}

// storedConversations keeps the row ids that exist.
func (r *Repository) storedConversations(ctx context.Context, rowIDs []string) ([]string, error) {
	if !r.d.ChannelSessions {
		return nil, nil
	}
	byKind := map[string][]string{}
	for _, id := range rowIDs {
		kind, session, _ := strings.Cut(id, "/")
		byKind[kind] = append(byKind[kind], session)
	}
	var out []string
	for kind, sessions := range byKind { // kind is from the closed set of ParseChannelSessionRowID
		got, err := r.inBatches(ctx, `SELECT kind || '/' || session_id FROM channel_sessions WHERE kind = '`+kind+`' AND session_id IN (%s)`, sessions)
		if err != nil {
			return nil, fmt.Errorf("subjectstore: conversations of the subject: %w", err)
		}
		out = append(out, got...)
	}
	slices.Sort(out)
	return out, nil
}

// theirProfiles is the ids of the notes about the subject: those of their
// accounts and chat identities, and of the identity these are joined to.
func (r *Repository) theirProfiles(ctx context.Context, s datasubject.PersonScope) ([]string, error) {
	joined, err := r.inBatches(ctx, `SELECT operator_id FROM operator_identity_link WHERE channel_speaker_id IN (%s)`, s.Speakers)
	if err != nil {
		return nil, fmt.Errorf("subjectstore: identities of the subject: %w", err)
	}
	out, err := r.inBatches(ctx, `SELECT operator_id FROM operator_profile WHERE operator_id IN (%s)`,
		addNew(nil, slices.Concat(withPrefix("account:", s.Accounts), s.Speakers, joined)...))
	if err != nil {
		return nil, fmt.Errorf("subjectstore: notes about the subject: %w", err)
	}
	return out, nil
}

// UnattributedTurns counts, in the whole installation, the chat turns that no
// report can give to a person: messages without a known writer, except in the
// subject's recorded web chats, and calls to the model endpoint. An unattended
// turn has no chat, and nobody wrote it.
func (r *Repository) UnattributedTurns(ctx context.Context, subjectID string) (noWriter, modelCalls int, err error) {
	s, err := r.asAuthor(ctx, subjectID)
	if err != nil {
		return 0, 0, err
	}
	a := &args{}
	mine := in(a, append(withPrefix(persistence.WebChatAuditPrefix, s.WebChats), "")) // "": an unattended turn
	err = r.q().QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN role_used <> 'external_api' AND chat_id NOT IN (`+mine+`) THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN role_used = 'external_api' THEN 1 ELSE 0 END), 0)
		FROM chat_audit_log WHERE user_id = '' OR user_id LIKE '`+persistence.WebChatAuditPrefix+`%'`, a.v...).Scan(&noWriter, &modelCalls)
	if err != nil {
		return 0, 0, fmt.Errorf("subjectstore: chat turns without a known writer: %w", r.d.mapErr(err))
	}
	return noWriter, modelCalls, nil
}
