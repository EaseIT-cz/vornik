package subjectstore

import (
	"context"
	"fmt"
	"slices"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// The messages a person wrote in tasks, their own or somebody else's (GitHub
// #1456): the row names its author, and nothing links it.
//
// see LLD § https://docs.vornik.io §15.26

// fromTelegram selects the messages whose bare author is a username the server
// read from Telegram, and not a text that a client sent. It is part
// of a format string, so a percent sign is doubled.
const fromTelegram = `(COALESCE(CAST(m.metadata AS TEXT), '') LIKE '%%"source":"telegram%%' OR COALESCE(CAST(m.metadata AS TEXT), '') LIKE '%%"source": "telegram%%')`

// asAuthor reads the names the subject writes under.
func (r *Repository) asAuthor(ctx context.Context, subjectID string) (datasubject.PersonScope, error) {
	var s datasubject.PersonScope
	links, err := r.ListLinks(ctx, subjectID)
	if err != nil {
		return s, err
	}
	if err := r.scopeIdentities(ctx, subjectID, links, &s); err != nil {
		return s, fmt.Errorf("subjectstore: who the subject is as an author: %w", err)
	}
	return s, nil
}

// writtenRow names one record that was just written; the zero value is every record.
type writtenRow struct {
	table datasubject.LinkableTable
	id    string
}

// LinksWithAuthored is every stored link of the subject and one to each record that
// names them as its author without a link: their messages in tasks, their chat
// turns with the conversations, and the notes about them. Each record is there once.
// exclusivity is what the caller needs: the words are the person's own in an access
// report, and part of a conversation with others in an erasure. A link that a
// restriction stored (SourceMessageAuthor) gets the treatment of one that is not stored, so a
// restriction changes neither report (GitHub #1464). So does a link that is not
// certain: a text search found a name there and does not know who wrote it.
func (r *Repository) LinksWithAuthored(ctx context.Context, subjectID string, exclusivity datasubject.Exclusivity) ([]datasubject.Link, error) {
	stored, err := r.ListLinks(ctx, subjectID)
	if err != nil {
		return nil, err
	}
	found, err := r.authored(ctx, subjectID, exclusivity, writtenRow{})
	if err != nil {
		return nil, err
	}
	at := make(map[writtenRow]int, len(stored))
	for i, l := range stored {
		if l.Source == datasubject.SourceMessageAuthor && !exclusivity.TreatAsShared() {
			stored[i].Exclusivity = exclusivity
		}
		at[writtenRow{l.Table, l.RowID}] = i
	}
	for _, l := range found {
		i, ok := at[writtenRow{l.Table, l.RowID}]
		if !ok && l.Table == datasubject.TableChannelSessions {
			i, ok = at[writtenRow{l.Table, sessionIDOf(l.RowID)}] // a link from before the kind was recorded
		}
		switch {
		case !ok:
			at[writtenRow{l.Table, l.RowID}] = len(stored)
			stored = append(stored, l)
		case stored[i].Source == datasubject.SourceMessageAuthor || stored[i].Confidence != datasubject.ConfidenceCertain:
			stored[i].Exclusivity = l.Exclusivity
		}
	}
	return stored, nil
}

// authored returns a link to each record that names the subject as its author,
// also when a link is stored, or to the row just written and its conversation.
func (r *Repository) authored(ctx context.Context, subjectID string, exclusivity datasubject.Exclusivity, row writtenRow) ([]datasubject.Link, error) {
	s, err := r.asAuthor(ctx, subjectID)
	if err != nil {
		return nil, err
	}
	var out []datasubject.Link
	if row.table != datasubject.TableChatAuditLog {
		if out, err = r.authoredMessages(ctx, s, exclusivity, row.id); err != nil {
			return nil, err
		}
	}
	if row.table != datasubject.TableTaskMessages {
		chats, err := r.theirChats(ctx, subjectID, s, exclusivity, row.id)
		if err != nil {
			return nil, err
		}
		out = append(out, chats...)
	}
	for i := range out {
		out[i].Source, out[i].Confidence = datasubject.SourceMessageAuthor, datasubject.ConfidenceCertain
	}
	return out, nil
}

// authoredMessages finds the messages the subject wrote in tasks, or messageID only.
func (r *Repository) authoredMessages(ctx context.Context, s datasubject.PersonScope, exclusivity datasubject.Exclusivity, messageID string) ([]datasubject.Link, error) {
	var out []datasubject.Link
	for _, q := range []struct {
		where   string
		authors []string
	}{
		{"m.author_id IN (%s)", s.Authors()},
		{"m.author_id IN (%s) AND " + fromTelegram, s.Handles},
	} {
		for b := range slices.Chunk(q.authors, reachBatch) {
			found, err := r.messagesWhere(ctx, q.where, b, messageID)
			if err != nil {
				return nil, fmt.Errorf("subjectstore: messages the subject wrote: %w", r.d.mapErr(err))
			}
			for _, l := range found {
				l.Exclusivity = exclusivity
				out = append(out, l)
			}
		}
	}
	return out, nil
}

func (r *Repository) messagesWhere(ctx context.Context, where string, authors []string, messageID string) (out []datasubject.Link, err error) {
	a := &args{}
	where = fmt.Sprintf(where, in(a, authors))
	if messageID != "" {
		where += fmt.Sprintf(" AND m.id = $%d", a.add(messageID))
	}
	rows, err := r.q().QueryContext(ctx, `SELECT m.id, COALESCE(t.project_id, '') FROM task_messages m
		LEFT JOIN tasks t ON t.id = m.task_id WHERE `+where+` ORDER BY m.created_at, m.id`, a.v...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		l := datasubject.Link{Table: datasubject.TableTaskMessages}
		if err := rows.Scan(&l.RowID, &l.ProjectID); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// UnattributedMessages counts, in the whole installation, the messages of
// people that cannot be given to a person: without an author or with a key that
// is not stored, so it belongs to no account; and with a bare name that does not
// count as the subject's.
func (r *Repository) UnattributedMessages(ctx context.Context, subjectID string) (noAuthor, nameOnly int, err error) {
	s, err := r.asAuthor(ctx, subjectID)
	if err != nil {
		return 0, 0, err
	}
	a := &args{}
	kind := a.add(persistence.TaskMessageAuthorOperator)
	mine := in(a, append(s.Handles, "")) // never empty: NOT IN (NULL) matches nothing
	err = r.db.QueryRowContext(ctx, fmt.Sprintf(`SELECT
		COALESCE(SUM(CASE WHEN COALESCE(m.author_id, '') = '' OR m.author_id LIKE 'api_key_sha256:%%' AND NOT EXISTS
			(SELECT 1 FROM api_keys k WHERE 'api_key_sha256:' || substr(k.key_hash, 1, 16) = m.author_id) THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN m.author_id <> '' AND m.author_id NOT LIKE '%%:%%' AND m.author_id NOT LIKE 'removed-participant-%%'
			AND NOT (m.author_id IN (%s) AND `+fromTelegram+`) THEN 1 ELSE 0 END), 0)
		FROM task_messages m WHERE m.author_kind = $%d`, mine, kind), a.v...).Scan(&noAuthor, &nameOnly)
	if err != nil {
		return 0, 0, fmt.Errorf("subjectstore: messages without a known author: %w", r.d.mapErr(err))
	}
	return noAuthor, nameOnly, nil
}
