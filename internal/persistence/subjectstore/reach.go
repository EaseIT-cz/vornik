package subjectstore

import (
	"context"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/datasubject"
)

// Reach is the received_by section of a subject's reports: the recipients of
// the LLM calls a subject's linked rows could have reached (GDPR data-subject
// rights design §4.24, GitHub #473). Read-only; compute it before an erasure,
// whose deletions remove the links it is traced through.
func (r *Repository) Reach(ctx context.Context, subjectID string) (datasubject.Reach, error) {
	calls, err := r.ReachCalls(ctx, subjectID)
	if err != nil {
		return datasubject.Reach{}, err
	}
	return datasubject.BuildReach(calls), nil
}

// ReachCalls finds the calls by §4.24 item 2's four paths: the linked chat
// turns themselves; every call of a task that holds a linked row; every call
// of an execution that retrieved a linked memory chunk; and every call made
// outside a task in a linked row's project.
func (r *Repository) ReachCalls(ctx context.Context, subjectID string) ([]datasubject.ReachCall, error) {
	links, err := r.LinksWithAuthored(ctx, subjectID, datasubject.SharedRow)
	if err != nil {
		return nil, err
	}
	byTable := map[datasubject.LinkableTable][]string{}
	projects := map[string]bool{}
	for _, l := range links {
		byTable[l.Table] = append(byTable[l.Table], l.RowID)
		if l.ProjectID != "" {
			projects[l.ProjectID] = true
		}
	}
	var out []datasubject.ReachCall
	// add runs q (holding one %s for the IN list) over ids in batches.
	add := func(via, q string, ids []string) error {
		return forBatches(ids, reachBatch, func(in string, args []any) error {
			calls, err := r.reachRows(ctx, via, fmt.Sprintf(q, in), args)
			out = append(out, calls...)
			return err
		})
	}

	// A chat turn's prompt is the turn itself.
	if err := add(datasubject.ViaChatTurn, `SELECT recipient, ts, model, FALSE FROM chat_audit_log WHERE id IN (%s)`, byTable[datasubject.TableChatAuditLog]); err != nil {
		return nil, err
	}

	// The tasks holding a linked row.
	taskIDs, err := r.reachTasks(ctx, byTable)
	if err != nil {
		return nil, err
	}
	if err := add(datasubject.ViaTask, `SELECT recipient, recorded_at, model, cache_hit FROM task_llm_usage WHERE task_id IN (%s)`, taskIDs); err != nil {
		return nil, err
	}

	// The executions that retrieved a linked chunk.
	execs, err := r.reachExecutions(ctx, byTable[datasubject.TableProjectMemoryChunks])
	if err != nil {
		return nil, err
	}
	if err := add(datasubject.ViaRetrievedChunk, `SELECT recipient, recorded_at, model, cache_hit FROM task_llm_usage WHERE execution_id IN (%s)`, execs); err != nil {
		return nil, err
	}

	// Calls outside any task in a linked row's project: no date bound (§4.24).
	if err := add(datasubject.ViaBackground, `SELECT recipient, recorded_at, model, cache_hit FROM task_llm_usage WHERE task_id IS NULL AND project_id IN (%s)`, keys(projects)); err != nil {
		return nil, err
	}
	return out, nil
}

// reachTasks is the set of tasks holding a linked task message, artifact,
// extracted document (through its source artifact) or memory chunk.
func (r *Repository) reachTasks(ctx context.Context, byTable map[datasubject.LinkableTable][]string) ([]string, error) {
	queries := map[datasubject.LinkableTable]string{
		datasubject.TableTaskMessages:        `SELECT task_id FROM task_messages WHERE id IN (%s)`,
		datasubject.TableArtifacts:           `SELECT task_id FROM artifacts WHERE id IN (%s)`,
		datasubject.TableExtractedDocuments:  `SELECT a.task_id FROM extracted_documents d JOIN artifacts a ON a.id = d.source_artifact_id WHERE d.id IN (%s)`,
		datasubject.TableProjectMemoryChunks: `SELECT task_id FROM project_memory_chunks WHERE id IN (%s)`,
	}
	seen := map[string]bool{}
	for table, q := range queries {
		err := forBatches(byTable[table], reachBatch, func(in string, args []any) error {
			vals, err := r.strings(ctx, fmt.Sprintf(q, in), args)
			for _, v := range vals {
				seen[v] = true
			}
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("subjectstore: reach tasks from %s: %w", table, err)
		}
	}
	return keys(seen), nil
}

// reachExecutions is the set of executions whose memory retrievals returned
// a linked chunk. chunk_ids is a text array on PostgreSQL and JSON text on
// SQLite.
func (r *Repository) reachExecutions(ctx context.Context, chunks []string) ([]string, error) {
	// One query per batch of chunks, not per chunk (review ef7c F8).
	contains := `chunk_ids && ARRAY[%s]::text[]`
	if r.d.Name != "postgres" {
		contains = `EXISTS (SELECT 1 FROM json_each(chunk_ids) WHERE value IN (%s))`
	}
	seen := map[string]bool{}
	err := forBatches(chunks, reachBatch, func(in string, args []any) error {
		vals, err := r.strings(ctx, `SELECT execution_id FROM memory_retrieval_audit WHERE execution_id IS NOT NULL AND `+fmt.Sprintf(contains, in), args)
		for _, v := range vals {
			seen[v] = true
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("subjectstore: reach retrievals: %w", err)
	}
	return keys(seen), nil
}

// reachRows reads (recipient, time, model, cache hit) rows as calls.
func (r *Repository) reachRows(ctx context.Context, via, q string, args []any) ([]datasubject.ReachCall, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("subjectstore: reach (%s): %w", via, r.d.mapErr(err))
	}
	defer func() { _ = rows.Close() }()
	var out []datasubject.ReachCall
	for rows.Next() {
		var recipient, model string
		var at, cache any
		if err := rows.Scan(&recipient, &at, &model, &cache); err != nil {
			return nil, err
		}
		out = append(out, datasubject.ReachCall{Recipient: recipient, Via: via, At: linkTime(at), Model: model, CacheHit: truthy(cache)})
	}
	return out, rows.Err()
}

// strings reads one non-empty text column.
func (r *Repository) strings(ctx context.Context, q string, args []any) ([]string, error) {
	rows, err := r.q().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, r.d.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v *string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		if v != nil && *v != "" {
			out = append(out, *v)
		}
	}
	return out, rows.Err()
}

// reachBatch bounds each IN list below the smallest variable limit a driver
// imposes (999 on older SQLite builds), review ef7c F6.
const reachBatch = 500

// forBatches calls f with the placeholders and arguments of each batch of up
// to n ids, numbering every batch from $1. No ids, no call.
func forBatches(ids []string, n int, f func(in string, args []any) error) error {
	for len(ids) > 0 {
		k := n
		if k > len(ids) {
			k = len(ids)
		}
		in, args := inList(ids[:k])
		if err := f(in, args); err != nil {
			return err
		}
		ids = ids[k:]
	}
	return nil
}

// inList renders $1.. placeholders for ids.
func inList(ids []string) (string, []any) {
	ph := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		ph[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	return strings.Join(ph, ", "), args
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// truthy reads a boolean as either driver scans it.
func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case int64:
		return t != 0
	case []byte:
		s := string(t)
		return s == "1" || s == "t" || s == "true"
	case string:
		return t == "1" || t == "t" || t == "true"
	}
	return false
}
