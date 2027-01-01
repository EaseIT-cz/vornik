package cli

import (
	"context"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
)

// The historical half of the redaction seam, for the stores that had only the
// live half. This file holds the two prompt stores.
//
// `secrets scan-history` was written for tool_audit_log and stayed that way
// while three more stores acquired live redaction decorators: step_prompts
// (2026-09-03), chat_system_prompts and chat_audit_log (2026-09-04). Every row
// written before its store was decorated still holds whatever it captured, and
// the step-prompt design SAID this command covered it, which it never did —
// see https://docs.vornik.io
// §4.3 and §5, and the correction in the step-prompt design's §0.2.
//
// Two shapes, and the difference is the whole reason this file exists:
//
//   - chat_audit_log is an ordinary row: redact the text, UPDATE in place. Its
//     scanner, and the task_messages one, live in secrets_scan_transcripts.go
//     (GitHub #414, design §10.2).
//   - chat_system_prompts and step_prompts are CONTENT-ADDRESSED. The hash is
//     the primary key AND what the referrers hold, so redacting a body changes
//     its identity. That is not an UPDATE but a re-key: insert under the new
//     hash, repoint the referrers, delete the old row — all in one transaction
//     per row, because a crash between two of the five repointed step-prompt
//     columns would leave one part of a prompt resolving to redacted bytes and
//     another to raw ones, a state nothing would detect or report.

// contentStore describes a content-addressed prompt store: bodies keyed by the
// sha256 of their own content, referenced by hash from elsewhere.
type contentStore struct {
	// table holds (hash, body).
	table string
	// insert stores the redacted body: $1 the new hash, $2 the body, $3 the old
	// hash. It copies the old row's other columns, so it names every column
	// the table requires (GitHub #1451: step_prompts' part and bytes were
	// missing, and no body there could be redacted).
	insert string
	// repoint rewrites every referring column from the old hash to the new
	// one. ONE statement, whatever the number of columns: a partial repoint
	// must not be a state this code can produce.
	repoint string
	// checkpoint labels the redaction events in secret_redaction_audit.
	checkpoint string
	// hash is the store's OWN identity function. Both are sha256-hex today,
	// but borrowing one store's hasher for another is exactly how a key
	// function drifts from the rows it keys.
	hash func(string) string
}

// contentStores is the closed set. Adding a store means adding its referrers
// here — there is no discovery, deliberately: a referrer this map does not
// know about is one the re-key would silently orphan.
var contentStores = []contentStore{
	{
		table: "chat_system_prompts",
		insert: `INSERT INTO chat_system_prompts (hash, body, created_at)
			SELECT $1, $2, created_at FROM chat_system_prompts WHERE hash = $3 ON CONFLICT (hash) DO NOTHING`,
		repoint:    `UPDATE chat_audit_log SET system_prompt_hash = $1 WHERE system_prompt_hash = $2`,
		checkpoint: secrets.CheckpointToolAudit,
		hash:       persistence.HashChatSystemPrompt,
	},
	{
		table: "step_prompts",
		insert: `INSERT INTO step_prompts (hash, part, body, bytes, created_at)
			SELECT $1, part, $2, octet_length(CAST($2 AS TEXT)), created_at FROM step_prompts WHERE hash = $3 ON CONFLICT (hash) DO NOTHING`,
		// Every column that refers to a text, in ONE statement (design §5.1):
		// separate UPDATEs would make a partial repoint reachable on a crash.
		repoint: `UPDATE execution_step_outcomes SET
			prompt_system_hash = CASE WHEN prompt_system_hash = $2 THEN $1 ELSE prompt_system_hash END,
			prompt_user_hash   = CASE WHEN prompt_user_hash   = $2 THEN $1 ELSE prompt_user_hash   END,
			prompt_tools_hash  = CASE WHEN prompt_tools_hash  = $2 THEN $1 ELSE prompt_tools_hash  END,
			input_hash         = CASE WHEN input_hash         = $2 THEN $1 ELSE input_hash         END,
			result_hash        = CASE WHEN result_hash        = $2 THEN $1 ELSE result_hash        END
			WHERE prompt_system_hash = $2 OR prompt_user_hash = $2 OR prompt_tools_hash = $2
				OR input_hash = $2 OR result_hash = $2`,
		checkpoint: secrets.CheckpointToolAudit,
		hash:       persistence.HashStepPrompt,
	},
}

// contentStoreHit is one prompt body queued for re-keying.
type contentStoreHit struct {
	oldHash, newBody string
	counts           map[string]int
}

// scanContentStore scans (and with apply=true re-keys) the bodies in one
// content-addressed prompt store.
func scanContentStore(ctx context.Context, env scanEnv, store contentStore, detector secrets.Detector, since time.Time, apply bool, sel ruleSelection, sampleN int) (scanHistoryResult, error) {
	res := scanHistoryResult{
		Applied: apply, Rules: sel.spec,
		CountsByType: map[string]int{}, SelectedByType: map[string]int{}, ExcludedByType: map[string]int{},
	}
	salt := newRunSalt()
	sampled := map[string]int{}

	q := fmt.Sprintf(`SELECT hash, body FROM %s WHERE 1=1`, store.table)
	args := []any{}
	if !since.IsZero() {
		args = append(args, env.bindTime(since))
		q += fmt.Sprintf(" AND created_at >= $%d", len(args))
	}
	q += " ORDER BY created_at ASC"

	rows, err := env.db.QueryContext(ctx, q, args...)
	if err != nil {
		return res, fmt.Errorf("query %s: %w", store.table, err)
	}
	var hits []contentStoreHit
	func() {
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var hash, body string
			if err = rows.Scan(&hash, &body); err != nil {
				err = fmt.Errorf("scan %s row: %w", store.table, err)
				return
			}
			res.RowsScanned++
			env.progress.scanned(store.table, res.RowsScanned)
			findings := detector.Scan([]byte(body))
			if len(findings) == 0 {
				continue
			}
			res.RowsMatched++
			countBySelection(&res, sel, findings, nil)
			if sampleN > 0 {
				collectSamples(&res, salt, sampled, sampleN, sel, hash, store.table, body, findings)
			}
			selected := selectFindings(findings, sel)
			if len(selected) == 0 {
				continue
			}
			hits = append(hits, contentStoreHit{
				oldHash: hash,
				newBody: string(secrets.Redact([]byte(body), selected)),
				counts:  secrets.CountByType(selected),
			})
		}
		err = rows.Err()
	}()
	if err != nil {
		return res, err
	}
	if !apply {
		return res, nil
	}
	err = redactRows(ctx, env, store.table, &res, hits, func(ctx context.Context, h contentStoreHit) (bool, error) {
		return rekeyPromptBody(ctx, env, store, h)
	})
	return res, err
}

// rekeyPromptBody replaces one prompt body with its redacted form under the
// hash of the REDACTED bytes, repoints every referrer, and removes the old
// row — atomically.
//
// Ordering inside the transaction is insert → repoint → delete, so that at no
// committed point does a referrer name a body that is not there. The
// transaction is what makes that claim true rather than merely likely: without
// it a crash mid-repoint leaves prompt parts disagreeing about which bytes
// they are, which nothing detects.
//
// Idempotent: a second run scans the redacted body, finds nothing, and never
// reaches here.
func rekeyPromptBody(ctx context.Context, env scanEnv, store contentStore, h contentStoreHit) (rewritten bool, err error) {
	newHash := store.hash(h.newBody)
	if newHash == h.oldHash {
		return false, nil // nothing changed; not reachable via a selected finding, but cheap to assert
	}
	tx, err := env.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("%s: begin re-key: %w", store.table, err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	// INSERT first. A conflict means another body already redacted to exactly
	// these bytes — the row is already there, so this is a hit, not an error,
	// and the repoint below simply points at the existing row.
	if _, err = tx.ExecContext(ctx, store.insert, newHash, h.newBody, h.oldHash); err != nil {
		return false, fmt.Errorf("%s: insert redacted body: %w", store.table, err)
	}
	if _, err = tx.ExecContext(ctx, store.repoint, newHash, h.oldHash); err != nil {
		return false, fmt.Errorf("%s: repoint referrers: %w", store.table, err)
	}
	deleted, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE hash = $1`, store.table), h.oldHash)
	if err != nil {
		return false, fmt.Errorf("%s: delete raw body: %w", store.table, err)
	}
	// Retention, or a second run, removed the row since it was read. Then the
	// INSERT may have copied nothing, and a repoint would lead nowhere.
	if n, nerr := deleted.RowsAffected(); nerr == nil && n == 0 {
		return false, tx.Rollback()
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("%s: commit re-key: %w", store.table, err)
	}

	// The audit trail is written OUTSIDE the transaction on purpose: it is a
	// record of what happened, and a failure to record must not roll back the
	// redaction itself.
	events := make([]persistence.SecretRedactionEvent, 0, len(h.counts))
	for ft, n := range h.counts {
		events = append(events, persistence.SecretRedactionEvent{
			Checkpoint: store.checkpoint, FindingType: ft, Count: n, Source: "scan",
		})
	}
	if aerr := env.audit.Record(ctx, events); aerr != nil {
		return true, fmt.Errorf("%s: record audit for %s: %w", store.table, h.oldHash, aerr)
	}
	return true, nil
}
