package persistence

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

// The GDPR §5.1 free-text backstop (GitHub #345): find stored memory chunks
// whose text contains a data subject's name, for the console resolution page to
// present as CANDIDATES for human confirmation — never as links.
//
// It searches what is STORED, not what recall would serve: recall is
// project-scoped, ranked, truncated and filters refuted, superseded, unpublished
// and expired rows, every one of which an erasure must still reach. It never
// searches a chunk under an active Art 18 restriction: the shared predicate
// (ChunkNotRestrictedSQL) is in the WHERE, so restricted text is not read.
//
// One statement for both drivers: $n placeholders, LOWER … LIKE … ESCAPE, no
// driver-specific function (SQLite folds ASCII case only; Postgres folds
// Unicode).
//
// see LLD § https://docs.vornik.io §4.17

// SubjectTextQuery is one search term for one subject.
type SubjectTextQuery struct {
	// SubjectID is the subject the page resolves; it decides LinkedHereSource
	// and which links count as OTHER subjects.
	SubjectID string
	// Term is matched case-insensitively as a literal substring; LIKE
	// wildcards in it are escaped. A blank term is refused.
	Term string
	// ProjectID narrows to one project; empty searches every project.
	ProjectID string
	// ChunkID narrows to one chunk — the write-time re-check of a confirm.
	ChunkID string
	// Table is the table searched (GitHub #477, design §4.25): "" or
	// TextTableMemoryChunks, TextTableChatAuditLog or TextTableTaskMessages.
	// Any other value is refused.
	Table string
	// RowID narrows to one row of Table, the re-check of a confirm; for
	// chunks ChunkID does the same.
	RowID string
	// Limit caps the rows the statement returns, literally; <= 0 means 50. The
	// console handler passes its render cap + 1 so the extra row signals
	// "more matches exist" (design §4.17.2).
	Limit int
}

// SubjectTextMention is one matching chunk.
type SubjectTextMention struct {
	// Table and RowID name the row (GitHub #477); for a chunk RowID equals
	// ChunkID.
	Table     string
	RowID     string
	ChunkID   string
	ProjectID string
	// Content is the whole chunk, for the daemon to cut a bounded snippet
	// from. Callers must never render or export it whole.
	Content string
	// CreatedAt is the stored timestamp as text (the drivers store it
	// differently; it is display-only).
	CreatedAt string
	// LinkedHereSource is the source of THIS subject's existing link to the
	// chunk, or "" when there is none.
	LinkedHereSource string
	// OtherSubjects is how many other subjects are linked to the chunk.
	OtherSubjects int
}

// SubjectTextSearch is the free-text candidate search.
type SubjectTextSearch interface {
	FindMentions(ctx context.Context, q SubjectTextQuery) ([]SubjectTextMention, error)
}

// ErrBlankSearchTerm is returned for an empty term: under LIKE it would match
// every row, which is a dump, not a search.
var ErrBlankSearchTerm = errors.New("subject text search: blank search term")

const subjectTextDefaultLimit = 50

// The tables the free-text backstop reads (design §4.17, §4.25). Each is a
// data_subject_links.table_name.
const (
	TextTableMemoryChunks       = "project_memory_chunks"
	TextTableChatAuditLog       = "chat_audit_log"
	TextTableTaskMessages       = "task_messages"
	TextTableExtractedDocuments = "extracted_documents"
)

// ErrUnsearchedTable is returned for a table the backstop does not search.
var ErrUnsearchedTable = errors.New("subject text search: the backstop does not search this table")

// SQLSubjectTextSearch is the production SubjectTextSearch over the daemon's
// handle, on either driver.
type SQLSubjectTextSearch struct{ db DBTX }

// NewSQLSubjectTextSearch builds the search.
func NewSQLSubjectTextSearch(db DBTX) *SQLSubjectTextSearch { return &SQLSubjectTextSearch{db: db} }

var _ SubjectTextSearch = (*SQLSubjectTextSearch)(nil)

// linkColumnsSQL is the subject's own link source and the count of other
// subjects' links for the row idExpr of table (a code constant): both read
// the row's OWN table, since ids of different tables can collide (review
// 691f F2).
func linkColumnsSQL(table, idExpr string) string {
	return `COALESCE((SELECT h.source FROM data_subject_links h
                  WHERE h.subject_id = $1 AND h.table_name = '` + table + `'
                    AND h.row_id = ` + idExpr + `), ''),
       (SELECT COUNT(DISTINCT o.subject_id) FROM data_subject_links o
         WHERE o.table_name = '` + table + `' AND o.row_id = ` + idExpr + `
           AND o.subject_id <> $1)`
}

// subjectTextLike is the case-insensitive literal match of a text column
// against $2.
func subjectTextLike(col string) string {
	return "LOWER(" + col + ") LIKE '%' || LOWER(CAST($2 AS TEXT)) || '%' ESCAPE '\\'"
}

// subjectTextSearchFor is one table's statement. Every statement selects
// id, project, two text columns (the second "" when the table has one),
// the time as text and the two link columns, and carries the table's
// restriction predicate in the WHERE (design §4.25.2 items 1 and 2).
func subjectTextSearchFor(table string) string {
	switch table {
	case TextTableChatAuditLog:
		return `
SELECT a.id, a.project_id, a.user_message, a.response || ' ' || a.tool_calls_json, CAST(a.ts AS TEXT),
       ` + linkColumnsSQL(table, "a.id") + `
  FROM chat_audit_log a
 WHERE (` + subjectTextLike("a.user_message") + ` OR ` + subjectTextLike("a.response") + `
        OR ` + subjectTextLike("a.tool_calls_json") + ` OR REPLACE(LOWER(a.tool_calls_json), '\\', '\') LIKE '%' || CAST($6 AS TEXT) || '%' ESCAPE '\')
   AND (CAST($3 AS TEXT) = '' OR a.project_id = CAST($3 AS TEXT))
   AND (CAST($4 AS TEXT) = '' OR a.id = CAST($4 AS TEXT))
   AND ` + LinkedRowNotRestrictedSQL(table, "a.id") + `
 ORDER BY a.ts DESC, a.id
 LIMIT $5`
	case TextTableTaskMessages:
		return `
SELECT m.id, t.project_id, m.content, '', CAST(m.created_at AS TEXT),
       ` + linkColumnsSQL(table, "m.id") + `
  FROM task_messages m JOIN tasks t ON t.id = m.task_id
 WHERE ` + subjectTextLike("m.content") + `
   AND (CAST($3 AS TEXT) = '' OR t.project_id = CAST($3 AS TEXT))
   AND (CAST($4 AS TEXT) = '' OR m.id = CAST($4 AS TEXT))
   AND ` + LinkedRowNotRestrictedSQL(table, "m.id") + `
 ORDER BY m.created_at DESC, m.id
 LIMIT $5`
	case LinkedTableOperatorProfile:
		// A profile belongs to no project: a project-scoped search leaves
		// profiles out (GitHub #990, GDPR design §4.28.2 item 3). The
		// structured column is searched as JSON text, so a field name can
		// match; the caller's result says so.
		return `
SELECT p.operator_id, '', p.notes, CAST(p.structured AS TEXT), CAST(p.updated_at AS TEXT),
       ` + linkColumnsSQL(table, "p.operator_id") + `
  FROM operator_profile p
 WHERE (` + subjectTextLike("p.notes") + ` OR ` + subjectTextLike("CAST(p.structured AS TEXT)") + `)
   AND CAST($3 AS TEXT) = ''
   AND (CAST($4 AS TEXT) = '' OR p.operator_id = CAST($4 AS TEXT))
   AND ` + LinkedRowNotRestrictedSQL(table, "p.operator_id") + `
 ORDER BY p.updated_at DESC, p.operator_id
 LIMIT $5`
	case LinkedTableChannelSessions:
		// Postgres only: SQLite has no channel_sessions table, and the console
		// that searches is wired on Postgres only (GitHub #990, §4.28.2 item 2).
		// The row id is "<kind>/<session_id>", the linkable form.
		return `
SELECT s.kind || '/' || s.session_id, COALESCE(s.active_project, ''), CAST(s.history AS TEXT), '',
       CAST(s.updated_at AS TEXT),
       ` + linkColumnsSQL(table, "(s.kind || '/' || s.session_id)") + `
  FROM channel_sessions s
 WHERE ` + subjectTextLike("CAST(s.history AS TEXT)") + `
   AND (CAST($3 AS TEXT) = '' OR s.active_project = CAST($3 AS TEXT))
   AND (CAST($4 AS TEXT) = '' OR s.kind || '/' || s.session_id = CAST($4 AS TEXT))
   AND ` + LinkedRowNotRestrictedSQL(table, "(s.kind || '/' || s.session_id)") + `
 ORDER BY s.updated_at DESC, s.kind, s.session_id
 LIMIT $5`
	case TextTableMemoryChunks:
	default:
		// Unreachable through FindMentions, which refuses other tables first;
		// a new caller must not silently get the chunk statement (review 7e92 F3).
		panic("subjectTextSearchFor: the backstop does not search " + table)
	}
	return `
SELECT c.id, c.project_id, c.content, '', CAST(c.created_at AS TEXT),
       ` + linkColumnsSQL(TextTableMemoryChunks, "c.id") + `
  FROM project_memory_chunks c
 WHERE ` + subjectTextLike("c.content") + `
   AND (CAST($3 AS TEXT) = '' OR c.project_id = CAST($3 AS TEXT))
   AND (CAST($4 AS TEXT) = '' OR c.id = CAST($4 AS TEXT))
   AND ` + ChunkNotRestrictedSQL("c.id") + `
 ORDER BY c.created_at DESC, c.id
 LIMIT $5`
}

// escapeLikeTerm makes a user-supplied term literal inside a LIKE pattern
// (paired with ESCAPE '\'): without it "%" or "_" would match nearly every row.
// It runs in Go BEFORE the SQL applies LOWER, which is safe because the three
// escaped characters are ASCII and LOWER leaves them unchanged — do not move
// the escaping into SQL.
func escapeLikeTerm(s string) string { return EscapeLike(s) }

// jsonEscapedTerm is the term as a model that escapes non-ASCII letters
// writes it in a tool call's arguments ("zo\u00eb"), in lower case. The
// arguments are JSON inside JSON, so the stored text doubles the backslash;
// the statement reads two as one.
func jsonEscapedTerm(term string) string {
	var b strings.Builder
	for _, r := range utf16.Encode([]rune(strings.ToLower(term))) {
		if r < 0x80 {
			b.WriteByte(byte(r))
		} else {
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

var jsonRuneEscapes = regexp.MustCompile(`(?i)(?:\\+u[0-9a-f]{4})+`)

// unescapeJSONRunes makes escaped letters readable, for the snippet.
func unescapeJSONRunes(s string) string {
	return jsonRuneEscapes.ReplaceAllStringFunc(s, func(m string) string {
		var units []uint16
		for _, h := range strings.FieldsFunc(strings.ToLower(m), func(r rune) bool { return r == '\\' || r == 'u' }) {
			u, err := strconv.ParseUint(h, 16, 16)
			if err != nil {
				return m
			}
			units = append(units, uint16(u))
		}
		return string(utf16.Decode(units))
	})
}

// FindMentions implements SubjectTextSearch.
func (s *SQLSubjectTextSearch) FindMentions(ctx context.Context, q SubjectTextQuery) ([]SubjectTextMention, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("subject text search: no database handle")
	}
	term := strings.TrimSpace(q.Term)
	if term == "" {
		return nil, ErrBlankSearchTerm
	}
	limit := q.Limit
	if limit <= 0 {
		limit = subjectTextDefaultLimit
	}
	table, rowID := q.Table, q.RowID
	switch table {
	case "", TextTableMemoryChunks:
		table = TextTableMemoryChunks
		if rowID == "" {
			rowID = q.ChunkID
		}
	case TextTableChatAuditLog, TextTableTaskMessages, LinkedTableOperatorProfile, LinkedTableChannelSessions:
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsearchedTable, q.Table)
	}
	args := []any{q.SubjectID, escapeLikeTerm(term), q.ProjectID, rowID, limit}
	if table == TextTableChatAuditLog {
		args = append(args, escapeLikeTerm(jsonEscapedTerm(term)))
	}
	rows, err := s.db.QueryContext(ctx, subjectTextSearchFor(table), args...)
	if err != nil {
		return nil, fmt.Errorf("subject text search: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []SubjectTextMention
	for rows.Next() {
		var m SubjectTextMention
		var second string
		if err := rows.Scan(&m.RowID, &m.ProjectID, &m.Content, &second, &m.CreatedAt,
			&m.LinkedHereSource, &m.OtherSubjects); err != nil {
			return nil, fmt.Errorf("subject text search: scan: %w", err)
		}
		m.Table = table
		if table == TextTableMemoryChunks {
			m.ChunkID = m.RowID
		}
		// A chat turn has two text columns; the snippet comes from the one the
		// term is in (the SQL OR cannot say which, review 691f F5).
		if second != "" && !strings.Contains(strings.ToLower(m.Content), strings.ToLower(term)) {
			m.Content = second
			if table == TextTableChatAuditLog && !strings.Contains(strings.ToLower(second), strings.ToLower(term)) {
				m.Content = unescapeJSONRunes(second)
			}
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("subject text search: %w", err)
	}
	return out, nil
}

// --- extracted documents (GitHub #477, design §4.25.2 item 3) ---------------

// SubjectDocumentQuery lists the extracted documents a subject search may
// read.
type SubjectDocumentQuery struct {
	SubjectID string
	// ProjectID narrows to one project; empty is every project.
	ProjectID string
	// DocumentID narrows to one document, the re-check of a confirm.
	DocumentID string
	// Limit caps the rows; <= 0 means 200, the scan's bound.
	Limit int
}

// SubjectDocument is one extracted document the scan may read. Its text is
// in section files under StoragePath, not in the database.
type SubjectDocument struct {
	ID, ProjectID, StoragePath string
	// Outline is outline_blob as text: the section list.
	Outline          string
	TotalTextBytes   int64
	ExtractedAt      string
	LinkedHereSource string
	OtherSubjects    int
}

// SubjectDocumentList is the SQL half of the document scan: usable
// extracted documents not under an active restriction, newest first, and
// how many are in scope, so the page can say how many it did not read.
type SubjectDocumentList interface {
	ListDocuments(ctx context.Context, q SubjectDocumentQuery) ([]SubjectDocument, int, error)
}

var _ SubjectDocumentList = (*SQLSubjectTextSearch)(nil)

// subjectDocumentScope is the documents in scope: usable, of the project
// (placeholder project) and, when set, the one document (placeholder doc),
// not under an active restriction.
func subjectDocumentScope(project, doc string) string {
	return `
  FROM extracted_documents d
 WHERE d.status = 'OK'
   AND (CAST(` + project + ` AS TEXT) = '' OR d.project_id = CAST(` + project + ` AS TEXT))
   AND (CAST(` + doc + ` AS TEXT) = '' OR d.id = CAST(` + doc + ` AS TEXT))
   AND ` + LinkedRowNotRestrictedSQL(TextTableExtractedDocuments, "d.id")
}

// ListDocuments implements SubjectDocumentList.
func (s *SQLSubjectTextSearch) ListDocuments(ctx context.Context, q SubjectDocumentQuery) ([]SubjectDocument, int, error) {
	if s == nil || s.db == nil {
		return nil, 0, fmt.Errorf("subject document list: no database handle")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	var inScope int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+subjectDocumentScope("$1", "$2"),
		q.ProjectID, q.DocumentID).Scan(&inScope); err != nil {
		return nil, 0, fmt.Errorf("subject document list: count: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT d.id, d.project_id, d.storage_path, CAST(d.outline_blob AS TEXT), d.total_text_bytes, CAST(d.extracted_at AS TEXT),
       `+linkColumnsSQL(TextTableExtractedDocuments, "d.id")+subjectDocumentScope("$2", "$3")+`
 ORDER BY d.extracted_at DESC, d.id
 LIMIT $4`, q.SubjectID, q.ProjectID, q.DocumentID, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("subject document list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []SubjectDocument
	for rows.Next() {
		var d SubjectDocument
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.StoragePath, &d.Outline, &d.TotalTextBytes, &d.ExtractedAt,
			&d.LinkedHereSource, &d.OtherSubjects); err != nil {
			return nil, 0, fmt.Errorf("subject document list: scan: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("subject document list: %w", err)
	}
	return out, inScope, nil
}

// --- the audit tables a link cannot name (GitHub #990, design §4.28.2 item 4)

// The two unlinkable surfaces the backstop lists, by the label it shows.
const (
	UnlinkableRecallQueries     = "memory_retrieval_audit"
	UnlinkableAutonomyDecisions = "autonomy_evaluations"
)

// UnlinkableMention is a row of an audit table whose text contains a searched
// name. It is listed for the operator, never linked: each row records one
// system action and is purged after the audit window.
type UnlinkableMention struct {
	Table     string
	RowID     string
	ProjectID string
}

// unlinkableStatements is each audit table's listing: the term is $1 (bound,
// LIKE-escaped in Go), the project $2, the limit $3.
var unlinkableStatements = []struct{ table, sql string }{
	{UnlinkableRecallQueries, `SELECT id, project_id FROM memory_retrieval_audit
 WHERE LOWER(query) LIKE '%' || LOWER(CAST($1 AS TEXT)) || '%' ESCAPE '\'
   AND (CAST($2 AS TEXT) = '' OR project_id = CAST($2 AS TEXT))
 ORDER BY retrieved_at DESC, id LIMIT $3`},
	{UnlinkableAutonomyDecisions, `SELECT id, project_id FROM autonomy_evaluations
 WHERE LOWER(reason) LIKE '%' || LOWER(CAST($1 AS TEXT)) || '%' ESCAPE '\'
   AND (CAST($2 AS TEXT) = '' OR project_id = CAST($2 AS TEXT))
 ORDER BY created_at DESC, id LIMIT $3`},
}

// FindUnlinkableMentions lists, per audit table, up to limit rows whose text
// contains term (both drivers).
func (s *SQLSubjectTextSearch) FindUnlinkableMentions(ctx context.Context, term, projectID string, limit int) ([]UnlinkableMention, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("subject text search: no database handle")
	}
	term = strings.TrimSpace(term)
	if term == "" {
		return nil, ErrBlankSearchTerm
	}
	if limit <= 0 {
		limit = subjectTextDefaultLimit
	}
	var out []UnlinkableMention
	for _, st := range unlinkableStatements {
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, st.sql, escapeLikeTerm(term), projectID, limit)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				m := UnlinkableMention{Table: st.table}
				if err := rows.Scan(&m.RowID, &m.ProjectID); err != nil {
					return err
				}
				out = append(out, m)
			}
			return rows.Err()
		}(); err != nil {
			return nil, fmt.Errorf("subject text search: %s: %w", st.table, err)
		}
	}
	return out, nil
}
