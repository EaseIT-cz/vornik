package cli

import (
	"context"
	"fmt"
	"time"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/secrets"
)

// intentVerdictColumns are the two columns of intent_verdicts that hold text
// from a call or a model (chat-audit retention and redaction design, amendment
// 2026-12-30, GitHub #1691).
var intentVerdictColumns = []string{"tool_args", "llm_reason"}

// intentVerdictHit is one intent_verdicts row queued for rewrite. A nil field
// is left as it is.
type intentVerdictHit struct {
	id, taskID, projectID string
	args, reason          *string
	counts                map[string]int
}

// scanIntentVerdictsHistory scans (and with apply=true redacts) the safety
// checks of tool calls with the live seam's walk.
func scanIntentVerdictsHistory(ctx context.Context, env scanEnv, detector secrets.Detector, project string, since time.Time, apply bool, sel ruleSelection, sampleN int) (scanHistoryResult, error) {
	res := newTranscriptResult(apply, sel, intentVerdictColumns)
	salt := newRunSalt()
	sampled := map[string]int{}

	q := `SELECT id, COALESCE(task_id, ''), project_id, tool_args, COALESCE(llm_reason, '') FROM intent_verdicts WHERE 1=1`
	args := []any{}
	if project != "" {
		args = append(args, project)
		q += fmt.Sprintf(" AND project_id = $%d", len(args))
	}
	if !since.IsZero() {
		args = append(args, env.bindTime(since))
		q += fmt.Sprintf(" AND created_at >= $%d", len(args))
	}
	q += " ORDER BY created_at ASC, id ASC"

	rows, err := env.db.QueryContext(ctx, q, args...)
	if err != nil {
		return res, fmt.Errorf("query intent_verdicts: %w", err)
	}
	var hits []intentVerdictHit
	func() {
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			h := intentVerdictHit{counts: map[string]int{}}
			var toolArgs, reason string
			if err = rows.Scan(&h.id, &h.taskID, &h.projectID, &toolArgs, &reason); err != nil {
				err = fmt.Errorf("scan intent_verdicts row: %w", err)
				return
			}
			res.RowsScanned++
			env.progress.scanned("intent_verdicts", res.RowsScanned)
			if scanIntentVerdictRow(&res, detector, sel, salt, sampled, sampleN, &h, toolArgs, reason) {
				hits = append(hits, h)
			}
		}
		err = rows.Err()
	}()
	if err != nil {
		return res, err
	}
	if !apply {
		return res, nil
	}
	err = redactRows(ctx, env, "intent_verdicts", &res, hits, env.redactIntentVerdictRow)
	return res, err
}

// scanIntentVerdictRow counts one row and fills h with what to write back. It
// reports whether anything is to be written.
func scanIntentVerdictRow(res *scanHistoryResult, detector secrets.Detector, sel ruleSelection, salt []byte, sampled map[string]int, sampleN int,
	h *intentVerdictHit, toolArgs, reason string) bool {
	newArgs, newReason, argsScan, reasonScan := auditredact.RescanIntentVerdict(detector, sel.selects, toolArgs, reason)
	matched := false
	for _, part := range []struct {
		col, in, out string
		scan         auditredact.Rescan
		set          **string
	}{
		{"tool_args", toolArgs, newArgs, argsScan, &h.args},
		{"llm_reason", reason, newReason, reasonScan, &h.reason},
	} {
		if holdsValue(part.in) {
			res.ExaminedByColumn[part.col]++
		}
		if !part.scan.Matched() {
			continue
		}
		matched = true
		res.MatchedByColumn[part.col]++
		countRescan(res, part.scan)
		addCounts(h.counts, part.scan.Redacted)
		if sampleN > 0 {
			collectSamples(res, salt, sampled, sampleN, sel, h.id, "intent_verdict", part.in, detector.Scan([]byte(part.in)))
		}
		if part.out != part.in {
			*part.set = &part.out
		}
	}
	if matched {
		res.RowsMatched++
	}
	return h.args != nil || h.reason != nil
}

func (e scanEnv) redactIntentVerdictRow(ctx context.Context, h intentVerdictHit) (rewritten bool, err error) {
	if _, err := e.db.ExecContext(ctx, `
		UPDATE intent_verdicts
		   SET tool_args  = COALESCE($1, tool_args),
		       llm_reason = COALESCE($2, llm_reason)
		 WHERE id = $3`,
		nullableCol(h.args), nullableCol(h.reason), h.id); err != nil {
		return false, fmt.Errorf("redact intent_verdicts row %s: %w", h.id, err)
	}
	if err := recordScanEvents(ctx, e, h.projectID, h.taskID, h.counts); err != nil {
		return true, fmt.Errorf("record audit for safety check %s: %w", h.id, err)
	}
	return true, nil
}
