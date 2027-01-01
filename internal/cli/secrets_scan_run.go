package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
)

// How a `secrets scan-history` run goes over its stores and how it ends
// (GitHub #1451; secret-leak phase 3 design, the section of that number). A run
// that stops early ends as a complete one does: audit row, counts, exit code.

// progressEvery is the time between two progress lines of one table.
const progressEvery = 10 * time.Second

// scanProgress writes how far a run is, table by table. It is given counts
// only, so it cannot print a value. A nil *scanProgress writes nothing.
type scanProgress struct {
	out  io.Writer
	next time.Time
}

func (p *scanProgress) started(table string) {
	if p == nil {
		return
	}
	p.next = time.Now().Add(progressEvery)
	_, _ = fmt.Fprintf(p.out, "%s: scanning\n", table)
}

func (p *scanProgress) scanned(table string, rows int) {
	if p.due() {
		_, _ = fmt.Fprintf(p.out, "%s: %d row(s) scanned so far\n", table, rows)
	}
}

func (p *scanProgress) redacted(table string, rows, of int) {
	if p.due() {
		_, _ = fmt.Fprintf(p.out, "%s: %d of %d row(s) redacted so far\n", table, rows, of)
	}
}

func (p *scanProgress) ended(table string, r scanHistoryResult, err error) {
	if p == nil {
		return
	}
	how := "done"
	if err != nil {
		how = "STOPPED"
	}
	_, _ = fmt.Fprintf(p.out, "%s: %s, %d row(s) scanned, %d matched, %d redacted\n",
		table, how, r.RowsScanned, r.RowsMatched, r.RowsRedacted)
}

func (p *scanProgress) due() bool {
	if p == nil {
		return false
	}
	now := time.Now()
	if now.Before(p.next) {
		return false
	}
	p.next = now.Add(progressEvery)
	return true
}

// redactRows rewrites the queued rows of one table, one after the other. A stop
// is obeyed between rows: one runs on a context the stop does not cancel, so a
// row is never rewritten without its record. one reports whether the row was
// rewritten, which can be true beside an error (the record failed).
func redactRows[T any](ctx context.Context, env scanEnv, table string, res *scanHistoryResult, hits []T, one func(context.Context, T) (bool, error)) error {
	rowCtx := context.WithoutCancel(ctx)
	for _, h := range hits {
		if err := ctx.Err(); err != nil {
			return err
		}
		rewritten, err := one(rowCtx, h)
		if rewritten {
			res.RowsRedacted++
		}
		if err != nil {
			return err
		}
		env.progress.redacted(table, res.RowsRedacted, len(hits))
	}
	return nil
}

// scanHistoryRun is one invocation: what to scan, and where to report.
type scanHistoryRun struct {
	env      scanEnv
	admin    persistence.AdminAuditRepository
	detector secrets.Detector
	sel      ruleSelection
	project  string
	since    time.Time
	apply    bool
	sampleN  int
	asJSON   bool
	out      io.Writer
}

// scanHistoryOutcome is what a run did, and how it ended.
type scanHistoryOutcome struct {
	total   scanHistoryResult
	targets []scanTargetResult
	// The rest is set when the run stopped early.
	err        error
	stoppedBy  string // "signal" or "error"
	stoppedIn  string
	notScanned []string
}

type scanTarget struct {
	table string
	scan  func(context.Context) (scanHistoryResult, error)
}

// scanTargets lists the stores in order: tool_audit_log first because it is the
// oldest and largest; the two content-addressed prompt stores last, since
// re-keying a body is the only operation here that moves rows rather than
// rewriting them (2026-09-04-chat-audit-retention-and-redaction-design.md §5.1).
func (r scanHistoryRun) scanTargets() []scanTarget {
	targets := []scanTarget{
		{"tool_audit_log", func(ctx context.Context) (scanHistoryResult, error) {
			return scanToolAuditHistory(ctx, r.env, r.detector, r.project, r.since, r.apply, r.sel, r.sampleN)
		}},
		{"chat_audit_log", func(ctx context.Context) (scanHistoryResult, error) {
			return scanChatAuditHistory(ctx, r.env, r.detector, r.project, r.since, r.apply, r.sel, r.sampleN)
		}},
		{"task_messages", func(ctx context.Context) (scanHistoryResult, error) {
			return scanTaskMessagesHistory(ctx, r.env, r.detector, r.project, r.since, r.apply, r.sel, r.sampleN)
		}},
		{"execution_step_outcomes", func(ctx context.Context) (scanHistoryResult, error) {
			return scanStepOutcomesHistory(ctx, r.env, r.detector, r.project, r.since, r.apply, r.sel, r.sampleN)
		}},
		{"intent_verdicts", func(ctx context.Context) (scanHistoryResult, error) {
			return scanIntentVerdictsHistory(ctx, r.env, r.detector, r.project, r.since, r.apply, r.sel, r.sampleN)
		}},
	}
	for _, store := range skillScans {
		targets = append(targets, scanTarget{store.table, func(ctx context.Context) (scanHistoryResult, error) {
			return scanSkillsHistory(ctx, r.env, store, r.detector, r.project, r.since, r.sel)
		}})
	}
	for _, store := range contentStores {
		targets = append(targets, scanTarget{store.table, func(ctx context.Context) (scanHistoryResult, error) {
			return scanContentStore(ctx, r.env, store, r.detector, r.since, r.apply, r.sel, r.sampleN)
		}})
	}
	return targets
}

// run scans the stores, records the run and reports it. The error is not nil
// when the run stopped early or could not be recorded.
func (r scanHistoryRun) run(ctx context.Context) error {
	o := r.scan(ctx)
	// Recorded before anything is printed: a closed pipe must not cost the
	// record.
	recordErr := r.record(ctx, o)
	if err := r.report(o); err != nil && o.err == nil && recordErr == nil {
		return fmt.Errorf("print the report: %w", err)
	}
	var stopped error
	if o.err != nil {
		stopped = fmt.Errorf("the scan is INCOMPLETE: it stopped in %s: %w", o.stoppedIn, o.err)
		if o.stoppedBy == "signal" {
			stopped = fmt.Errorf("the scan is INCOMPLETE: it was asked to stop, in %s", o.stoppedIn)
		}
	}
	return errors.Join(stopped, recordErr)
}

func (r scanHistoryRun) scan(ctx context.Context) scanHistoryOutcome {
	var o scanHistoryOutcome
	targets := r.scanTargets()
	for i, t := range targets {
		r.env.progress.started(t.table)
		res, err := t.scan(ctx)
		r.env.progress.ended(t.table, res, err)
		o.targets = append(o.targets, scanTargetResult{table: t.table, result: res})
		if err == nil {
			continue
		}
		o.err, o.stoppedIn, o.stoppedBy = err, t.table, "error"
		if ctx.Err() != nil {
			o.stoppedBy = "signal"
		}
		for _, rest := range targets[i+1:] {
			o.notScanned = append(o.notScanned, rest.table)
		}
		break
	}
	// The totals are the sum over the stores; the per-type counts of the total
	// are tool_audit_log's, as they always were (--json readers use them).
	o.total = o.targets[0].result
	for _, t := range o.targets[1:] {
		o.total.RowsScanned += t.result.RowsScanned
		o.total.RowsMatched += t.result.RowsMatched
		o.total.RowsRedacted += t.result.RowsRedacted
	}
	return o
}

// record writes the admin_audit rows: who read raw historical secrets, over
// what scope, under which rules, and whether the run reached its end. --sample
// is recorded because it reads them too.
func (r scanHistoryRun) record(ctx context.Context, o scanHistoryOutcome) error {
	ctx, cancel := recordContext(ctx)
	defer cancel()
	after := map[string]any{
		"rules": r.sel.spec, "rows_scanned": o.total.RowsScanned, "rows_matched": o.total.RowsMatched,
		"rows_redacted": o.total.RowsRedacted, "complete": o.err == nil,
	}
	if r.project != "" { // the prompt stores hold one copy for all projects
		tables := make([]string, 0, len(contentStores))
		for _, store := range contentStores {
			tables = append(tables, store.table)
		}
		after["every_project"] = tables
	}
	if o.err != nil {
		after["stopped_in"], after["stopped_by"] = o.stoppedIn, o.stoppedBy
	}
	insert := func(action string) error {
		payload, err := json.Marshal(after)
		if err != nil {
			return err
		}
		if err := r.admin.Insert(ctx, &persistence.AdminAuditEntry{
			Principal: cliPrincipal(), Source: "cli", Action: action, Target: r.project, After: string(payload),
		}); err != nil {
			return fmt.Errorf("the admin_audit row FAILED to write (%w); record this by hand: %s by %s, project %q, %s",
				err, action, cliPrincipal(), r.project, payload)
		}
		return nil
	}
	var applyErr, sampleErr error
	if r.apply && (o.total.RowsMatched > 0 || o.err != nil) {
		applyErr = insert("secrets.scan-history.apply")
	}
	if r.sampleN > 0 {
		after["sample"] = r.sampleN
		sampleErr = insert("secrets.scan-history.sample")
	}
	return errors.Join(applyErr, sampleErr)
}

func (r scanHistoryRun) report(o scanHistoryOutcome) error {
	if r.asJSON {
		enc := json.NewEncoder(r.out)
		enc.SetIndent("", "  ")
		out := struct {
			scanHistoryResult
			Incomplete bool                         `json:"incomplete"`
			StoppedIn  string                       `json:"stopped_in,omitempty"`
			StoppedBy  string                       `json:"stopped_by,omitempty"`
			NotScanned []string                     `json:"not_scanned,omitempty"`
			Targets    map[string]scanHistoryResult `json:"targets"`
		}{o.total, o.err != nil, o.stoppedIn, o.stoppedBy, o.notScanned, map[string]scanHistoryResult{}}
		for _, t := range o.targets {
			out.Targets[t.table] = t.result
		}
		return enc.Encode(out)
	}
	for _, t := range o.targets {
		// Every target is printed, INCLUDING the ones with nothing in them: a
		// store that is silently absent from the report is indistinguishable
		// from a store that is clean, which is the confusion this whole seam
		// exists to remove.
		mark := ""
		if t.table == o.stoppedIn {
			mark = " (INCOMPLETE: the run stopped here)"
		}
		_, _ = fmt.Fprintf(r.out, "%s: scanned %d row(s), %d contained secret-shaped value(s), %d redacted%s\n",
			t.table, t.result.RowsScanned, t.result.RowsMatched, t.result.RowsRedacted, mark)
		printColumns(r.out, t.result)
		if t.result.RowsMatched == 0 {
			continue
		}
		if t.result.ReportOnly {
			_, _ = fmt.Fprintf(r.out, "  REPORT ONLY, --apply does not change these (see --help):\n")
			printCounts(r.out, t.result.CountsByType, "")
			for _, line := range t.result.Found {
				_, _ = fmt.Fprintf(r.out, "    %s\n", line)
			}
			continue
		}
		_, _ = fmt.Fprintf(r.out, "  selected (--rules %s):\n", r.sel.spec)
		printCounts(r.out, t.result.SelectedByType, "    none\n")
		if len(t.result.ExcludedByType) > 0 {
			_, _ = fmt.Fprintf(r.out, "  NOT selected (add --rules all to include):\n")
			printCounts(r.out, t.result.ExcludedByType, "")
		}
		if len(t.result.Samples) > 0 {
			_, _ = fmt.Fprintf(r.out, "\n  samples (matched values are never printed; tok= is salted per run):\n")
			for _, line := range t.result.Samples {
				_, _ = fmt.Fprintln(r.out, line)
			}
		}
	}
	for _, table := range o.notScanned {
		_, _ = fmt.Fprintf(r.out, "%s: NOT SCANNED, the run stopped before it\n", table)
	}
	mode := fmt.Sprintf("DRY-RUN (nothing changed; re-run with --apply to redact the %s rules)", r.sel.spec)
	if r.apply {
		mode = fmt.Sprintf("APPLIED (rows redacted under --rules %s)", r.sel.spec)
	}
	if o.err != nil {
		mode = "INCOMPLETE, the counts above are what was done before the stop; " + mode
	}
	_, err := fmt.Fprintf(r.out, "%s\n", mode)
	return err
}
