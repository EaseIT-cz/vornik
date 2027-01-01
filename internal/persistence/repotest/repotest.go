// Package repotest provides backend-agnostic test cases for the
// persistence-package repository interfaces. Each Run* function
// takes a repo handle of the relevant interface type and exercises
// the protocol contract — round-trip writes/reads, idempotency,
// filter behaviour, and edge cases that should hold on every
// backend.
//
// The Postgres-side tests at internal/persistence/postgres delegate
// to these functions through small wiring tests; the SQLite-side
// tests at internal/persistence/sqlite do the same. Both backends
// thus prove they implement the SAME contract — a behaviour
// divergence surfaces as a test failure on whichever side drifted.
package repotest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/stepoutcome"
)

// RunTaskWatcherSuite exercises the persistence.TaskWatcherRepository
// contract end to end. The repo passed in must connect to an empty
// task_watchers table — the suite creates and removes rows as it
// runs.
func RunTaskWatcherSuite(t *testing.T, repo persistence.TaskWatcherRepository) {
	t.Helper()
	ctx := context.Background()

	t.Run("Watch_then_GetWatchers_returns_inserted_chat", func(t *testing.T) {
		taskID := uniqueID("task")
		if err := repo.Watch(ctx, taskID, 12345); err != nil {
			t.Fatalf("Watch: %v", err)
		}
		ids, err := repo.GetWatchers(ctx, taskID)
		if err != nil {
			t.Fatalf("GetWatchers: %v", err)
		}
		if len(ids) != 1 || ids[0] != 12345 {
			t.Fatalf("expected [12345], got %v", ids)
		}
	})

	t.Run("Watch_is_idempotent_on_duplicate_pair", func(t *testing.T) {
		taskID := uniqueID("task")
		if err := repo.Watch(ctx, taskID, 7); err != nil {
			t.Fatalf("Watch 1: %v", err)
		}
		if err := repo.Watch(ctx, taskID, 7); err != nil {
			t.Fatalf("Watch 2 (duplicate): %v — must be a no-op", err)
		}
		ids, err := repo.GetWatchers(ctx, taskID)
		if err != nil {
			t.Fatalf("GetWatchers: %v", err)
		}
		if len(ids) != 1 {
			t.Fatalf("duplicate Watch produced %d rows, want 1: %v", len(ids), ids)
		}
	})

	t.Run("WatchedTasks_names_each_task_once_until_removed", func(t *testing.T) {
		taskID := uniqueID("task")
		for _, chat := range []int64{1, 2} {
			if err := repo.Watch(ctx, taskID, chat); err != nil {
				t.Fatalf("Watch: %v", err)
			}
		}
		count := func() (n int) {
			ids, err := repo.WatchedTasks(ctx)
			if err != nil {
				t.Fatalf("WatchedTasks: %v", err)
			}
			for _, id := range ids {
				if id == taskID {
					n++
				}
			}
			return n
		}
		if n := count(); n != 1 {
			t.Fatalf("a task with two watchers is listed %d times, want once", n)
		}
		if err := repo.RemoveWatchers(ctx, taskID); err != nil {
			t.Fatalf("RemoveWatchers: %v", err)
		}
		if n := count(); n != 0 {
			t.Fatalf("still listed %d times after RemoveWatchers", n)
		}
	})

	t.Run("GetWatchers_returns_empty_for_unknown_task", func(t *testing.T) {
		ids, err := repo.GetWatchers(ctx, uniqueID("nope"))
		if err != nil {
			t.Fatalf("GetWatchers: %v", err)
		}
		if len(ids) != 0 {
			t.Fatalf("expected empty slice for unknown task, got %v", ids)
		}
	})

	t.Run("RemoveWatchers_clears_every_row_for_task", func(t *testing.T) {
		taskID := uniqueID("task")
		for _, chat := range []int64{1, 2, 3} {
			if err := repo.Watch(ctx, taskID, chat); err != nil {
				t.Fatalf("Watch %d: %v", chat, err)
			}
		}
		if err := repo.RemoveWatchers(ctx, taskID); err != nil {
			t.Fatalf("RemoveWatchers: %v", err)
		}
		ids, err := repo.GetWatchers(ctx, taskID)
		if err != nil {
			t.Fatalf("GetWatchers: %v", err)
		}
		if len(ids) != 0 {
			t.Fatalf("RemoveWatchers left %d rows, want 0: %v", len(ids), ids)
		}
	})

	t.Run("RemoveWatchers_is_safe_when_no_rows_exist", func(t *testing.T) {
		if err := repo.RemoveWatchers(ctx, uniqueID("ghost")); err != nil {
			t.Fatalf("RemoveWatchers on absent task should succeed, got: %v", err)
		}
	})
}

// RunToolAuditSuite exercises the persistence.ToolAuditRepository
// contract.
func RunToolAuditSuite(t *testing.T, repo persistence.ToolAuditRepository) {
	t.Helper()
	ctx := context.Background()

	// GitHub #261: the adoption panel counts tool calls in its window.
	t.Run("CountSince_counts_the_window_by_project", func(t *testing.T) {
		ac, ok := repo.(persistence.ActivityCounter)
		if !ok {
			t.Fatalf("%T must implement persistence.ActivityCounter (GitHub #261)", repo)
		}
		project := uniqueID("p261")
		base := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
		for i, at := range []time.Time{base.Add(-48 * time.Hour), base, base.Add(time.Minute)} {
			if err := repo.Log(ctx, &persistence.ToolAuditEntry{ID: uniqueID("aud"), ProjectID: project, TaskID: "t261", ExecutionID: "e261", ToolName: "file_read", CreatedAt: at}); err != nil {
				t.Fatalf("log %d: %v", i, err)
			}
		}
		n, err := ac.CountSince(ctx, project, base)
		if err != nil || n != 2 {
			t.Fatalf("CountSince(project, base) = %d, %v; want 2", n, err)
		}
	})

	// GitHub #1598: pages by offset need one order. Rows of the same time came
	// in any order, so a page could repeat a row and leave another out.
	t.Run("List_orders_rows_of_one_time_by_id", func(t *testing.T) {
		project, at := uniqueID("p1598"), time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
		prefix := uniqueID("aud1598")
		for _, n := range []string{"3", "1", "5", "2", "4"} {
			if err := repo.Log(ctx, &persistence.ToolAuditEntry{ID: prefix + n, ProjectID: project, TaskID: "t", ExecutionID: "e", ToolName: "file_read", CreatedAt: at}); err != nil {
				t.Fatal(err)
			}
		}
		got := ""
		for offset := 0; offset < 6; offset += 2 {
			page, err := repo.List(ctx, persistence.ToolAuditFilter{ProjectID: &project, PageSize: 2, Offset: offset})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range page {
				got += strings.TrimPrefix(e.ID, prefix)
			}
		}
		if got != "54321" {
			t.Fatalf("three pages of two show %q, want 54321", got)
		}
	})

	// GitHub #578 B3: the seal pass scrubs a carried credential's old copy out
	// of the audit, exactly, for one execution and tool only. A value holding
	// LIKE wildcards must not match anything else.
	t.Run("ReplaceOutputValue_is_exact_and_scoped", func(t *testing.T) {
		sc, ok := repo.(persistence.ToolAuditValueScrubber)
		if !ok {
			t.Fatalf("%T must implement persistence.ToolAuditValueScrubber", repo)
		}
		exec := uniqueID("exec578")
		mk := func(execID, tool, out string) *persistence.ToolAuditEntry {
			return &persistence.ToolAuditEntry{ID: uniqueID("aud"), ProjectID: "p578", TaskID: "t578", ExecutionID: execID,
				ToolName: tool, ToolOutput: out, CreatedAt: time.Now().UTC()}
		}
		target := mk(exec, "pd", `Password: pw_1% View: x Password: pw_1%`)
		otherTool := mk(exec, "other", `Password: pw_1%`)
		otherExec := mk(uniqueID("exec578"), "pd", `Password: pw_1%`)
		wildcard := mk(exec, "pd", `Password: pwX1Z`)
		for _, e := range []*persistence.ToolAuditEntry{target, otherTool, otherExec, wildcard} {
			if err := repo.Log(ctx, e); err != nil {
				t.Fatalf("Log: %v", err)
			}
		}
		n, err := sc.ReplaceOutputValue(ctx, exec, "pd", "pw_1%", "[REDACTED:carried_credential]")
		if err != nil || n != 1 {
			t.Fatalf("ReplaceOutputValue: n=%d err=%v, want exactly the target row", n, err)
		}
		project := "p578"
		got, err := repo.List(ctx, persistence.ToolAuditFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		want := map[string]string{
			target.ID:    `Password: [REDACTED:carried_credential] View: x Password: [REDACTED:carried_credential]`,
			otherTool.ID: otherTool.ToolOutput,
			otherExec.ID: otherExec.ToolOutput,
			wildcard.ID:  wildcard.ToolOutput,
		}
		for _, e := range got {
			if w, ok := want[e.ID]; ok && e.ToolOutput != w {
				t.Errorf("row %s output = %q, want %q", e.ID, e.ToolOutput, w)
			}
		}
	})

	t.Run("Log_then_List_round_trips_entry", func(t *testing.T) {
		entry := &persistence.ToolAuditEntry{
			ID:          uniqueID("aud"),
			ProjectID:   "proj-a",
			TaskID:      "task-a",
			ExecutionID: "exec-a",
			StepID:      "step-a",
			ToolName:    "shell",
			ToolInput:   `{"cmd":"ls"}`,
			ToolOutput:  "ok",
			DurationMs:  42,
			CreatedAt:   time.Now().UTC().Truncate(time.Millisecond),
		}
		if err := repo.Log(ctx, entry); err != nil {
			t.Fatalf("Log: %v", err)
		}
		project := "proj-a"
		got, err := repo.List(ctx, persistence.ToolAuditFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) == 0 {
			t.Fatalf("expected at least one row")
		}
		var found bool
		for _, e := range got {
			if e.ID == entry.ID {
				found = true
				if e.ToolName != "shell" || e.DurationMs != 42 {
					t.Errorf("round-trip mismatch: %+v", e)
				}
			}
		}
		if !found {
			t.Fatalf("inserted row %s not present in List output", entry.ID)
		}
	})

	// Migration 168: the typed outcome must survive a round trip on BOTH
	// backends. `go test ./...` is SQLite-only, so a Postgres-side column or
	// scan-order mistake would ship undetected — the shape of the break that
	// took EaseIT-cz/vornik CI down on 2026-07-24.
	//
	// Design: https://docs.vornik.io §3.2
	t.Run("Outcome_class_round_trips", func(t *testing.T) {
		failed := &persistence.ToolAuditEntry{
			ID:           uniqueID("aud"),
			ProjectID:    "proj-outcome",
			TaskID:       "task-outcome",
			ExecutionID:  "exec-outcome",
			StepID:       "step-outcome",
			ToolName:     "mcp__atlassian__searchJiraIssuesUsingJql",
			ToolOutput:   "",
			Outcome:      "error",
			OutcomeClass: "auth",
			CreatedAt:    time.Now().UTC().Truncate(time.Millisecond),
		}
		if err := repo.Log(ctx, failed); err != nil {
			t.Fatalf("Log: %v", err)
		}
		project := "proj-outcome"
		got, err := repo.List(ctx, persistence.ToolAuditFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		var seen *persistence.ToolAuditEntry
		for _, e := range got {
			if e.ID == failed.ID {
				seen = e
			}
		}
		if seen == nil {
			t.Fatalf("row %s not returned", failed.ID)
		}
		if seen.Outcome != "error" || seen.OutcomeClass != "auth" {
			t.Errorf("typed outcome lost in round trip: outcome=%q class=%q", seen.Outcome, seen.OutcomeClass)
		}
	})

	// A row written WITHOUT a class must read back as UNKNOWN, never as ok.
	// Reading empty as success would declare every pre-migration call a
	// success — including the ~51 hours of 401s that motivated the column.
	t.Run("Unclassified_row_reads_as_unknown_not_ok", func(t *testing.T) {
		entry := &persistence.ToolAuditEntry{
			ID:          uniqueID("aud"),
			ProjectID:   "proj-unknown",
			TaskID:      "task-unknown",
			ExecutionID: "exec-unknown",
			ToolName:    "shell",
			CreatedAt:   time.Now().UTC().Truncate(time.Millisecond),
		}
		if err := repo.Log(ctx, entry); err != nil {
			t.Fatalf("Log: %v", err)
		}
		project := "proj-unknown"
		got, err := repo.List(ctx, persistence.ToolAuditFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		for _, e := range got {
			if e.ID != entry.ID {
				continue
			}
			if e.Outcome != "" {
				t.Errorf("an unclassified row must read back as \"\" (unknown), got %q", e.Outcome)
			}
			if e.OutcomeClass != "" {
				t.Errorf("an unclassified row must have no class, got %q", e.OutcomeClass)
			}
		}
	})

	// Companion tool-audit design (2026-09-24). recordCompanionToolAudit left
	// ID and CreatedAt unset for four months: the first row took id '' and
	// every later call was absorbed by ON CONFLICT (id); Postgres stored the
	// zero time, and the 30-day retention sweep deleted the one row as year
	// 1. SQLite already defaulted CreatedAt, so no SQLite test saw it. The
	// repository now fills both, on both drivers.
	t.Run("Log_fills_an_empty_id_and_a_zero_time", func(t *testing.T) {
		project := uniqueID("proj-noid")
		before := time.Now().UTC().Add(-time.Minute)
		for i := 0; i < 2; i++ {
			if err := repo.Log(ctx, &persistence.ToolAuditEntry{
				ProjectID: project, TaskID: "companion:akey_x", ExecutionID: uniqueID("compex"),
				ToolName: "mcp__plugin_vornik-companion_vornik__delegate",
			}); err != nil {
				t.Fatalf("Log #%d: %v", i, err)
			}
		}
		got, err := repo.List(ctx, persistence.ToolAuditFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("two id-less writes stored %d rows, want 2 — an empty id collided", len(got))
		}
		if got[0].ID == "" || got[1].ID == "" || got[0].ID == got[1].ID {
			t.Fatalf("ids %q / %q: want two distinct, non-empty generated ids", got[0].ID, got[1].ID)
		}
		for _, e := range got {
			if e.CreatedAt.Before(before) {
				t.Fatalf("created_at %v: a zero time was stored instead of now", e.CreatedAt)
			}
		}
	})

	// The trade the defaulting makes (companion tool-audit design F2): a
	// forgetful caller that re-emits a streamed row WITHOUT its id now writes a
	// second row instead of losing it. Pinned, so the behaviour is a decision.
	t.Run("A_stable_id_then_an_empty_id_re_emission_is_two_rows", func(t *testing.T) {
		project := uniqueID("proj-reemit")
		stable := uniqueID("aud")
		for _, id := range []string{stable, ""} {
			if err := repo.Log(ctx, &persistence.ToolAuditEntry{
				ID: id, ProjectID: project, TaskID: "task-r", ExecutionID: "exec-r", ToolName: "shell",
				CreatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatalf("Log(%q): %v", id, err)
			}
		}
		got, err := repo.List(ctx, persistence.ToolAuditFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("stored %d rows, want 2 — a visible duplicate, not a silent loss", len(got))
		}
	})

	t.Run("Log_is_idempotent_on_duplicate_id", func(t *testing.T) {
		entry := &persistence.ToolAuditEntry{
			ID:          uniqueID("aud"),
			ProjectID:   "proj-b",
			TaskID:      "task-b",
			ExecutionID: "exec-b",
			ToolName:    "fetch",
			CreatedAt:   time.Now().UTC(),
		}
		if err := repo.Log(ctx, entry); err != nil {
			t.Fatalf("Log 1: %v", err)
		}
		if err := repo.Log(ctx, entry); err != nil {
			t.Fatalf("Log 2 (duplicate id): %v — must be a no-op", err)
		}
		project := "proj-b"
		got, _ := repo.List(ctx, persistence.ToolAuditFilter{ProjectID: &project})
		count := 0
		for _, e := range got {
			if e.ID == entry.ID {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("duplicate Log produced %d rows, want 1", count)
		}
	})

	t.Run("CountByTool_groups_by_tool_name", func(t *testing.T) {
		execID := uniqueID("exec")
		for i, name := range []string{"shell", "shell", "fetch"} {
			if err := repo.Log(ctx, &persistence.ToolAuditEntry{
				ID:          uniqueID("aud"),
				ProjectID:   "proj-c",
				TaskID:      "task-c",
				ExecutionID: execID,
				ToolName:    name,
				DurationMs:  int64(i),
				CreatedAt:   time.Now().UTC(),
			}); err != nil {
				t.Fatalf("Log: %v", err)
			}
		}
		counts, err := repo.CountByTool(ctx, execID)
		if err != nil {
			t.Fatalf("CountByTool: %v", err)
		}
		if counts["shell"] != 2 || counts["fetch"] != 1 {
			t.Fatalf("unexpected counts: %+v", counts)
		}
	})

	t.Run("List_filter_by_tool_name_isolates_rows", func(t *testing.T) {
		project := uniqueID("proj")
		taskID := uniqueID("task")
		_ = repo.Log(ctx, &persistence.ToolAuditEntry{
			ID: uniqueID("aud"), ProjectID: project, TaskID: taskID,
			ExecutionID: "e", ToolName: "fetch", CreatedAt: time.Now().UTC(),
		})
		_ = repo.Log(ctx, &persistence.ToolAuditEntry{
			ID: uniqueID("aud"), ProjectID: project, TaskID: taskID,
			ExecutionID: "e", ToolName: "shell", CreatedAt: time.Now().UTC(),
		})
		tool := "fetch"
		got, err := repo.List(ctx, persistence.ToolAuditFilter{
			ProjectID: &project, ToolName: &tool,
		})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 1 || got[0].ToolName != "fetch" {
			t.Fatalf("filter mishit: %+v", got)
		}
	})

	t.Run("ToolLatencyP95ByProjectTool_aggregates_by_project_and_tool", func(t *testing.T) {
		project := uniqueID("proj")
		since := time.Now().UTC().Add(-time.Hour)
		// 5 slow web_fetch calls (1000ms) + 1 fast shell (10ms) in one project.
		for i := 0; i < 5; i++ {
			_ = repo.Log(ctx, &persistence.ToolAuditEntry{
				ID: uniqueID("aud"), ProjectID: project, TaskID: "t", ExecutionID: "e",
				ToolName: "web_fetch", DurationMs: 1000, CreatedAt: time.Now().UTC(),
			})
		}
		_ = repo.Log(ctx, &persistence.ToolAuditEntry{
			ID: uniqueID("aud"), ProjectID: project, TaskID: "t", ExecutionID: "e",
			ToolName: "shell", DurationMs: 10, CreatedAt: time.Now().UTC(),
		})
		stats, err := repo.ToolLatencyP95ByProjectTool(ctx, since)
		if err != nil {
			t.Fatalf("ToolLatencyP95ByProjectTool: %v", err)
		}
		var fetch, shell *persistence.ToolLatencyStat
		for i := range stats {
			if stats[i].ProjectID != project {
				continue
			}
			switch stats[i].ToolName {
			case "web_fetch":
				fetch = &stats[i]
			case "shell":
				shell = &stats[i]
			}
		}
		if fetch == nil || fetch.Count != 5 || fetch.P95Seconds != 1.0 {
			t.Fatalf("web_fetch p95 wrong: %+v", fetch)
		}
		if shell == nil || shell.Count != 1 || shell.P95Seconds != 0.01 {
			t.Fatalf("shell p95 wrong: %+v", shell)
		}
	})
}

// RunRecoveryEventSuite exercises persistence.RecoveryEventRepository against
// any backend (recovery-events-design.md).
func RunRecoveryEventSuite(t *testing.T, repo persistence.RecoveryEventRepository) {
	t.Helper()
	ctx := context.Background()

	t.Run("Record_then_ListRecent_round_trips", func(t *testing.T) {
		ev := &persistence.RecoveryEvent{
			ID: "rcv-1", ProjectID: "p1", TaskID: "t1", ExecutionID: "e1",
			WorkflowID: "dev-pipeline", TerminalID: "checkpoint",
			CreatedAt: time.Now().UTC(),
		}
		if err := repo.Record(ctx, ev); err != nil {
			t.Fatalf("Record: %v", err)
		}
		got, err := repo.ListRecent(ctx, "p1", 10)
		if err != nil {
			t.Fatalf("ListRecent: %v", err)
		}
		if len(got) != 1 || got[0].ID != "rcv-1" || got[0].TerminalID != "checkpoint" {
			t.Fatalf("round-trip mismatch: %+v", got)
		}
	})

	t.Run("Record_is_idempotent_on_duplicate_id", func(t *testing.T) {
		ev := &persistence.RecoveryEvent{ID: "rcv-dup", ProjectID: "p2", TaskID: "t2", ExecutionID: "e2", CreatedAt: time.Now().UTC()}
		if err := repo.Record(ctx, ev); err != nil {
			t.Fatalf("Record 1: %v", err)
		}
		if err := repo.Record(ctx, ev); err != nil {
			t.Fatalf("Record 2 (idempotent): %v", err)
		}
		got, _ := repo.ListRecent(ctx, "p2", 10)
		if len(got) != 1 {
			t.Fatalf("duplicate id should not double-insert: %+v", got)
		}
	})

	t.Run("ListRecent_unknown_project_empty", func(t *testing.T) {
		got, err := repo.ListRecent(ctx, "no-such", 10)
		if err != nil {
			t.Fatalf("ListRecent: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("expected empty, got %+v", got)
		}
	})
}

// RunArtifactSuite exercises the persistence.ArtifactRepository
// contract.
func RunArtifactSuite(t *testing.T, repo persistence.ArtifactRepository) {
	t.Helper()
	ctx := context.Background()

	t.Run("ProducingStep_survives_every_read", func(t *testing.T) {
		hash := uniqueID("hash-step")
		project := uniqueID("project-step")
		a := &persistence.Artifact{ID: uniqueID("art-step"), ProjectID: project, Name: "result.json", ArtifactClass: persistence.ArtifactClassOutput, StoragePath: "step/result.json", ContentHashSHA256: &hash, ProducingStepID: "answer"}
		if err := repo.Create(ctx, a); err != nil {
			t.Fatal(err)
		}
		got, err := repo.Get(ctx, a.ID)
		if err != nil || got.ProducingStepID != "answer" {
			t.Fatalf("Get: %+v %v", got, err)
		}
		got, err = repo.GetByHash(ctx, hash)
		if err != nil || got.ProducingStepID != "answer" {
			t.Fatalf("GetByHash: %+v %v", got, err)
		}
		rows, err := repo.List(ctx, persistence.ArtifactFilter{ProjectID: &project})
		if err != nil || len(rows) != 1 || rows[0].ProducingStepID != "answer" {
			t.Fatalf("List: %+v %v", rows, err)
		}
	})

	t.Run("Create_then_Get_round_trips_artifact", func(t *testing.T) {
		hash := uniqueID("hash")
		size := int64(1024)
		mime := "text/plain"
		a := &persistence.Artifact{
			ID:                uniqueID("art"),
			ProjectID:         "proj-1",
			Name:              "result.txt",
			ArtifactClass:     persistence.ArtifactClassOutput,
			StoragePath:       "tasks/x/result.txt",
			SizeBytes:         &size,
			ContentHashSHA256: &hash,
			MimeType:          &mime,
			CreatedAt:         time.Now().UTC().Truncate(time.Millisecond),
			Origin:            persistence.ArtifactOriginTaskOutput,
			ProducingStepID:   "answer",
		}
		if err := repo.Create(ctx, a); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.Get(ctx, a.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.ID != a.ID || got.Name != a.Name || got.StoragePath != a.StoragePath {
			t.Errorf("round-trip mismatch: %+v vs %+v", got, a)
		}
		if got.SizeBytes == nil || *got.SizeBytes != size {
			t.Errorf("size mismatch: %v", got.SizeBytes)
		}
		if got.Origin != a.Origin {
			t.Errorf("origin round-trip mismatch: got %q, want %q", got.Origin, a.Origin)
		}
		if got.ProducingStepID != a.ProducingStepID {
			t.Errorf("producing step: got %q, want %q", got.ProducingStepID, a.ProducingStepID)
		}
	})

	t.Run("Origin_defaults_to_unknown_when_unset", func(t *testing.T) {
		// Insert an artifact with Origin unset; the repo must write "unknown"
		// (via the default-fill in Create) and return it on Get.
		a := &persistence.Artifact{
			ID:            uniqueID("art"),
			ProjectID:     "proj-1",
			Name:          "legacy.txt",
			ArtifactClass: persistence.ArtifactClassOutput,
			StoragePath:   "tasks/x/legacy.txt",
			CreatedAt:     time.Now().UTC(),
			// Origin intentionally left as zero value.
		}
		if err := repo.Create(ctx, a); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.Get(ctx, a.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Origin != persistence.ArtifactOriginUnknown {
			t.Errorf("Origin = %q, want %q (default fill)", got.Origin, persistence.ArtifactOriginUnknown)
		}
	})

	t.Run("Get_unknown_id_returns_ErrNotFound", func(t *testing.T) {
		_, err := repo.Get(ctx, uniqueID("missing"))
		if err == nil {
			t.Fatal("expected an error for missing id")
		}
		if err.Error() != persistence.ErrNotFound.Error() {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("GetByHash_resolves_dedup_lookup", func(t *testing.T) {
		hash := uniqueID("h")
		a := &persistence.Artifact{
			ID:                uniqueID("art"),
			ProjectID:         "proj-1",
			Name:              "x.txt",
			ArtifactClass:     persistence.ArtifactClassInput,
			StoragePath:       "p",
			ContentHashSHA256: &hash,
			CreatedAt:         time.Now().UTC(),
		}
		if err := repo.Create(ctx, a); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.GetByHash(ctx, hash)
		if err != nil {
			t.Fatalf("GetByHash: %v", err)
		}
		if got.ID != a.ID {
			t.Errorf("GetByHash returned wrong row: %s", got.ID)
		}
	})

	t.Run("List_filter_by_project_isolates_rows", func(t *testing.T) {
		project := uniqueID("proj")
		for i := 0; i < 3; i++ {
			_ = repo.Create(ctx, &persistence.Artifact{
				ID:            uniqueID("art"),
				ProjectID:     project,
				Name:          "n",
				ArtifactClass: persistence.ArtifactClassOutput,
				StoragePath:   "p",
				CreatedAt:     time.Now().UTC().Add(time.Duration(i) * time.Millisecond),
			})
		}
		// One artifact in a different project — must not appear.
		_ = repo.Create(ctx, &persistence.Artifact{
			ID:            uniqueID("art"),
			ProjectID:     "other-project",
			Name:          "n",
			ArtifactClass: persistence.ArtifactClassOutput,
			StoragePath:   "p",
			CreatedAt:     time.Now().UTC(),
		})
		got, err := repo.List(ctx, persistence.ArtifactFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("project filter returned %d rows, want 3", len(got))
		}
	})

	// NOTE: UpdateTaskID isn't covered by the shared suite — its
	// happy path needs a real tasks row to satisfy the FK on
	// artifacts.task_id (Postgres enforces; SQLite has FK off in
	// phase 2). Per-backend tests cover the validation branches
	// (empty IDs) directly. Once a shared seed-helper for tasks
	// exists alongside TaskRepository, the happy path can rejoin
	// this suite.

	t.Run("Delete_removes_artifact", func(t *testing.T) {
		a := &persistence.Artifact{
			ID:            uniqueID("art"),
			ProjectID:     "p",
			Name:          "n",
			ArtifactClass: persistence.ArtifactClassLog,
			StoragePath:   "p",
			CreatedAt:     time.Now().UTC(),
		}
		_ = repo.Create(ctx, a)
		if err := repo.Delete(ctx, a.ID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		_, err := repo.Get(ctx, a.ID)
		if err == nil {
			t.Fatal("expected error after Delete")
		}
	})
}

// uniqueID returns a per-call unique string for safe test IDs.
// Combines a monotonic counter with the wall clock so two calls in
// the same nanosecond (possible under parallel sub-tests) still
// produce distinct IDs.
func uniqueID(prefix string) string {
	n := atomic.AddUint64(&uniqueCounter, 1)
	return fmt.Sprintf("%s-%s-%d", prefix, time.Now().UTC().Format("150405.000000000"), n)
}

var uniqueCounter uint64

// jsonEqual returns true when two byte slices encode the same JSON
// document — ignoring whitespace and key-order differences. Used by
// suites that round-trip through a backend whose JSONB storage
// normalises (postgres) vs preserves verbatim (sqlite).
//
// Returns true for nil/empty inputs on both sides so callers don't
// need a separate "either both empty" branch.
func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	var av, bv any
	if err := json.Unmarshal(a, &av); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &bv); err != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

// RunTaskRepositorySuite exercises the persistence.TaskRepository
// contract: CRUD, status transitions, lease lifecycle, and the
// queries that drive the scheduler's lease pickup. The repo passed
// in must connect to an empty tasks table — cases create + delete
// their own rows via test-unique IDs.
//
// Concurrency assertions are correctness-only: "N leases over M
// tasks yield exactly min(N,M) unique IDs". The wall-clock shape
// of concurrent leasing differs by backend (Postgres parallel via
// SKIP LOCKED; SQLite serial via BEGIN IMMEDIATE) — pinning a
// timing assertion in the shared suite would force divergence, so
// timing-aware tests stay per-backend.
func RunTaskRepositorySuite(t *testing.T, repo persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()

	t.Run("Create_then_Get_round_trips_task", func(t *testing.T) {
		task := newQueuedTask(uniqueID("proj"))
		if err := repo.Create(ctx, task); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.Get(ctx, task.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.ID != task.ID || got.ProjectID != task.ProjectID {
			t.Errorf("round-trip mismatch: %+v vs %+v", got, task)
		}
		if got.Status != persistence.TaskStatusQueued {
			t.Errorf("expected status QUEUED, got %s", got.Status)
		}
	})

	// Regression 2026-07-22: the task_creation_source enum (Postgres) / CHECK
	// (SQLite) was missing SCHEDULED, CHECKPOINT and FORK that the Go model
	// defines, so a scheduled daily-digest reminder (kind=task) failed at insert
	// with "invalid input value for enum task_creation_source: SCHEDULED" every
	// fire and never delivered. Every model-defined creation source must persist
	// on both backends.
	t.Run("Create_persists_all_model_creation_sources", func(t *testing.T) {
		project := uniqueID("proj")
		for _, src := range []persistence.TaskCreationSource{
			persistence.TaskCreationSourceUser,
			persistence.TaskCreationSourceDelegation,
			persistence.TaskCreationSourceAutonomous,
			persistence.TaskCreationSourceRoute,
			persistence.TaskCreationSourceA2A,
			persistence.TaskCreationSourceCompanion,
			persistence.TaskCreationSourceScheduled,
			persistence.TaskCreationSourceCheckpoint,
			persistence.TaskCreationSourceFork,
			persistence.TaskCreationSourceHandover, // #920, migration 265
		} {
			task := newQueuedTask(project)
			task.CreationSource = src
			if err := repo.Create(ctx, task); err != nil {
				t.Fatalf("Create with creation_source=%q must succeed: %v", src, err)
			}
			got, err := repo.Get(ctx, task.ID)
			if err != nil {
				t.Fatalf("Get after create (source=%q): %v", src, err)
			}
			if got.CreationSource != src {
				t.Errorf("creation_source round-trip: got %q want %q", got.CreationSource, src)
			}
		}
	})

	// GitHub #347 (learning-loop design, amendment 2026-10-13): goal_origin is
	// written once, by Create, and no update path may change it. Update
	// rewrites creation_source and payload from the struct, so a column it
	// listed would be forgeable after creation.
	t.Run("GoalOrigin_round_trips_and_is_immutable", func(t *testing.T) {
		project := uniqueID("proj")
		task := newQueuedTask(project)
		task.GoalOrigin = persistence.TaskGoalOriginWebhook
		if err := repo.Create(ctx, task); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.Get(ctx, task.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.GoalOrigin != persistence.TaskGoalOriginWebhook {
			t.Fatalf("goal_origin round-trip: got %q want %q", got.GoalOrigin, persistence.TaskGoalOriginWebhook)
		}
		got.GoalOrigin = persistence.TaskGoalOriginREST
		if err := repo.Update(ctx, got); err != nil {
			t.Fatalf("Update: %v", err)
		}
		got.GoalOrigin = persistence.TaskGoalOriginREST
		if _, err := repo.UpdateIfStatus(ctx, got, []persistence.TaskStatus{got.Status}); err != nil {
			t.Fatalf("UpdateIfStatus: %v", err)
		}
		again, err := repo.Get(ctx, task.ID)
		if err != nil {
			t.Fatalf("Get after update: %v", err)
		}
		if again.GoalOrigin != persistence.TaskGoalOriginWebhook {
			t.Errorf("goal_origin changed after creation: got %q want %q", again.GoalOrigin, persistence.TaskGoalOriginWebhook)
		}
		listed, err := repo.List(ctx, persistence.TaskFilter{IDs: []string{task.ID}})
		if err != nil || len(listed) != 1 || listed[0].GoalOrigin != persistence.TaskGoalOriginWebhook {
			t.Errorf("List must return goal_origin too: %v, %+v", err, listed)
		}

		unset := newQueuedTask(project)
		if err := repo.Create(ctx, unset); err != nil {
			t.Fatalf("Create without origin: %v", err)
		}
		if g, err := repo.Get(ctx, unset.ID); err != nil || g.GoalOrigin != "" {
			t.Errorf("an unset goal_origin must read back empty (NULL): %v, %+v", err, g)
		}
	})

	t.Run("Get_unknown_id_returns_ErrNotFound", func(t *testing.T) {
		_, err := repo.Get(ctx, uniqueID("missing"))
		if err == nil {
			t.Fatal("expected ErrNotFound")
		}
		if err.Error() != persistence.ErrNotFound.Error() {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("GetByIdempotencyKey_resolves_existing_task", func(t *testing.T) {
		project := uniqueID("proj")
		idem := uniqueID("idem")
		task := newQueuedTask(project)
		task.IdempotencyKey = &idem
		if err := repo.Create(ctx, task); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.GetByIdempotencyKey(ctx, project, idem)
		if err != nil {
			t.Fatalf("GetByIdempotencyKey: %v", err)
		}
		if got.ID != task.ID {
			t.Errorf("wrong task returned: %s", got.ID)
		}
	})

	t.Run("List_and_Count_filter_by_project", func(t *testing.T) {
		project := uniqueID("proj")
		for i := 0; i < 3; i++ {
			_ = repo.Create(ctx, newQueuedTask(project))
		}
		// Decoy task in a different project — must not appear.
		_ = repo.Create(ctx, newQueuedTask(uniqueID("other")))

		list, err := repo.List(ctx, persistence.TaskFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(list) != 3 {
			t.Fatalf("List returned %d tasks, want 3", len(list))
		}
		n, err := repo.Count(ctx, persistence.TaskFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("Count: %v", err)
		}
		if n != 3 {
			t.Errorf("Count returned %d, want 3", n)
		}
	})

	t.Run("UpdateStatus_persists_and_TransitionToCancelled_gates", func(t *testing.T) {
		task := newQueuedTask(uniqueID("proj"))
		_ = repo.Create(ctx, task)

		if err := repo.UpdateStatus(ctx, task.ID, persistence.TaskStatusRunning); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}

		// Cancelling a RUNNING task should succeed.
		ok, err := repo.TransitionToCancelled(ctx, task.ID)
		if err != nil {
			t.Fatalf("TransitionToCancelled: %v", err)
		}
		if !ok {
			t.Fatal("TransitionToCancelled returned false on a RUNNING task")
		}
		// A second cancel attempt should be a no-op (already CANCELLED
		// is not in the eligible-from set).
		ok, err = repo.TransitionToCancelled(ctx, task.ID)
		if err != nil {
			t.Fatalf("TransitionToCancelled #2: %v", err)
		}
		if ok {
			t.Fatal("TransitionToCancelled on an already-CANCELLED task should return false")
		}
	})

	// GitHub #303 (2026-10-08): the executor's failure finaliser writes the
	// whole row only while the row is still the run's; a cancel, close or
	// pause that landed first is not overwritten (05-scheduler §4.11,
	// amendment D4).
	allowedRun := []persistence.TaskStatus{persistence.TaskStatusLeased, persistence.TaskStatusRunning}
	t.Run("UpdateIfStatus_refuses_when_status_moved", func(t *testing.T) {
		task := newQueuedTask(uniqueID("proj"))
		if err := repo.Create(ctx, task); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if ok, err := repo.TransitionToCancelled(ctx, task.ID); err != nil || !ok {
			t.Fatalf("TransitionToCancelled: %v %v", ok, err)
		}
		before, err := repo.Get(ctx, task.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		stale := *before
		stale.Status = persistence.TaskStatusFailed
		msg := "boom"
		stale.LastError = &msg
		stale.Attempt = before.Attempt + 2
		ok, err := repo.UpdateIfStatus(ctx, &stale, allowedRun)
		if err != nil || ok {
			t.Fatalf("UpdateIfStatus over a CANCELLED row = %v, %v; want false, nil", ok, err)
		}
		after, err := repo.Get(ctx, task.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if after.Status != persistence.TaskStatusCancelled || after.LastError != nil || after.Attempt != before.Attempt || after.FailedAt != nil {
			t.Fatalf("the refused write changed the row: status %s, last_error %v, attempt %d, failed_at %v",
				after.Status, after.LastError, after.Attempt, after.FailedAt)
		}
	})

	t.Run("UpdateIfStatus_unknown_id_is_false", func(t *testing.T) {
		// A row-shaped task (Postgres validates the enum columns before it
		// matches the WHERE), that was never created.
		missing := newQueuedTask(uniqueID("proj"))
		missing.CreationSource = persistence.TaskCreationSourceCompanion
		ok, err := repo.UpdateIfStatus(ctx, missing, allowedRun)
		if err != nil || ok {
			t.Fatalf("UpdateIfStatus on a missing row = %v, %v; want false, nil", ok, err)
		}
	})

	t.Run("UpdateIfStatus_writes_what_Update_writes", func(t *testing.T) {
		project := uniqueID("proj")
		viaUpdate, viaGuard := newQueuedTask(project), newQueuedTask(project)
		for _, tk := range []*persistence.Task{viaUpdate, viaGuard} {
			if err := repo.Create(ctx, tk); err != nil {
				t.Fatalf("Create: %v", err)
			}
			if err := repo.UpdateStatus(ctx, tk.ID, persistence.TaskStatusRunning); err != nil {
				t.Fatalf("UpdateStatus: %v", err)
			}
		}
		mutate := func(id string) *persistence.Task {
			t.Helper()
			got, err := repo.Get(ctx, id)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			msg, class, budget := "step failed", "TOOL_ERROR", 2.5
			got.Status = persistence.TaskStatusFailed
			got.LastError, got.LastErrorClass, got.BudgetUSD = &msg, &class, &budget
			got.Attempt, got.MaxAttempts, got.Priority = 3, 4, 70
			got.Payload = []byte(`{"k":"v"}`)
			return got
		}
		if err := repo.Update(ctx, mutate(viaUpdate.ID)); err != nil {
			t.Fatalf("Update: %v", err)
		}
		ok, err := repo.UpdateIfStatus(ctx, mutate(viaGuard.ID), allowedRun)
		if err != nil || !ok {
			t.Fatalf("UpdateIfStatus over a RUNNING row = %v, %v; want true, nil", ok, err)
		}
		a, _ := repo.Get(ctx, viaUpdate.ID)
		b, _ := repo.Get(ctx, viaGuard.ID)
		norm := func(x *persistence.Task) persistence.Task {
			c := *x
			c.ID, c.CreatedAt, c.UpdatedAt = "", time.Time{}, time.Time{}
			if c.FailedAt != nil {
				c.FailedAt = &time.Time{}
			}
			return c
		}
		// Everything Get reads back is the same; the guard is the only
		// difference in the statement (failed_at's rule is shared, not read
		// by Get on every driver).
		if na, nb := norm(a), norm(b); !reflect.DeepEqual(na, nb) {
			t.Fatalf("UpdateIfStatus wrote a different row than Update:\n update: %+v\n  guard: %+v", na, nb)
		}
		if b.Status != persistence.TaskStatusFailed || b.LastErrorClass == nil || *b.LastErrorClass != "TOOL_ERROR" || b.Attempt != 3 {
			t.Fatalf("the guarded write did not land: %+v", b)
		}
	})

	// GitHub #1338: the release of a parked task wrote the status its caller
	// had read, over a wake-up that came in between.
	t.Run("ReleaseLease_KeepStatus_gives_back_only_the_lease", func(t *testing.T) {
		for _, tc := range []struct{ row, give, want persistence.TaskStatus }{
			{persistence.TaskStatusWaitingForChildren, persistence.TaskStatusPending, persistence.TaskStatusWaitingForChildren},
			{persistence.TaskStatusQueued, persistence.TaskStatusPending, persistence.TaskStatusQueued},
			{persistence.TaskStatusRunning, persistence.TaskStatusPending, persistence.TaskStatusPending},
			{persistence.TaskStatusLeased, persistence.TaskStatusPending, persistence.TaskStatusPending},
			{persistence.TaskStatusPaused, persistence.TaskStatusRunning, persistence.TaskStatusPaused},
			{persistence.TaskStatusRunning, persistence.TaskStatusRunning, persistence.TaskStatusRunning}, // GitHub #1560
		} {
			project := uniqueID("proj")
			_ = repo.Create(ctx, newQueuedTask(project))
			task, err := repo.LeaseTask(ctx, persistence.LeaseOptions{ProjectID: project, LeaseHolder: "h", LeaseDurationSeconds: 300})
			if err != nil {
				t.Fatalf("LeaseTask: %v", err)
			}
			msg, class := "child task(s) failed", "CHILD_FAILED"
			if moved, err := repo.TransitionConditional(ctx, task.ID, []persistence.TaskStatus{persistence.TaskStatusLeased}, tc.row,
				persistence.TransitionOpts{LastError: &msg, LastErrorClass: &class}); err != nil || !moved {
				t.Fatalf("to %s: %v %v", tc.row, moved, err)
			}
			err = repo.ReleaseLease(ctx, task.ID, *task.LeaseID, tc.give, persistence.ReleaseOptions{KeepStatus: true})
			if err != nil {
				t.Fatalf("release in %s: %v", tc.row, err)
			}
			got, err := repo.Get(ctx, task.ID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.Status != tc.want || got.LeaseID != nil || got.LastError == nil || *got.LastError != msg ||
				got.LastErrorClass == nil || *got.LastErrorClass != class {
				t.Errorf("released in %s: %+v", tc.row, got)
			}
		}
	})

	// Permanent-failure design, amendment 2026-10-03: the scheduler's terminal
	// release passes an empty class when the executor already stamped a precise
	// one, and ReleaseLease turned that empty class into NULL on both drivers,
	// so REACH_NOT_APPROVED vanished from the row. KeepErrorClass keeps it;
	// without the flag an empty class still clears (a retry must not inherit
	// an earlier attempt's class).
	t.Run("ReleaseLease_KeepErrorClass_keeps_the_stored_class", func(t *testing.T) {
		const stamped = "REACH_NOT_APPROVED"
		leaseAndStamp := func(project string) *persistence.Task {
			t.Helper()
			_ = repo.Create(ctx, newQueuedTask(project))
			first, err := repo.LeaseTask(ctx, persistence.LeaseOptions{ProjectID: project, LeaseHolder: "h", LeaseDurationSeconds: 300})
			if err != nil {
				t.Fatalf("LeaseTask: %v", err)
			}
			if err := repo.ReleaseLease(ctx, first.ID, *first.LeaseID, persistence.TaskStatusQueued,
				persistence.ReleaseOptions{Error: "x", ErrorClass: stamped}); err != nil {
				t.Fatalf("stamp: %v", err)
			}
			again, err := repo.LeaseTask(ctx, persistence.LeaseOptions{ProjectID: project, LeaseHolder: "h", LeaseDurationSeconds: 300})
			if err != nil {
				t.Fatalf("LeaseTask again: %v", err)
			}
			return again
		}
		classOf := func(id string) string {
			t.Helper()
			got, err := repo.Get(ctx, id)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.LastErrorClass == nil {
				return ""
			}
			return *got.LastErrorClass
		}

		kept := leaseAndStamp(uniqueID("proj"))
		if err := repo.ReleaseLease(ctx, kept.ID, *kept.LeaseID, persistence.TaskStatusFailed,
			persistence.ReleaseOptions{Error: "terminal", KeepErrorClass: true}); err != nil {
			t.Fatalf("release keep: %v", err)
		}
		if got := classOf(kept.ID); got != stamped {
			t.Errorf("KeepErrorClass with an empty class: last_error_class = %q, want %q", got, stamped)
		}

		cleared := leaseAndStamp(uniqueID("proj"))
		if err := repo.ReleaseLease(ctx, cleared.ID, *cleared.LeaseID, persistence.TaskStatusQueued,
			persistence.ReleaseOptions{Error: "retry"}); err != nil {
			t.Fatalf("release clear: %v", err)
		}
		if got := classOf(cleared.ID); got != "" {
			t.Errorf("an empty class without KeepErrorClass must clear; got %q", got)
		}

		written := leaseAndStamp(uniqueID("proj"))
		if err := repo.ReleaseLease(ctx, written.ID, *written.LeaseID, persistence.TaskStatusFailed,
			persistence.ReleaseOptions{Error: "t", ErrorClass: "UNKNOWN", KeepErrorClass: true}); err != nil {
			t.Fatalf("release write: %v", err)
		}
		if got := classOf(written.ID); got != "UNKNOWN" {
			t.Errorf("a given class is written even with KeepErrorClass; got %q", got)
		}
	})

	// GitHub #363 (permanent-failure design §8.8 D4): the scheduler's retry
	// hold reaches the lease query as ExcludedTaskIDs. A guard on the SQL
	// only: the named task is skipped and the next is leased, and an empty
	// list leases as before. The scheduler tests prove the list is filled.
	t.Run("LeaseTask_ExcludedTaskIDs_skips_held_tasks", func(t *testing.T) {
		project := uniqueID("proj")
		held := newQueuedTask(project)
		next := newQueuedTask(project)
		held.CreatedAt = time.Now().UTC().Add(-time.Hour) // FIFO would pick it first
		next.CreatedAt = time.Now().UTC()
		if err := repo.Create(ctx, held); err != nil {
			t.Fatalf("create held: %v", err)
		}
		if err := repo.Create(ctx, next); err != nil {
			t.Fatalf("create next: %v", err)
		}
		opts := persistence.LeaseOptions{ProjectID: project, LeaseHolder: "h", LeaseDurationSeconds: 300,
			ExcludedTaskIDs: []string{held.ID, uniqueID("absent")}}
		got, err := repo.LeaseTask(ctx, opts)
		if err != nil {
			t.Fatalf("LeaseTask: %v", err)
		}
		if got.ID != next.ID {
			t.Fatalf("a held task was leased: got %s, want %s", got.ID, next.ID)
		}
		if _, err := repo.LeaseTask(ctx, opts); !errors.Is(err, persistence.ErrNoTasksAvailable) {
			t.Fatalf("with only the held task queued, the lease must find nothing; got %v", err)
		}
		opts.ExcludedTaskIDs = nil
		got, err = repo.LeaseTask(ctx, opts)
		if err != nil {
			t.Fatalf("LeaseTask without holds: %v", err)
		}
		if got.ID != held.ID {
			t.Fatalf("without holds the task must be leasable: got %s, want %s", got.ID, held.ID)
		}
	})

	t.Run("Lease_then_Renew_then_Release_round_trip", func(t *testing.T) {
		project := uniqueID("proj")
		_ = repo.Create(ctx, newQueuedTask(project))

		leased, err := repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID:            project,
			LeaseHolder:          "test-holder",
			LeaseDurationSeconds: 300,
		})
		if err != nil {
			t.Fatalf("LeaseTask: %v", err)
		}
		if leased.Status != persistence.TaskStatusLeased {
			t.Errorf("expected LEASED, got %s", leased.Status)
		}
		if leased.LeaseID == nil || *leased.LeaseID == "" {
			t.Fatal("LeaseTask returned a task without a LeaseID")
		}
		// Second Lease against an empty queue (only one task created)
		// must return ErrNoTasksAvailable.
		_, err = repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID:            project,
			LeaseHolder:          "test-holder",
			LeaseDurationSeconds: 300,
		})
		if err == nil || err.Error() != persistence.ErrNoTasksAvailable.Error() {
			t.Fatalf("expected ErrNoTasksAvailable on second lease, got %v", err)
		}

		// Renew the existing lease — succeeds.
		if err := repo.RenewLease(ctx, leased.ID, *leased.LeaseID, 600); err != nil {
			t.Fatalf("RenewLease: %v", err)
		}

		// Release back to QUEUED.
		if err := repo.ReleaseLease(ctx, leased.ID, *leased.LeaseID,
			persistence.TaskStatusQueued, persistence.ReleaseOptions{}); err != nil {
			t.Fatalf("ReleaseLease: %v", err)
		}

		got, err := repo.Get(ctx, leased.ID)
		if err != nil {
			t.Fatalf("Get after Release: %v", err)
		}
		if got.Status != persistence.TaskStatusQueued {
			t.Errorf("expected QUEUED after Release, got %s", got.Status)
		}
		if got.LeaseID != nil {
			t.Errorf("LeaseID should be nil after Release, got %v", *got.LeaseID)
		}
	})

	// Scheduler design §4.9. Incident 2026-09-23: six CANCELLED rows kept
	// their lease columns (task_20260923152347_2d2c9149a5bdedcb cancelled from
	// the UI while RUNNING, via the bare UpdateStatus); the doctor's
	// task_state_audit reported them as a data leak. Every write into a status
	// nothing releases a lease after (CANCELLED, CLOSED) clears it in the same
	// statement; FAILED keeps it for the scheduler's retry release.
	t.Run("Terminal_writes_clear_the_lease", func(t *testing.T) {
		leasedTask := func(t *testing.T) *persistence.Task {
			t.Helper()
			project := uniqueID("proj")
			_ = repo.Create(ctx, newQueuedTask(project))
			leased, err := repo.LeaseTask(ctx, persistence.LeaseOptions{
				ProjectID: project, LeaseHolder: "test-holder", LeaseDurationSeconds: 300,
			})
			if err != nil {
				t.Fatalf("LeaseTask: %v", err)
			}
			if err := repo.UpdateStatus(ctx, leased.ID, persistence.TaskStatusRunning); err != nil {
				t.Fatalf("UpdateStatus RUNNING: %v", err)
			}
			return leased
		}
		assertNoLease := func(t *testing.T, id string, want persistence.TaskStatus) {
			t.Helper()
			got, err := repo.Get(ctx, id)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.Status != want {
				t.Fatalf("status %s, want %s", got.Status, want)
			}
			if got.LeaseID != nil || got.LeasedAt != nil || got.LeasedBy != nil || got.LeaseExpiresAt != nil {
				t.Errorf("terminal row still holds a lease: id=%v at=%v by=%v expires=%v",
					got.LeaseID, got.LeasedAt, got.LeasedBy, got.LeaseExpiresAt)
			}
		}

		t.Run("UpdateStatus", func(t *testing.T) {
			task := leasedTask(t)
			// A non-terminal write keeps the lease: the task is still running.
			got, _ := repo.Get(ctx, task.ID)
			if got == nil || got.LeaseID == nil {
				t.Fatal("UpdateStatus RUNNING dropped a live lease")
			}
			if err := repo.UpdateStatus(ctx, task.ID, persistence.TaskStatusCancelled); err != nil {
				t.Fatal(err)
			}
			assertNoLease(t, task.ID, persistence.TaskStatusCancelled)
		})
		t.Run("UpdateStatus_CLOSED", func(t *testing.T) {
			task := leasedTask(t)
			if err := repo.UpdateStatus(ctx, task.ID, persistence.TaskStatusClosed); err != nil {
				t.Fatal(err)
			}
			assertNoLease(t, task.ID, persistence.TaskStatusClosed)
		})
		// The handoff the rule must NOT break: the executor writes FAILED while
		// the lease is live, and the scheduler re-queues a retryable task by
		// that lease id. Clearing it at the FAILED write drops the retry.
		t.Run("FAILED_keeps_the_lease_for_the_schedulers_retry", func(t *testing.T) {
			task := leasedTask(t)
			if err := repo.UpdateStatus(ctx, task.ID, persistence.TaskStatusFailed); err != nil {
				t.Fatal(err)
			}
			if err := repo.ReleaseLease(ctx, task.ID, *task.LeaseID, persistence.TaskStatusQueued,
				persistence.ReleaseOptions{Attempt: 2, MaxAttempts: 3}); err != nil {
				t.Fatal(err)
			}
			got, err := repo.Get(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != persistence.TaskStatusQueued {
				t.Fatalf("status %s after the scheduler's retry release, want QUEUED — the FAILED write lost the lease", got.Status)
			}
		})
		t.Run("TransitionToCancelled", func(t *testing.T) {
			task := leasedTask(t)
			if ok, err := repo.TransitionToCancelled(ctx, task.ID); err != nil || !ok {
				t.Fatalf("TransitionToCancelled: ok=%v err=%v", ok, err)
			}
			assertNoLease(t, task.ID, persistence.TaskStatusCancelled)
		})
		t.Run("TransitionConditional_without_ClearLease", func(t *testing.T) {
			task := leasedTask(t)
			ok, err := repo.TransitionConditional(ctx, task.ID,
				[]persistence.TaskStatus{persistence.TaskStatusRunning},
				persistence.TaskStatusCancelled, persistence.TransitionOpts{})
			if err != nil || !ok {
				t.Fatalf("TransitionConditional: ok=%v err=%v", ok, err)
			}
			assertNoLease(t, task.ID, persistence.TaskStatusCancelled)
		})
		t.Run("Update_full_row", func(t *testing.T) {
			task := leasedTask(t)
			full, err := repo.Get(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			full.Status = persistence.TaskStatusCancelled
			if err := repo.Update(ctx, full); err != nil {
				t.Fatal(err)
			}
			assertNoLease(t, task.ID, persistence.TaskStatusCancelled)
			if full.LeaseID != nil || full.LeasedAt != nil || full.LeasedBy != nil || full.LeaseExpiresAt != nil {
				t.Error("Update left the caller's struct holding a lease the row no longer has")
			}
		})
		// Review 6fdb F4: the clear must be conditional on the status.
		t.Run("Update_full_row_non_terminal_keeps_the_lease", func(t *testing.T) {
			task := leasedTask(t)
			full, err := repo.Get(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.Update(ctx, full); err != nil {
				t.Fatal(err)
			}
			got, err := repo.Get(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.LeaseID == nil || full.LeaseID == nil {
				t.Fatal("a RUNNING full-row Update dropped a live lease")
			}
		})
		t.Run("TransitionConditional_to_CLOSED", func(t *testing.T) {
			task := leasedTask(t)
			ok, err := repo.TransitionConditional(ctx, task.ID,
				[]persistence.TaskStatus{persistence.TaskStatusRunning},
				persistence.TaskStatusClosed, persistence.TransitionOpts{})
			if err != nil || !ok {
				t.Fatalf("TransitionConditional: ok=%v err=%v", ok, err)
			}
			assertNoLease(t, task.ID, persistence.TaskStatusClosed)
		})
	})

	t.Run("RenewLease_rejects_stale_lease_id", func(t *testing.T) {
		project := uniqueID("proj")
		_ = repo.Create(ctx, newQueuedTask(project))
		leased, err := repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID:            project,
			LeaseHolder:          "test",
			LeaseDurationSeconds: 300,
		})
		if err != nil {
			t.Fatalf("LeaseTask: %v", err)
		}
		// Wrong lease ID must surface ErrLeaseNotFound.
		err = repo.RenewLease(ctx, leased.ID, "lease-not-real", 600)
		if err == nil || err.Error() != persistence.ErrLeaseNotFound.Error() {
			t.Fatalf("expected ErrLeaseNotFound, got %v", err)
		}
	})

	// GitHub #1066: both drivers discarded the UPDATE's result, so a release
	// that matched no row (the lease moved: recovery re-leased the task, a
	// cancel cleared it, an earlier release landed) returned nil, the same as
	// one that landed. A miss now says so, as RenewLease's does.
	t.Run("ReleaseLease_miss_returns_ErrLeaseNotFound", func(t *testing.T) {
		project := uniqueID("proj")
		_ = repo.Create(ctx, newQueuedTask(project))
		leased, err := repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID:            project,
			LeaseHolder:          "test",
			LeaseDurationSeconds: 300,
		})
		if err != nil {
			t.Fatalf("LeaseTask: %v", err)
		}
		err = repo.ReleaseLease(ctx, leased.ID, "lease-not-real", persistence.TaskStatusQueued, persistence.ReleaseOptions{})
		if !errors.Is(err, persistence.ErrLeaseNotFound) {
			t.Fatalf("release by a wrong lease id: expected ErrLeaseNotFound, got %v", err)
		}
		got, err := repo.Get(ctx, leased.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Status != persistence.TaskStatusLeased || got.LeaseID == nil || *got.LeaseID != *leased.LeaseID {
			t.Fatalf("a missed release changed the row: status=%s lease=%v", got.Status, got.LeaseID)
		}

		if err := repo.ReleaseLease(ctx, leased.ID, *leased.LeaseID, persistence.TaskStatusQueued, persistence.ReleaseOptions{}); err != nil {
			t.Fatalf("release by the held lease id: %v", err)
		}
		err = repo.ReleaseLease(ctx, leased.ID, *leased.LeaseID, persistence.TaskStatusFailed, persistence.ReleaseOptions{})
		if !errors.Is(err, persistence.ErrLeaseNotFound) {
			t.Fatalf("a second release of a released lease: expected ErrLeaseNotFound, got %v", err)
		}
		if got, _ := repo.Get(ctx, leased.ID); got == nil || got.Status != persistence.TaskStatusQueued {
			t.Fatalf("the second release changed the row: %+v", got)
		}
	})

	t.Run("LeaseTask_respects_dependencies", func(t *testing.T) {
		project := uniqueID("proj")
		parent := newQueuedTask(project)
		_ = repo.Create(ctx, parent)

		child := newQueuedTask(project)
		child.Dependencies = []string{parent.ID}
		_ = repo.Create(ctx, child)

		// Parent leases first (it has no deps).
		first, err := repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID:            project,
			LeaseHolder:          "test",
			LeaseDurationSeconds: 300,
		})
		if err != nil {
			t.Fatalf("Lease parent: %v", err)
		}
		if first.ID != parent.ID {
			t.Errorf("expected parent leased first, got %s", first.ID)
		}
		// Child is gated — until parent COMPLETED, second lease
		// returns ErrNoTasksAvailable.
		_, err = repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID:            project,
			LeaseHolder:          "test",
			LeaseDurationSeconds: 300,
		})
		if err == nil || err.Error() != persistence.ErrNoTasksAvailable.Error() {
			t.Fatalf("expected ErrNoTasksAvailable while parent runs, got %v", err)
		}

		// Mark parent COMPLETED — child becomes leasable.
		if err := repo.UpdateStatus(ctx, parent.ID, persistence.TaskStatusCompleted); err != nil {
			t.Fatalf("UpdateStatus parent: %v", err)
		}
		second, err := repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID:            project,
			LeaseHolder:          "test",
			LeaseDurationSeconds: 300,
		})
		if err != nil {
			t.Fatalf("Lease child: %v", err)
		}
		if second.ID != child.ID {
			t.Errorf("expected child after parent completed, got %s", second.ID)
		}
	})

	// GitHub #1540: a sub-task that asked something was closed by a person ("it
	// is done"), and the next one in the row stayed queued for ever, and with it
	// the parent, which reads CLOSED as done.
	t.Run("LeaseTask_1540_a_closed_dependency_is_done", func(t *testing.T) {
		project := uniqueID("proj")
		lease := persistence.LeaseOptions{ProjectID: project, LeaseHolder: "test", LeaseDurationSeconds: 300}
		first := newQueuedTask(project)
		first.Status = persistence.TaskStatusAwaitingInput
		next := newQueuedTask(project)
		next.Dependencies = []string{first.ID}
		for _, task := range []*persistence.Task{first, next} {
			if err := repo.Create(ctx, task); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := repo.LeaseTask(ctx, lease); !errors.Is(err, persistence.ErrNoTasksAvailable) {
			t.Fatalf("while the first waits for an answer: %v", err)
		}
		if err := repo.UpdateStatus(ctx, first.ID, persistence.TaskStatusClosed); err != nil {
			t.Fatal(err)
		}
		got, err := repo.LeaseTask(ctx, lease)
		if err != nil || got.ID != next.ID {
			t.Fatalf("after the first was closed: %v, %v", got, err)
		}
	})

	t.Run("LeaseTask_skips_blocked_rows_without_starving_later_ready_task", func(t *testing.T) {
		project := uniqueID("proj")
		for i := 0; i < 70; i++ {
			blocked := newQueuedTask(project)
			blocked.Dependencies = []string{uniqueID("missing_dep")}
			if err := repo.Create(ctx, blocked); err != nil {
				t.Fatalf("Create blocked task %d: %v", i, err)
			}
		}
		ready := newQueuedTask(project)
		if err := repo.Create(ctx, ready); err != nil {
			t.Fatalf("Create ready task: %v", err)
		}

		leased, err := repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID:            project,
			LeaseHolder:          "test",
			LeaseDurationSeconds: 300,
		})
		if err != nil {
			t.Fatalf("LeaseTask should find ready task behind blocked queue head: %v", err)
		}
		if leased.ID != ready.ID {
			t.Fatalf("leased %s, want later ready task %s", leased.ID, ready.ID)
		}
	})

	t.Run("RequeueTerminalTask_resets_FAILED_to_QUEUED", func(t *testing.T) {
		project := uniqueID("proj")
		task := newQueuedTask(project)
		_ = repo.Create(ctx, task)
		_ = repo.UpdateStatus(ctx, task.ID, persistence.TaskStatusFailed)

		ok, err := repo.RequeueTerminalTask(ctx, task.ID, 2, 5)
		if err != nil {
			t.Fatalf("RequeueTerminalTask: %v", err)
		}
		if !ok {
			t.Fatal("RequeueTerminalTask returned false on a FAILED task")
		}
		got, _ := repo.Get(ctx, task.ID)
		if got.Status != persistence.TaskStatusQueued {
			t.Errorf("expected QUEUED, got %s", got.Status)
		}
		if got.Attempt != 2 || got.MaxAttempts != 5 {
			t.Errorf("expected attempt=2 max=5, got %d/%d", got.Attempt, got.MaxAttempts)
		}
	})

	t.Run("ListRetryInFlight_returns_operator_retried_not_plain_queued", func(t *testing.T) {
		project := uniqueID("proj")

		// A task the operator retried: FAILED → RequeueTerminalTask stamps
		// retry_requested_at and resets to QUEUED.
		retried := newQueuedTask(project)
		_ = repo.Create(ctx, retried)
		_ = repo.UpdateStatus(ctx, retried.ID, persistence.TaskStatusFailed)
		if ok, err := repo.RequeueTerminalTask(ctx, retried.ID, 1, 3); err != nil || !ok {
			t.Fatalf("RequeueTerminalTask: ok=%v err=%v", ok, err)
		}

		// A plain QUEUED task never retried — must NOT be reported.
		plain := newQueuedTask(project)
		_ = repo.Create(ctx, plain)

		since := time.Now().Add(-time.Hour)
		got, err := repo.ListRetryInFlight(ctx, []string{project}, since)
		if err != nil {
			t.Fatalf("ListRetryInFlight: %v", err)
		}
		if len(got) != 1 || got[0].ID != retried.ID {
			t.Fatalf("expected only the operator-retried task, got %d rows: %+v", len(got), got)
		}

		// The recency window excludes it when `since` is in the future.
		if future, err := repo.ListRetryInFlight(ctx, []string{project}, time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("ListRetryInFlight(future): %v", err)
		} else if len(future) != 0 {
			t.Fatalf("a retry_requested_at before `since` must be excluded, got %d", len(future))
		}

		// Scope: another project's query must not see it.
		if other, err := repo.ListRetryInFlight(ctx, []string{uniqueID("other")}, since); err != nil {
			t.Fatalf("ListRetryInFlight(other scope): %v", err)
		} else if len(other) != 0 {
			t.Fatalf("cross-project scope leak: got %d rows", len(other))
		}

		// A re-FAILED task is no longer "in flight" — it drops out of the query
		// (the inbox then shows it via the FAILED attention category, i.e. the
		// row returns to "Failed" rather than staying stuck at "Retrying…").
		_ = repo.UpdateStatus(ctx, retried.ID, persistence.TaskStatusFailed)
		if refailed, err := repo.ListRetryInFlight(ctx, []string{project}, since); err != nil {
			t.Fatalf("ListRetryInFlight(after re-fail): %v", err)
		} else if len(refailed) != 0 {
			t.Fatalf("a re-failed retry must drop out of retry-in-flight, got %d", len(refailed))
		}

		// Once the retried task terminates (COMPLETED), it drops out.
		_ = repo.UpdateStatus(ctx, retried.ID, persistence.TaskStatusCompleted)
		if done, err := repo.ListRetryInFlight(ctx, []string{project}, since); err != nil {
			t.Fatalf("ListRetryInFlight(after complete): %v", err)
		} else if len(done) != 0 {
			t.Fatalf("a completed retry must drop out of retry-in-flight, got %d", len(done))
		}
	})

	t.Run("FindExpiredLeases_surfaces_only_expired", func(t *testing.T) {
		project := uniqueID("proj")
		fresh := newQueuedTask(project)
		_ = repo.Create(ctx, fresh)
		leasedFresh, _ := repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID: project, LeaseHolder: "h", LeaseDurationSeconds: 3600,
		})

		stale := newQueuedTask(project)
		_ = repo.Create(ctx, stale)
		leasedStale, _ := repo.LeaseTask(ctx, persistence.LeaseOptions{
			ProjectID: project, LeaseHolder: "h", LeaseDurationSeconds: 1,
		})
		// Force the stale lease into the past via Update.
		past := time.Now().UTC().Add(-1 * time.Minute)
		leasedStale.LeaseExpiresAt = &past
		if err := repo.Update(ctx, leasedStale); err != nil {
			t.Fatalf("Update stale lease: %v", err)
		}

		// An unbounded page (#374): older expiries earlier tests left sort first, so a fixed page could miss it.
		expired, err := repo.FindExpiredLeases(ctx, 1_000_000)
		if err != nil {
			t.Fatalf("FindExpiredLeases: %v", err)
		}
		ids := make(map[string]struct{}, len(expired))
		for _, e := range expired {
			ids[e.ID] = struct{}{}
		}
		if _, ok := ids[leasedStale.ID]; !ok {
			t.Errorf("expired list missing stale lease %s", leasedStale.ID)
		}
		if _, ok := ids[leasedFresh.ID]; ok {
			t.Errorf("expired list incorrectly included fresh lease %s", leasedFresh.ID)
		}
	})

	// GitHub #1539: a run that goes on after a restart or an approval takes the
	// task's lease over, and of two nodes that try only one gets it.
	t.Run("TakeLease_one_of_two_wins", func(t *testing.T) {
		taker, ok := repo.(persistence.TaskLeaseTaker)
		if !ok {
			t.Fatalf("%T takes no lease over", repo)
		}
		project := uniqueID("proj")
		_ = repo.Create(ctx, newQueuedTask(project))
		task, err := repo.LeaseTask(ctx, persistence.LeaseOptions{ProjectID: project, LeaseHolder: "dead", LeaseDurationSeconds: 60})
		if err != nil {
			t.Fatal(err)
		}
		lease, err := taker.TakeLease(ctx, task.ID, *task.LeaseID, "node-b", 60)
		if err != nil || lease == "" || lease == *task.LeaseID {
			t.Fatalf("TakeLease = %q, %v", lease, err)
		}
		if _, err := taker.TakeLease(ctx, task.ID, *task.LeaseID, "node-c", 60); !errors.Is(err, persistence.ErrLeaseNotFound) {
			t.Errorf("the second one: %v, want ErrLeaseNotFound", err)
		}
		if err := repo.RenewLease(ctx, task.ID, *task.LeaseID, 60); !errors.Is(err, persistence.ErrLeaseNotFound) {
			t.Errorf("the old holder renewed: %v", err)
		}
		if err := repo.RenewLease(ctx, task.ID, lease, 60); err != nil {
			t.Errorf("the new holder's renewal: %v", err)
		}
		if got, err := repo.Get(ctx, task.ID); err != nil || got.LeasedBy == nil || *got.LeasedBy != "node-b" ||
			got.LeaseExpiresAt == nil || !got.LeaseExpiresAt.After(time.Now()) {
			t.Errorf("the row: %+v, %v", got, err)
		}
		// A task without a lease, and one that has ended.
		if err := repo.ReleaseLease(ctx, task.ID, lease, persistence.TaskStatusPending, persistence.ReleaseOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := taker.TakeLease(ctx, task.ID, "", "node-b", 60); err != nil {
			t.Errorf("a task without a lease: %v", err)
		}
		if err := repo.UpdateStatus(ctx, task.ID, persistence.TaskStatusCancelled); err != nil {
			t.Fatal(err)
		}
		if _, err := taker.TakeLease(ctx, task.ID, "", "node-b", 60); !errors.Is(err, persistence.ErrLeaseNotFound) {
			t.Errorf("a cancelled task: %v, want ErrLeaseNotFound", err)
		}
	})

	t.Run("CountByStatus_groups_correctly", func(t *testing.T) {
		project := uniqueID("proj")
		t1 := newQueuedTask(project)
		t2 := newQueuedTask(project)
		t3 := newQueuedTask(project)
		_ = repo.Create(ctx, t1)
		_ = repo.Create(ctx, t2)
		_ = repo.Create(ctx, t3)
		_ = repo.UpdateStatus(ctx, t2.ID, persistence.TaskStatusCompleted)
		_ = repo.UpdateStatus(ctx, t3.ID, persistence.TaskStatusFailed)

		counts, err := repo.CountByStatus(ctx, project)
		if err != nil {
			t.Fatalf("CountByStatus: %v", err)
		}
		if counts[persistence.TaskStatusQueued] != 1 {
			t.Errorf("QUEUED count = %d, want 1", counts[persistence.TaskStatusQueued])
		}
		if counts[persistence.TaskStatusCompleted] != 1 {
			t.Errorf("COMPLETED count = %d, want 1", counts[persistence.TaskStatusCompleted])
		}
		if counts[persistence.TaskStatusFailed] != 1 {
			t.Errorf("FAILED count = %d, want 1", counts[persistence.TaskStatusFailed])
		}
	})

	t.Run("GetDependents_matches_dependency_ids_exactly", func(t *testing.T) {
		project := uniqueID("proj")
		depID := "dep_task_a"
		nearMissID := "depXtaskXa"

		dep := newQueuedTask(project)
		dep.ID = depID
		if err := repo.Create(ctx, dep); err != nil {
			t.Fatalf("Create dep: %v", err)
		}
		nearMiss := newQueuedTask(project)
		nearMiss.ID = nearMissID
		if err := repo.Create(ctx, nearMiss); err != nil {
			t.Fatalf("Create near miss dep: %v", err)
		}

		trueDependent := newQueuedTask(project)
		trueDependent.Dependencies = []string{depID}
		if err := repo.Create(ctx, trueDependent); err != nil {
			t.Fatalf("Create true dependent: %v", err)
		}
		falseDependent := newQueuedTask(project)
		falseDependent.Dependencies = []string{nearMissID}
		if err := repo.Create(ctx, falseDependent); err != nil {
			t.Fatalf("Create false dependent: %v", err)
		}

		got, err := repo.GetDependents(ctx, depID)
		if err != nil {
			t.Fatalf("GetDependents: %v", err)
		}
		if len(got) != 1 || got[0].ID != trueDependent.ID {
			t.Fatalf("GetDependents(%q) = %+v, want only %s", depID, got, trueDependent.ID)
		}
	})

	// #334 audit 2026-10-14: the Postgres GetDependencies selected 31
	// columns while scanTask reads 33, so every call failed; no suite
	// case called it on a real database. This one does, on both drivers,
	// and checks the two columns that were missing round-trip.
	t.Run("GetDependencies_returns_the_full_row", func(t *testing.T) {
		project := uniqueID("proj")
		dep := newQueuedTask(project)
		dep.GoalOrigin = persistence.TaskGoalOriginWebhook
		actor := "user:repotest"
		dep.CreatedByActor = &actor
		if err := repo.Create(ctx, dep); err != nil {
			t.Fatalf("Create dep: %v", err)
		}
		waiter := newQueuedTask(project)
		waiter.Dependencies = []string{dep.ID}
		if err := repo.Create(ctx, waiter); err != nil {
			t.Fatalf("Create waiter: %v", err)
		}
		got, err := repo.GetDependencies(ctx, waiter.ID)
		if err != nil {
			t.Fatalf("GetDependencies: %v", err)
		}
		if len(got) != 1 || got[0].ID != dep.ID {
			t.Fatalf("GetDependencies(%q) = %+v, want only %s", waiter.ID, got, dep.ID)
		}
		if got[0].GoalOrigin != persistence.TaskGoalOriginWebhook {
			t.Errorf("goal_origin: got %q want %q", got[0].GoalOrigin, persistence.TaskGoalOriginWebhook)
		}
		if got[0].CreatedByActor == nil || *got[0].CreatedByActor != actor {
			t.Errorf("created_by_actor: got %v want %q", got[0].CreatedByActor, actor)
		}
	})

	t.Run("Concurrent_Lease_yields_unique_tasks", func(t *testing.T) {
		// Correctness-only concurrency check: 5 goroutines compete
		// for 5 tasks; each goroutine that gets a lease must get a
		// DIFFERENT task. Postgres parallelizes; SQLite serializes
		// — either way, IDs must be unique across the lease set.
		project := uniqueID("proj")
		const taskCount = 5
		for i := 0; i < taskCount; i++ {
			_ = repo.Create(ctx, newQueuedTask(project))
		}

		type leaseResult struct {
			id  string
			err error
		}
		ch := make(chan leaseResult, taskCount)
		for i := 0; i < taskCount; i++ {
			go func() {
				leased, err := repo.LeaseTask(ctx, persistence.LeaseOptions{
					ProjectID:            project,
					LeaseHolder:          "concurrency-test",
					LeaseDurationSeconds: 60,
				})
				if err != nil {
					ch <- leaseResult{err: err}
					return
				}
				ch <- leaseResult{id: leased.ID}
			}()
		}
		seen := make(map[string]struct{}, taskCount)
		var errs int
		for i := 0; i < taskCount; i++ {
			res := <-ch
			if res.err != nil {
				errs++
				continue
			}
			if _, dup := seen[res.id]; dup {
				t.Errorf("duplicate lease on task %s — two callers picked the same row", res.id)
			}
			seen[res.id] = struct{}{}
		}
		if errs > 0 {
			t.Errorf("%d/%d concurrent leases failed (unexpected — all tasks should be available)", errs, taskCount)
		}
		if len(seen) != taskCount {
			t.Errorf("got %d unique leases, want %d", len(seen), taskCount)
		}
	})
}

// newQueuedTask is a minimal in-memory persistence.Task constructor.
// Required fields only; everything else defaults at Create time
// inside the repo.
func newQueuedTask(projectID string) *persistence.Task {
	return &persistence.Task{
		ID:        uniqueID("task"),
		ProjectID: projectID,
		Priority:  50,
		Payload:   []byte(`{}`),
		Status:    persistence.TaskStatusQueued,
	}
}

// RunAPIKeyRepositorySuite exercises persistence.APIKeyRepository.
// The security-critical lookup paths (active-only filter, revoke
// semantics, hash uniqueness) make this the highest-leverage shared
// suite: any divergence between SQLite + Postgres on these surfaces
// the auth middleware would trust would be a security regression.
func RunAPIKeyRepositorySuite(t *testing.T, repo persistence.APIKeyRepository) {
	t.Helper()
	ctx := context.Background()

	t.Run("Create_then_LookupActiveByHash_resolves_key", func(t *testing.T) {
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID:        uniqueID("akey"),
			ProjectID: uniqueID("proj"),
			Name:      "test-key",
			KeyHash:   hash,
			KeyPrefix: "sk-test",
			CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.LookupActiveByHash(ctx, hash)
		if err != nil {
			t.Fatalf("LookupActiveByHash: %v", err)
		}
		if got.ID != k.ID {
			t.Errorf("wrong key returned: %s", got.ID)
		}
	})

	// GetByID exists for the §5.4 key-claim flow of
	// oidc-identity-permissions-design: a claim declares a key id and proves
	// possession of its secret, so the claim path needs a by-id read.
	//
	// It deliberately does NOT share LookupActiveByHash's "revoked reads as
	// absent" rule. §5.4 requires a revoked or expired key to stay claimable,
	// because its recorded history — every task, token and dollar — is exactly
	// what the mapping exists to attribute, and refusing would strand it.
	t.Run("GetByID_returns_revoked_keys_too", func(t *testing.T) {
		k := &persistence.APIKey{
			ID:        uniqueID("akey"),
			ProjectID: uniqueID("proj"),
			Name:      "claimable-after-revoke",
			KeyHash:   uniqueID("hash"),
			KeyPrefix: "sk-test",
			CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := repo.Revoke(ctx, k.ID); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		// The active-hash lookup must still hide it — that rule is unchanged.
		if _, err := repo.LookupActiveByHash(ctx, k.KeyHash); !errors.Is(err, persistence.ErrAPIKeyNotFound) {
			t.Fatalf("LookupActiveByHash(revoked) = %v, want ErrAPIKeyNotFound", err)
		}
		got, err := repo.GetByID(ctx, k.ID)
		if err != nil {
			t.Fatalf("GetByID(revoked) = %v, want the row: a revoked key stays claimable (§5.4)", err)
		}
		if got.ID != k.ID || got.KeyHash != k.KeyHash {
			t.Errorf("GetByID returned %+v, want id=%s hash=%s", got, k.ID, k.KeyHash)
		}
		if got.RevokedAt == nil {
			t.Error("GetByID must report the revocation, so a caller can refuse to re-enable it")
		}
	})

	// The ABSENT-row miss, which is distinct from the revoked case above: a
	// revoked key HAS a row and is filtered out, whereas this hash was never
	// created at all. Both answer ErrAPIKeyNotFound, and until 2026-09-21 only
	// the revoked path was asserted — so the miss contract's
	// "APIKeyRepository.LookupActiveByHash: MissErrNotFound" row was a claim
	// with no check behind it, and the claim was false: the sentinel is a
	// standalone errors.New with no relationship to persistence.ErrNotFound,
	// so errors.Is(err, persistence.ErrNotFound) is false for every API-key
	// miss. The row is now excluded from the contract and this is the
	// assertion that replaces it.
	t.Run("LookupActiveByHash_absent_is_ErrAPIKeyNotFound", func(t *testing.T) {
		ctx := context.Background()
		_, err := repo.LookupActiveByHash(ctx, uniqueID("never-created-hash"))
		if !errors.Is(err, persistence.ErrAPIKeyNotFound) {
			t.Fatalf("LookupActiveByHash(absent) = %v, want ErrAPIKeyNotFound", err)
		}
		// And the negative half, which is the whole reason the contract row
		// was wrong: this sentinel is NOT persistence.ErrNotFound.
		if errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("LookupActiveByHash(absent) matched persistence.ErrNotFound; "+
				"if that becomes true the miss-contract exclusion should be revisited "+
				"and the auth paths that branch on ErrAPIKeyNotFound re-checked: %v", err)
		}
	})

	t.Run("GetByID_miss_is_ErrAPIKeyNotFound", func(t *testing.T) {
		// Asserted directly rather than through the miss contract: this
		// repository answers with its own ErrAPIKeyNotFound sentinel, which
		// is NOT persistence.ErrNotFound, so the contract's two-value
		// vocabulary cannot express it. GetByID matches its sibling
		// LookupActiveByHash rather than inventing a third convention.
		if _, err := repo.GetByID(ctx, uniqueID("absent")); !errors.Is(err, persistence.ErrAPIKeyNotFound) {
			t.Fatalf("GetByID(absent) = %v, want ErrAPIKeyNotFound", err)
		}
	})

	t.Run("Skill_capabilities_round_trip", func(t *testing.T) {
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID:         uniqueID("akey"),
			ProjectID:  uniqueID("proj"),
			KeyHash:    hash,
			KeyPrefix:  "sk-test",
			CreatedAt:  time.Now().UTC(),
			SkillRead:  true,
			SkillWrite: true,
			SkillAdmin: false,
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.LookupActiveByHash(ctx, hash)
		if err != nil {
			t.Fatalf("LookupActiveByHash: %v", err)
		}
		if !got.SkillRead || !got.SkillWrite || got.SkillAdmin {
			t.Errorf("skill caps did not round-trip: read=%v write=%v admin=%v",
				got.SkillRead, got.SkillWrite, got.SkillAdmin)
		}
	})

	// Broker design (2026-09-29) §8: a memory key for a front agent must not
	// also be a delegate key. delegate_disabled is the only way to say so —
	// an empty workflow list is refused at grant and nil means "all".
	t.Run("DelegateDisabled_round_trips_on_every_read", func(t *testing.T) {
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: hash,
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
			MemoryRead: true, DelegateDisabled: true,
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.LookupActiveByHash(ctx, hash)
		if err != nil {
			t.Fatalf("LookupActiveByHash: %v", err)
		}
		if !got.DelegateDisabled {
			t.Fatal("delegate_disabled lost on LookupActiveByHash")
		}
		byID, err := repo.GetByID(ctx, k.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if !byID.DelegateDisabled {
			t.Fatal("delegate_disabled lost on GetByID")
		}
		plain := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: uniqueID("hash"),
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, plain); err != nil {
			t.Fatalf("Create plain: %v", err)
		}
		if got, err := repo.GetByID(ctx, plain.ID); err != nil || got.DelegateDisabled {
			t.Fatalf("default must be false: %+v, %v", got, err)
		}
	})

	// GitHub #1109 (LLD 22, amendment 2026-12-16): a key's default remember
	// expiry round-trips on every read path; a key without one reads 0.
	t.Run("RememberDefaultTTLDays_round_trips_1109", func(t *testing.T) {
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: hash,
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(), ClientKind: "claude-code",
			MemoryRead: true, MemoryWrite: true, RememberDefaultTTLDays: 3650,
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.LookupActiveByHash(ctx, hash)
		if err != nil || got.RememberDefaultTTLDays != 3650 {
			t.Fatalf("LookupActiveByHash = %+v, %v", got, err)
		}
		byID, err := repo.GetByID(ctx, k.ID)
		if err != nil || byID.RememberDefaultTTLDays != 3650 {
			t.Fatalf("GetByID = %+v, %v", byID, err)
		}
		listed, err := repo.ListByProject(ctx, k.ProjectID)
		if err != nil || len(listed) != 1 || listed[0].RememberDefaultTTLDays != 3650 {
			t.Fatalf("ListByProject = %+v, %v", listed, err)
		}
		// The two remaining reads (review round 1, F1): the companion key
		// list behind the admin page and the attribution list.
		companion, err := repo.ListCompanionByProject(ctx, k.ProjectID)
		if err != nil || len(companion) != 1 || companion[0].RememberDefaultTTLDays != 3650 {
			t.Fatalf("ListCompanionByProject = %+v, %v", companion, err)
		}
		attributable, err := repo.ListAttributable(ctx)
		if err != nil {
			t.Fatalf("ListAttributable: %v", err)
		}
		found := false
		for _, a := range attributable {
			if a.ID == k.ID {
				found = true
				if a.RememberDefaultTTLDays != 3650 {
					t.Fatalf("ListAttributable lost the default: %+v", a)
				}
			}
		}
		if !found {
			t.Fatalf("ListAttributable did not return key %s", k.ID)
		}
		plain := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: uniqueID("hash"),
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, plain); err != nil {
			t.Fatalf("Create plain: %v", err)
		}
		if got, err := repo.GetByID(ctx, plain.ID); err != nil || got.RememberDefaultTTLDays != 0 {
			t.Fatalf("no default reads 0: %+v, %v", got, err)
		}
	})

	// GitHub #1112 (LLD 26 §6): a key's tool allowlist round-trips on every
	// read path; nil (no list) stays nil, so an old key is unchanged.
	t.Run("AllowedTools_round_trips_on_every_read_1112", func(t *testing.T) {
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: hash,
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
			MemoryRead: true, MemoryWrite: true, AllowedTools: []string{"recall", "remember"},
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.LookupActiveByHash(ctx, hash)
		if err != nil {
			t.Fatalf("LookupActiveByHash: %v", err)
		}
		if strings.Join(got.AllowedTools, ",") != "recall,remember" {
			t.Fatalf("allowed_tools on LookupActiveByHash = %v", got.AllowedTools)
		}
		byID, err := repo.GetByID(ctx, k.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if strings.Join(byID.AllowedTools, ",") != "recall,remember" {
			t.Fatalf("allowed_tools on GetByID = %v", byID.AllowedTools)
		}
		listed, err := repo.ListByProject(ctx, k.ProjectID)
		if err != nil || len(listed) != 1 || strings.Join(listed[0].AllowedTools, ",") != "recall,remember" {
			t.Fatalf("allowed_tools on ListByProject = %+v, %v", listed, err)
		}
		plain := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: uniqueID("hash"),
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, plain); err != nil {
			t.Fatalf("Create plain: %v", err)
		}
		if got, err := repo.GetByID(ctx, plain.ID); err != nil || got.AllowedTools != nil {
			t.Fatalf("no list must stay nil: %+v, %v", got, err)
		}
	})

	// Agent-administered Vornik design §5: the agent admin flag and namespace
	// round-trip on every read path, and default to off/empty.
	t.Run("AgentAdmin_round_trips_on_every_read", func(t *testing.T) {
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: hash,
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(), ClientKind: "hermes",
			AgentAdmin: true, AgentNamespace: "hermes",
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		byHash, err := repo.LookupActiveByHash(ctx, hash)
		if err != nil || !byHash.AgentAdmin || byHash.AgentNamespace != "hermes" {
			t.Fatalf("LookupActiveByHash lost the agent admin fields: %+v, %v", byHash, err)
		}
		byID, err := repo.GetByID(ctx, k.ID)
		if err != nil || !byID.AgentAdmin || byID.AgentNamespace != "hermes" {
			t.Fatalf("GetByID lost the agent admin fields: %+v, %v", byID, err)
		}
		list, err := repo.ListByProject(ctx, k.ProjectID)
		if err != nil || len(list) != 1 || !list[0].AgentAdmin || list[0].AgentNamespace != "hermes" {
			t.Fatalf("ListByProject lost the agent admin fields: %+v, %v", list, err)
		}
		plain := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: uniqueID("hash"),
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, plain); err != nil {
			t.Fatalf("Create plain: %v", err)
		}
		if got, err := repo.GetByID(ctx, plain.ID); err != nil || got.AgentAdmin || got.AgentNamespace != "" {
			t.Fatalf("defaults must be off and empty: %+v, %v", got, err)
		}
	})

	// Review 20261002-f66a F1: at most one live agent admin key per
	// namespace, enforced by the database (migration 210), so concurrent
	// grants cannot both win. A revoked key frees the namespace.
	t.Run("One_live_agent_admin_key_per_namespace", func(t *testing.T) {
		ns := "n" + strings.ToLower(strings.NewReplacer("_", "", "-", "", ".", "").Replace(uniqueTail(uniqueID("x"))))
		mk := func() *persistence.APIKey {
			return &persistence.APIKey{ID: uniqueID("akey"), ProjectID: ns + "--home", KeyHash: uniqueID("hash"),
				KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(), ClientKind: "hermes", AgentAdmin: true, AgentNamespace: ns}
		}
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			won  []string
			dups int
		)
		start := make(chan struct{})
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				k := mk()
				<-start
				err := repo.Create(ctx, k)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					won = append(won, k.ID)
				case errors.Is(err, persistence.ErrDuplicateKey):
					dups++
				default:
					t.Errorf("Create: %v", err)
				}
			}()
		}
		close(start)
		wg.Wait()
		if len(won) != 1 || dups != 3 {
			t.Fatalf("%d keys won, %d duplicates; want exactly one live agent admin key", len(won), dups)
		}
		plain := &persistence.APIKey{ID: uniqueID("akey"), ProjectID: ns + "--home", KeyHash: uniqueID("hash"), KeyPrefix: "sk-test", CreatedAt: time.Now().UTC()}
		if err := repo.Create(ctx, plain); err != nil {
			t.Fatalf("a non-admin key on the same project was refused: %v", err)
		}
		if err := repo.Revoke(ctx, won[0]); err != nil {
			t.Fatal(err)
		}
		if err := repo.Create(ctx, mk()); err != nil {
			t.Fatalf("a revoked key did not free the namespace: %v", err)
		}
	})

	t.Run("UpdateCapabilities_grants_and_revokes", func(t *testing.T) {
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"), KeyHash: hash,
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := repo.UpdateCapabilities(ctx, k.ID, persistence.APIKeyCapabilities{
			MemoryRead: true, MemoryWrite: true, SkillRead: true, SkillWrite: true, SkillAdmin: true,
		}); err != nil {
			t.Fatalf("UpdateCapabilities grant: %v", err)
		}
		got, err := repo.LookupActiveByHash(ctx, hash)
		if err != nil {
			t.Fatalf("lookup: %v", err)
		}
		if !got.SkillRead || !got.SkillWrite || !got.SkillAdmin || !got.MemoryRead || !got.MemoryWrite {
			t.Fatalf("caps not granted: %+v", got)
		}
		// Revoke skill_admin only.
		if err := repo.UpdateCapabilities(ctx, k.ID, persistence.APIKeyCapabilities{
			MemoryRead: true, MemoryWrite: true, SkillRead: true, SkillWrite: true, SkillAdmin: false,
		}); err != nil {
			t.Fatalf("UpdateCapabilities revoke: %v", err)
		}
		got, _ = repo.LookupActiveByHash(ctx, hash)
		if got.SkillAdmin {
			t.Fatalf("skill_admin should have been revoked")
		}
		if !got.SkillWrite {
			t.Fatalf("skill_write should remain")
		}
	})

	t.Run("LookupActiveByHash_treats_revoked_as_missing", func(t *testing.T) {
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID:        uniqueID("akey"),
			ProjectID: uniqueID("proj"),
			KeyHash:   hash,
			KeyPrefix: "sk-test",
			CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := repo.Revoke(ctx, k.ID); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		_, err := repo.LookupActiveByHash(ctx, hash)
		if err == nil {
			t.Fatal("expected ErrAPIKeyNotFound after Revoke")
		}
		if err != persistence.ErrAPIKeyNotFound {
			t.Errorf("expected ErrAPIKeyNotFound, got %v", err)
		}
	})

	t.Run("LookupActiveByHash_treats_expired_as_missing", func(t *testing.T) {
		past := time.Now().UTC().Add(-1 * time.Hour)
		hash := uniqueID("hash")
		k := &persistence.APIKey{
			ID:        uniqueID("akey"),
			ProjectID: uniqueID("proj"),
			KeyHash:   hash,
			KeyPrefix: "sk-test",
			CreatedAt: time.Now().UTC().Add(-24 * time.Hour),
			ExpiresAt: &past,
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		_, err := repo.LookupActiveByHash(ctx, hash)
		if err == nil {
			t.Fatal("expected ErrAPIKeyNotFound for expired key")
		}
	})

	t.Run("ListByProject_returns_revoked_too", func(t *testing.T) {
		project := uniqueID("proj")
		active := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: project, KeyHash: uniqueID("h"),
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
		}
		revoked := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: project, KeyHash: uniqueID("h"),
			KeyPrefix: "sk-test", CreatedAt: time.Now().UTC(),
		}
		_ = repo.Create(ctx, active)
		_ = repo.Create(ctx, revoked)
		_ = repo.Revoke(ctx, revoked.ID)
		rows, err := repo.ListByProject(ctx, project)
		if err != nil {
			t.Fatalf("ListByProject: %v", err)
		}
		if len(rows) != 2 {
			t.Fatalf("ListByProject returned %d, want 2 (including revoked)", len(rows))
		}
	})

	t.Run("TouchLastUsed_updates_timestamp", func(t *testing.T) {
		k := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"),
			KeyHash: uniqueID("h"), KeyPrefix: "sk-test",
			CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := repo.TouchLastUsed(ctx, k.ID); err != nil {
			t.Fatalf("TouchLastUsed: %v", err)
		}
		got, _ := repo.LookupActiveByHash(ctx, k.KeyHash)
		if got.LastUsedAt == nil {
			t.Error("LastUsedAt should be set after TouchLastUsed")
		}
	})

	t.Run("Revoke_is_idempotent", func(t *testing.T) {
		k := &persistence.APIKey{
			ID: uniqueID("akey"), ProjectID: uniqueID("proj"),
			KeyHash: uniqueID("h"), KeyPrefix: "sk-test",
			CreatedAt: time.Now().UTC(),
		}
		_ = repo.Create(ctx, k)
		if err := repo.Revoke(ctx, k.ID); err != nil {
			t.Fatalf("Revoke #1: %v", err)
		}
		if err := repo.Revoke(ctx, k.ID); err != nil {
			t.Fatalf("Revoke #2 (idempotent): %v — must succeed", err)
		}
	})

	t.Run("RevokeByName_then_LookupActiveByHash_misses", func(t *testing.T) {
		hash := uniqueID("hash")
		keyName := "agent:task_" + uniqueID("task")
		k := &persistence.APIKey{
			ID:        uniqueID("akey"),
			ProjectID: uniqueID("proj"),
			Name:      keyName,
			KeyHash:   hash,
			KeyPrefix: "sk-test",
			CreatedAt: time.Now().UTC(),
		}
		if err := repo.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
		// Key is active before revoke.
		if _, err := repo.LookupActiveByHash(ctx, hash); err != nil {
			t.Fatalf("LookupActiveByHash before revoke: %v", err)
		}
		// RevokeByName on the name must succeed.
		if err := repo.RevokeByName(ctx, keyName); err != nil {
			t.Fatalf("RevokeByName: %v", err)
		}
		// After revoke, active lookup must return ErrAPIKeyNotFound.
		_, err := repo.LookupActiveByHash(ctx, hash)
		if err == nil {
			t.Fatal("expected ErrAPIKeyNotFound after RevokeByName")
		}
		if err != persistence.ErrAPIKeyNotFound {
			t.Fatalf("expected ErrAPIKeyNotFound, got %v", err)
		}
	})

	t.Run("RevokeByName_nonexistent_name_is_noop", func(t *testing.T) {
		// Revoking a name that was never created must return nil (idempotent /
		// zero-rows-affected is not an error).
		if err := repo.RevokeByName(ctx, "agent:task_"+uniqueID("ghost")); err != nil {
			t.Fatalf("RevokeByName on nonexistent name must return nil, got: %v", err)
		}
	})
}

// RunTaskLLMUsageSuite exercises the financial cost-recording
// surface. Both backends must agree on what totals come back
// for any (project, time window) — operators rely on those
// numbers for budget enforcement and dashboards.
func RunTaskLLMUsageSuite(t *testing.T, repo persistence.TaskLLMUsageRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	taskA := uniqueID("task")

	rows := []persistence.TaskLLMUsage{
		{ID: uniqueID("u"), ProjectID: project, TaskID: &taskA, StepID: "s1", Role: "worker", Model: "m", PromptTokens: 100, CompletionTokens: 50, Iterations: 1, CostUSD: 0.01},
		{ID: uniqueID("u"), ProjectID: project, TaskID: &taskA, StepID: "s2", Role: "worker", Model: "m", PromptTokens: 200, CompletionTokens: 80, Iterations: 1, CostUSD: 0.02},
		{ID: uniqueID("u"), ProjectID: project, StepID: "s3", Role: "judge", Model: "m2", PromptTokens: 50, CompletionTokens: 20, Iterations: 1, CostUSD: 0.005, Source: persistence.TaskLLMUsageSourceJudge},
	}
	for i := range rows {
		if err := repo.Record(ctx, &rows[i]); err != nil {
			t.Fatalf("Record %s: %v", rows[i].ID, err)
		}
	}

	// ActiveDaysByAPIKey answers "on how many distinct days did THIS credential
	// have usage", which neither existing query can: AggregateByAPIKey is
	// pre-aggregated per key with no date column, and TimeSeriesByDay
	// aggregates across every key. Without it the adoption board showed a
	// credential with a non-zero LLM call count and 0 active days on the same
	// row — a self-contradicting row, reported as issue #14 on the public repo.
	t.Run("ActiveDaysByAPIKey_counts_distinct_days_per_credential", func(t *testing.T) {
		dayProject := uniqueID("proj-days")
		keyA, keyB, keyC := uniqueID("key-a"), uniqueID("key-b"), uniqueID("key-c")
		// Two rows on ONE day for keyA plus one on another day: the answer is
		// 2, not 3. Days are a set — summing rows would let a busy afternoon
		// read as a habit, the same reason the UI keys day sets by credential.
		d1 := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
		// 23:30 UTC ON PURPOSE, not an arbitrary second row. It is the one
		// instant in this fixture whose bucket differs between a UTC day and a
		// session-local day: a backend that let the connection's TimeZone
		// decide puts it on 03-03 east of Greenwich and reports THREE days for
		// keyA. Moving this to mid-afternoon would keep the test passing and
		// silently remove its only timezone discrimination.
		d1NearMidnightUTC := time.Date(2026, 3, 2, 23, 30, 0, 0, time.UTC)
		d2 := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
		// keyC's row is the SAME instant as d1NearMidnightUTC, written in a zone two
		// hours east, so its wall clock reads 2026-03-03 01:30 while the
		// instant is 2026-03-02 23:30Z. It exists to pin the claim each
		// backend's comment makes about its own day expression — SQLite's
		// substr of the stored string, Postgres's AT TIME ZONE 'UTC' cast.
		// Both claims are true today only because every write routes through a
		// UTC normaliser; with every fixture row already in time.UTC the two
		// backends agreed trivially and neither claim was load-bearing.
		// Reported by the review of the #14 part-2 fix.
		east := time.FixedZone("UTC+2", 2*60*60)
		dEastLocalNextDay := time.Date(2026, 3, 3, 1, 30, 0, 0, east)
		for _, row := range []struct {
			key string
			at  time.Time
		}{{keyA, d1}, {keyA, d1NearMidnightUTC}, {keyA, d2}, {keyB, d2}, {keyC, dEastLocalNextDay}} {
			k := row.key
			u := persistence.TaskLLMUsage{
				ID: uniqueID("u"), ProjectID: dayProject, StepID: "s",
				Role: "worker", Model: "m", PromptTokens: 1, Iterations: 1,
				APIKeyID: &k, RecordedAt: row.at,
			}
			if err := repo.Record(ctx, &u); err != nil {
				t.Fatalf("Record: %v", err)
			}
		}

		got, err := repo.ActiveDaysByAPIKey(ctx,
			time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC), dayProject)
		if err != nil {
			t.Fatalf("ActiveDaysByAPIKey: %v", err)
		}
		if len(got[keyA]) != 2 {
			t.Fatalf("keyA days = %v, want 2 distinct days (two rows share one day)", got[keyA])
		}
		if len(got[keyB]) != 1 {
			t.Fatalf("keyB days = %v, want 1", got[keyB])
		}
		// The day strings must be comparable with the UI's other day sets,
		// which format as 2006-01-02 in UTC. A backend returning a different
		// shape would union into a double count instead of a merge.
		for _, d := range got[keyA] {
			if _, err := time.Parse("2006-01-02", d); err != nil {
				t.Fatalf("day %q is not YYYY-MM-DD: %v", d, err)
			}
		}

		// The day a credential is credited with is the UTC day of the instant,
		// not the wall-clock day of whatever zone the row was written in.
		if len(got[keyC]) != 1 || got[keyC][0] != "2026-03-02" {
			t.Fatalf("keyC days = %v, want [2026-03-02]: 2026-03-03T01:30+02:00 is "+
				"2026-03-02T23:30Z, and this column is UTC on both backends", got[keyC])
		}

		// The window is honoured, and a row with no attributed key must not
		// become a credential — the Unattributed bucket is not a row on a
		// leaderboard.
		narrow, err := repo.ActiveDaysByAPIKey(ctx,
			time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC), dayProject)
		if err != nil {
			t.Fatalf("ActiveDaysByAPIKey(narrow): %v", err)
		}
		if len(narrow[keyA]) != 1 {
			t.Fatalf("keyA days in narrowed window = %v, want 1", narrow[keyA])
		}
		if _, ok := narrow[""]; ok {
			t.Fatal("an empty api_key_id became a credential row")
		}
	})

	// TokensEstimated must survive the round trip on BOTH backends. It is a
	// boolean that qualifies the token columns, and a backend that silently
	// dropped it would report every derived count as a provider measurement —
	// which is exactly the distinction migration 159 exists to preserve. A
	// JSONB/boolean round-trip gap of this shape broke CI on 2026-07-24, which
	// is why this lives in the shared suite rather than a sqlite-only test.
	t.Run("TokensEstimated_round_trips", func(t *testing.T) {
		// Its OWN project: the sibling aggregate subtests count rows in
		// `project`, so adding a fixture there would fail them for a reason
		// that has nothing to do with what they assert.
		estProject := uniqueID("proj-est")
		estimated := persistence.TaskLLMUsage{
			ID: uniqueID("u"), ProjectID: estProject, StepID: "s-est",
			Role: "memory_embedder", Model: "embed-m",
			PromptTokens: 4096, Iterations: 1,
			Source:          persistence.TaskLLMUsageSourceMemoryEmbedder,
			TokensEstimated: true,
		}
		if err := repo.Record(ctx, &estimated); err != nil {
			t.Fatalf("Record estimated row: %v", err)
		}
		// A sibling row WITHOUT the flag, so the default-false half of this
		// assertion has something to bite on inside the isolated project.
		measured := persistence.TaskLLMUsage{
			ID: uniqueID("u"), ProjectID: estProject, StepID: "s-meas",
			Role: "memory_embedder", Model: "embed-m",
			PromptTokens: 1024, Iterations: 1,
			Source: persistence.TaskLLMUsageSourceMemoryEmbedder,
		}
		if err := repo.Record(ctx, &measured); err != nil {
			t.Fatalf("Record measured row: %v", err)
		}

		got, err := repo.List(ctx, persistence.TaskLLMUsageFilter{ProjectID: &estProject})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		var found *persistence.TaskLLMUsage
		for _, r := range got {
			if r.ID == estimated.ID {
				found = r
				break
			}
		}
		if found == nil {
			t.Fatalf("estimated row %s not returned by List", estimated.ID)
		}
		if !found.TokensEstimated {
			t.Error("TokensEstimated came back false — a derived count would masquerade as measured")
		}
		// And the default must be false, so pre-existing rows and every
		// provider-reported count keep reading as measured.
		for _, r := range got {
			if r.ID != estimated.ID && r.TokensEstimated {
				t.Errorf("row %s has TokensEstimated=true but was recorded without it", r.ID)
			}
		}
	})

	t.Run("SumCostByProject_returns_sum", func(t *testing.T) {
		total, err := repo.SumCostByProject(ctx, project, time.Time{}, time.Time{})
		if err != nil {
			t.Fatalf("SumCostByProject: %v", err)
		}
		want := 0.01 + 0.02 + 0.005
		// Compare with a tolerance — postgres SUM on float8 may
		// associate the addition in a different order than Go,
		// producing 0.034999999999999996 vs 0.035000000000000003
		// across runs. 1e-9 leaves us 7 decimals of headroom which
		// is far more than financial reporting cares about.
		if math.Abs(total-want) > 1e-9 {
			t.Errorf("SumCostByProject = %v, want %v (tolerance 1e-9)", total, want)
		}
	})

	t.Run("AggregateByRoleModel_groups_correctly", func(t *testing.T) {
		out, err := repo.AggregateByRoleModel(ctx, time.Time{}, time.Time{}, 10, project)
		if err != nil {
			t.Fatalf("AggregateByRoleModel: %v", err)
		}
		if len(out) != 2 {
			t.Fatalf("expected 2 (role, model) groups, got %d", len(out))
		}
	})

	// GitHub #1240: what the provider charged, what was calculated, and which
	// of them cost_usd is survive a write and a rewrite, and add up per source.
	t.Run("Cost_sources_round_trip_and_add_up", func(t *testing.T) {
		p := uniqueID("proj-cost")
		usd := func(v float64) *float64 { return &v }
		mk := func(source string, cost float64, computed, provider *float64) *persistence.TaskLLMUsage {
			return &persistence.TaskLLMUsage{ID: uniqueID("u-cost"), ProjectID: p, StepID: "s", Role: "worker", Model: "m",
				CostUSD: cost, ComputedCostUSD: computed, ProviderCostUSD: provider, CostSource: source}
		}
		charged := mk(persistence.CostSourceProvider, 0.25, usd(1), usd(0.25))
		for _, u := range []*persistence.TaskLLMUsage{
			charged,
			mk(persistence.CostSourceProvider, 0, usd(0.5), usd(0)), // a free model
			mk(persistence.CostSourceComputed, 3, usd(4), usd(1)),   // some calls charged
			mk(persistence.CostSourceNotional, 8, usd(8), nil),      // self-hosted
			mk("", 16, nil, nil), // from before the columns
		} {
			if err := repo.Record(ctx, u); err != nil {
				t.Fatalf("Record: %v", err)
			}
		}
		charged.ProviderCostUSD, charged.CostUSD, charged.ComputedCostUSD = usd(0.5), 0.5, usd(2)
		if err := repo.Upsert(ctx, charged); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		list, err := repo.List(ctx, persistence.TaskLLMUsageFilter{ProjectID: &p})
		if err != nil || len(list) != 5 {
			t.Fatalf("List: %d rows, %v", len(list), err)
		}
		for _, u := range list {
			switch {
			case u.ID == charged.ID:
				if u.ProviderCostUSD == nil || *u.ProviderCostUSD != 0.5 || u.ComputedCostUSD == nil || *u.ComputedCostUSD != 2 || u.CostSource != persistence.CostSourceProvider {
					t.Errorf("rewritten row = %+v", u)
				}
			case u.CostSource == "" && (u.ProviderCostUSD != nil || u.ComputedCostUSD != nil):
				t.Errorf("an unlabelled row gained a cost: %+v", u)
			}
		}
		start := time.Now().Add(-time.Hour)
		bySource, err := repo.AggregateBySource(ctx, start, time.Time{}, p)
		if err != nil || len(bySource) != 1 {
			t.Fatalf("AggregateBySource: %d rows, %v", len(bySource), err)
		}
		if s := bySource[0]; s.CostUSD != 27.5 || s.ProviderCostUSD != 1.5 || s.ComputedCostUSD != 2 || s.NotionalCostUSD != 8 {
			t.Errorf("by source = %+v, want 27.5 = 1.5 charged + 2 calculated + 8 self-hosted + 16 unlabelled", s)
		}
		// Charged 0.5+0+1, calculated for the same calls 2+0.5+2.
		byModel, err := repo.AggregateByRoleModel(ctx, start, time.Time{}, 10, p)
		if err != nil || len(byModel) != 1 {
			t.Fatalf("AggregateByRoleModel: %d rows, %v", len(byModel), err)
		}
		if m := byModel[0]; m.ProviderRows != 3 || m.ProviderCostUSD != 1.5 || m.ProviderDeltaUSD != -3 {
			t.Errorf("by model = %+v, want 3 rows, 1.5 charged, 3 less than calculated", m)
		}
	})

	// SQLite ignored these four filters and returned every row (found on
	// 2026-12-24 by GitHub #1288's judge, which took its own row for the
	// worker's).
	t.Run("List_applies_every_filter", func(t *testing.T) {
		own, exec, session, model, source := uniqueID("proj"), uniqueID("exec"), uniqueID("sess"), "m-a", "judge"
		for _, u := range []persistence.TaskLLMUsage{
			{ExecutionID: &exec, SessionID: &session, Model: model, Source: source}, {Model: "m-b", Source: "workflow_step"},
		} {
			u.ID, u.ProjectID, u.StepID, u.Role = uniqueID("u"), own, "s", "r"
			if err := repo.Record(ctx, &u); err != nil {
				t.Fatal(err)
			}
		}
		for name, filter := range map[string]persistence.TaskLLMUsageFilter{
			"execution": {ProjectID: &own, ExecutionID: &exec}, "session": {ProjectID: &own, SessionID: &session},
			"model": {ProjectID: &own, Model: &model}, "source": {ProjectID: &own, Source: &source},
		} {
			if rows, err := repo.List(ctx, filter); err != nil || len(rows) != 1 || rows[0].Model != model {
				t.Errorf("by %s: %d rows, %v", name, len(rows), err)
			}
		}
	})
	t.Run("Upsert_replaces_by_id", func(t *testing.T) {
		row := &persistence.TaskLLMUsage{
			ID: uniqueID("u-stream"), ProjectID: project, StepID: "s",
			Role: "worker", Model: "m", CostUSD: 0.001,
		}
		if err := repo.Upsert(ctx, row); err != nil {
			t.Fatalf("Upsert #1: %v", err)
		}
		row.CostUSD = 99.99
		if err := repo.Upsert(ctx, row); err != nil {
			t.Fatalf("Upsert #2: %v", err)
		}
		project := row.ProjectID
		filter := persistence.TaskLLMUsageFilter{ProjectID: &project}
		list, _ := repo.List(ctx, filter)
		var found bool
		for _, r := range list {
			if r.ID == row.ID && r.CostUSD == 99.99 {
				found = true
			}
		}
		if !found {
			t.Errorf("Upsert did not replace cost for id %s", row.ID)
		}
	})
}

// RunAutonomyEvaluationSuite exercises the autonomy-tick audit
// surface — Record / List / CountByOutcome.
func RunAutonomyEvaluationSuite(t *testing.T, repo persistence.AutonomyEvaluationRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	for _, outcome := range []string{"CREATED", "REJECTED", "CREATED", "DEDUPED"} {
		if err := repo.Record(ctx, &persistence.AutonomyEvaluation{
			ID: uniqueID("eval"), ProjectID: project, Outcome: outcome, Reason: "test",
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	t.Run("CountByOutcome_groups_correctly", func(t *testing.T) {
		counts, err := repo.CountByOutcome(ctx, project, time.Time{}, time.Time{})
		if err != nil {
			t.Fatalf("CountByOutcome: %v", err)
		}
		if counts["CREATED"] != 2 || counts["REJECTED"] != 1 || counts["DEDUPED"] != 1 {
			t.Errorf("counts = %v", counts)
		}
	})

	t.Run("List_filter_by_outcome_isolates_rows", func(t *testing.T) {
		outcome := "CREATED"
		list, err := repo.List(ctx, persistence.AutonomyEvaluationFilter{
			ProjectID: &project, Outcome: &outcome,
		})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(list) != 2 {
			t.Errorf("List = %d, want 2 CREATED rows", len(list))
		}
	})

	// GitHub #602 (design 11, amendment 2026-11-20, B7): an observe-mode
	// proposal stores the prompt it would have submitted, and the
	// WOULD_START filter reads it back on both drivers.
	t.Run("WouldStart_round_trips_proposed_prompt", func(t *testing.T) {
		wp := uniqueID("proj")
		if err := repo.Record(ctx, &persistence.AutonomyEvaluation{
			ID: uniqueID("eval"), ProjectID: wp, Outcome: persistence.AutonomyOutcomeWouldStart,
			Reason: "observe mode", ProposedPrompt: "Summarise the open issues labelled P1.",
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		if err := repo.Record(ctx, &persistence.AutonomyEvaluation{
			ID: uniqueID("eval"), ProjectID: wp, Outcome: "CREATED",
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		outcome := persistence.AutonomyOutcomeWouldStart
		list, err := repo.List(ctx, persistence.AutonomyEvaluationFilter{ProjectID: &wp, Outcome: &outcome})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(list) != 1 || list[0].ProposedPrompt != "Summarise the open issues labelled P1." {
			t.Fatalf("WOULD_START list = %+v, want one row carrying the proposed prompt", list)
		}
		// LatestByProject reads the same columns on both drivers (review
		// 1e98 finding 2): the newest row here is the CREATED one, so
		// record one more WOULD_START and read it back as the latest.
		if err := repo.Record(ctx, &persistence.AutonomyEvaluation{
			ID: uniqueID("eval"), ProjectID: wp, Outcome: persistence.AutonomyOutcomeWouldStart,
			ProposedPrompt: "latest proposal", CreatedAt: time.Now().UTC().Add(time.Minute),
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		latest, err := repo.LatestByProject(ctx)
		if err != nil {
			t.Fatalf("LatestByProject: %v", err)
		}
		if got := latest[wp]; got == nil || got.ProposedPrompt != "latest proposal" {
			t.Fatalf("LatestByProject[%s] = %+v, want the newest row with its proposed prompt", wp, got)
		}
		all, _ := repo.List(ctx, persistence.AutonomyEvaluationFilter{ProjectID: &wp})
		for _, e := range all {
			if e.Outcome == "CREATED" && e.ProposedPrompt != "" {
				t.Errorf("a CREATED row carries a proposed prompt %q", e.ProposedPrompt)
			}
		}
	})
}

// RunWebhookEventSuite exercises persistence.WebhookEventRepository.
// Both backends must agree on the project-scoped list + the filter
// dimensions (source, status).
func RunWebhookEventSuite(t *testing.T, repo persistence.WebhookEventRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	t.Run("List_orders_rows_of_one_time_by_id", func(t *testing.T) { // GitHub #1598, as for the tool audit
		own, prefix, at := uniqueID("p1598"), uniqueID("wh1598"), time.Now().UTC().Truncate(time.Second)
		for _, n := range []string{"2", "3", "1"} {
			if err := repo.Record(ctx, &persistence.WebhookEvent{ID: prefix + n, ProjectID: own, Source: "s", EventID: n, Status: "accepted", CreatedAt: at}); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := repo.List(ctx, persistence.WebhookEventFilter{ProjectID: &own, PageSize: 3})
		if err != nil || len(rows) != 3 || rows[0].ID != prefix+"3" || rows[2].ID != prefix+"1" {
			t.Fatalf("List = %v, %v; want 3, 2, 1", rows, err)
		}
	})

	t.Run("Record_then_List_returns_row", func(t *testing.T) {
		if err := repo.Record(ctx, &persistence.WebhookEvent{
			ID: uniqueID("wh"), ProjectID: project,
			Source: "github", Status: persistence.WebhookEventStatusAccepted,
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		list, err := repo.List(ctx, persistence.WebhookEventFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(list) != 1 {
			t.Fatalf("List = %d, want 1", len(list))
		}
	})

	t.Run("List_filter_by_status_isolates_rows", func(t *testing.T) {
		filterProj := uniqueID("proj")
		_ = repo.Record(ctx, &persistence.WebhookEvent{
			ID: uniqueID("wh"), ProjectID: filterProj, Source: "github",
			Status: persistence.WebhookEventStatusAccepted,
		})
		_ = repo.Record(ctx, &persistence.WebhookEvent{
			ID: uniqueID("wh"), ProjectID: filterProj, Source: "github",
			Status: persistence.WebhookEventStatusRejected,
		})
		status := persistence.WebhookEventStatusAccepted
		list, _ := repo.List(ctx, persistence.WebhookEventFilter{
			ProjectID: &filterProj, Status: &status,
		})
		if len(list) != 1 || list[0].Status != persistence.WebhookEventStatusAccepted {
			t.Errorf("status filter returned %v", list)
		}
	})
}

// seedTaskRow inserts a tasks-table row so child rows with FK
// constraints (postgres-side: scratchpad, telegram_threads, judge
// verdicts, post-mortems) can land cleanly. SQLite has FKs off in
// phase 2 so this is harmless there too. Returns the seeded task ID.
func seedTaskRow(t *testing.T, ctx context.Context, taskRepo persistence.TaskRepository) string {
	t.Helper()
	task := newQueuedTask(uniqueID("proj"))
	if err := taskRepo.Create(ctx, task); err != nil {
		t.Fatalf("seedTaskRow: %v", err)
	}
	return task.ID
}

// seedArtifactRow inserts an artifacts-table row so child tables
// with source_artifact_id FKs (memory_quarantine, ingest_queue) can
// land cleanly on Postgres. Returns the seeded artifact ID.
func seedArtifactRow(t *testing.T, ctx context.Context, artifactRepo persistence.ArtifactRepository, projectID string) string {
	t.Helper()
	a := &persistence.Artifact{
		ID:            uniqueID("art"),
		ProjectID:     projectID,
		Name:          "seed.txt",
		ArtifactClass: persistence.ArtifactClassOutput,
		StoragePath:   "seed/" + uniqueID("p"),
		CreatedAt:     time.Now().UTC(),
	}
	if err := artifactRepo.Create(ctx, a); err != nil {
		t.Fatalf("seedArtifactRow: %v", err)
	}
	return a.ID
}

// RunTaskScratchpadSuite — single-row-per-task upsert contract.
// Takes taskRepo so the suite can seed a parent task row (Postgres
// has FK task_scratchpad.task_id → tasks(id)).
func RunTaskScratchpadSuite(t *testing.T, repo persistence.TaskScratchpadRepository, taskRepo persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()
	taskID := seedTaskRow(t, ctx, taskRepo)

	t.Run("Get_miss_obeys_the_contract", func(t *testing.T) {
		AssertMissRepo(t, "TaskScratchpadRepository.Get", repo.Get)
	})

	t.Run("Get_unknown_returns_ErrNotFound", func(t *testing.T) {
		got, err := repo.Get(ctx, uniqueID("missing"))
		if !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("Get unknown: want ErrNotFound, got %v", err)
		}
		if got != nil {
			t.Errorf("Get unknown should return nil scratchpad, got %+v", got)
		}
	})

	t.Run("Upsert_replaces_existing_row", func(t *testing.T) {
		sp := &persistence.TaskScratchpad{
			TaskID:        taskID,
			Summary:       "first",
			Facts:         []byte(`{"a":1}`),
			OpenQuestions: []byte(`["q1"]`),
		}
		if err := repo.Upsert(ctx, sp); err != nil {
			t.Fatalf("Upsert#1: %v", err)
		}
		got, err := repo.Get(ctx, taskID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Summary != "first" {
			t.Errorf("Summary = %q", got.Summary)
		}
		sp.Summary = "second"
		if err := repo.Upsert(ctx, sp); err != nil {
			t.Fatalf("Upsert#2: %v", err)
		}
		got, _ = repo.Get(ctx, taskID)
		if got.Summary != "second" {
			t.Errorf("Upsert did not replace: %q", got.Summary)
		}
	})
}

// RunTelegramThreadSuite — Insert / GetByTask / GetByThread /
// MarkClosed contract + UNIQUE (chat_id, thread_id) safeguard.
// Takes taskRepo to satisfy the FK on telegram_task_threads.task_id.
func RunTelegramThreadSuite(t *testing.T, repo persistence.TelegramThreadRepository, taskRepo persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()
	taskID := seedTaskRow(t, ctx, taskRepo)
	// +1 so a UnixNano that happens to be a clean multiple of the
	// modulus never produces a zero id — the repo validator rejects
	// zero chat_id/thread_id as missing and the test flakes ~1/1k.
	chatID := time.Now().UnixNano()%100000 + 1
	threadID := time.Now().UnixNano()%1000 + 1

	t.Run("Insert_then_GetByTask_and_GetByThread_resolve", func(t *testing.T) {
		thread := &persistence.TelegramTaskThread{
			TaskID: taskID, ChatID: chatID, ThreadID: threadID,
			TopicName: "Task " + taskID,
		}
		if err := repo.Insert(ctx, thread); err != nil {
			t.Fatalf("Insert: %v", err)
		}
		byTask, err := repo.GetByTask(ctx, taskID)
		if err != nil {
			t.Fatalf("GetByTask: %v", err)
		}
		if byTask.ThreadID != threadID {
			t.Errorf("ThreadID = %d, want %d", byTask.ThreadID, threadID)
		}
		byThread, err := repo.GetByThread(ctx, chatID, threadID)
		if err != nil {
			t.Fatalf("GetByThread: %v", err)
		}
		if byThread.TaskID != taskID {
			t.Errorf("TaskID = %q", byThread.TaskID)
		}
	})

	t.Run("Insert_duplicate_pair_returns_ErrDuplicateKey", func(t *testing.T) {
		otherTask := seedTaskRow(t, ctx, taskRepo)
		dup := &persistence.TelegramTaskThread{
			TaskID: otherTask, ChatID: chatID, ThreadID: threadID,
			TopicName: "dup",
		}
		err := repo.Insert(ctx, dup)
		if err == nil {
			t.Fatal("expected ErrDuplicateKey on (chat_id, thread_id) reuse")
		}
		if !errors.Is(err, persistence.ErrDuplicateKey) {
			t.Fatalf("expected ErrDuplicateKey, got %v", err)
		}
	})

	t.Run("MarkClosed_stamps_closed_at_idempotent", func(t *testing.T) {
		taskID := seedTaskRow(t, ctx, taskRepo)
		_ = repo.Insert(ctx, &persistence.TelegramTaskThread{
			TaskID: taskID, ChatID: chatID + 1, ThreadID: threadID + 1,
			TopicName: "x",
		})
		if err := repo.MarkClosed(ctx, taskID); err != nil {
			t.Fatalf("MarkClosed: %v", err)
		}
		got, _ := repo.GetByTask(ctx, taskID)
		if got.ClosedAt == nil {
			t.Fatal("MarkClosed didn't stamp closed_at")
		}
		// Second call must be a no-op (not bump the timestamp).
		first := *got.ClosedAt
		if err := repo.MarkClosed(ctx, taskID); err != nil {
			t.Fatalf("MarkClosed #2: %v", err)
		}
		got, _ = repo.GetByTask(ctx, taskID)
		if !got.ClosedAt.Equal(first) {
			t.Errorf("idempotent MarkClosed shouldn't bump timestamp: %v vs %v",
				*got.ClosedAt, first)
		}
	})
}

// RunIntentVerdictSuite — two-tier verdict persistence contract.
func RunIntentVerdictSuite(t *testing.T, repo persistence.IntentVerdictRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	v := &persistence.IntentVerdict{
		ID:                      uniqueID("iv"),
		ProjectID:               project,
		ToolName:                "place_order",
		HeuristicRisk:           "medium",
		HeuristicConfidence:     0.7,
		HeuristicRecommendation: "approve",
		HeuristicReasoning:      "first heuristic",
		FinalRisk:               "medium",
		FinalRecommendation:     "approve",
	}

	t.Run("Insert_then_ListRecent_returns_row", func(t *testing.T) {
		if err := repo.Insert(ctx, v); err != nil {
			t.Fatalf("Insert: %v", err)
		}
		got, err := repo.ListRecent(ctx, project, 10)
		if err != nil {
			t.Fatalf("ListRecent: %v", err)
		}
		if len(got) != 1 || got[0].ID != v.ID {
			t.Fatalf("ListRecent = %v", got)
		}
	})

	t.Run("UpdateLLMRefinement_fills_async_columns", func(t *testing.T) {
		llmRisk := "high"
		llmRec := "deny"
		v.LLMRisk = &llmRisk
		v.LLMRecommendation = &llmRec
		if err := repo.UpdateLLMRefinement(ctx, v); err != nil {
			t.Fatalf("UpdateLLMRefinement: %v", err)
		}
		got, _ := repo.ListRecent(ctx, project, 10)
		if got[0].LLMRisk == nil || *got[0].LLMRisk != "high" {
			t.Errorf("LLMRisk = %v", got[0].LLMRisk)
		}
		if got[0].RefinedAt == nil {
			t.Error("RefinedAt should be set after UpdateLLMRefinement")
		}
	})
}

// RunTaskJudgeVerdictSuite — one verdict per task + idempotency.
// Takes taskRepo so the FK on task_judge_verdicts.task_id resolves.
func RunTaskJudgeVerdictSuite(t *testing.T, repo persistence.TaskJudgeVerdictRepository, taskRepo persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()
	taskID := seedTaskRow(t, ctx, taskRepo)

	v := &persistence.TaskJudgeVerdict{
		ID: uniqueID("jv"), ProjectID: uniqueID("proj"), TaskID: taskID,
		Role: "judge", Model: "claude-opus", Verdict: "factual",
		Signals: []byte(`{"score":0.9}`),
	}
	project := v.ProjectID

	t.Run("Record_then_GetByTask_round_trips", func(t *testing.T) {
		if err := repo.Record(ctx, v); err != nil {
			t.Fatalf("Record: %v", err)
		}
		got, err := repo.GetByTask(ctx, taskID)
		if err != nil {
			t.Fatalf("GetByTask: %v", err)
		}
		if got.ID != v.ID {
			t.Errorf("ID mismatch: %s vs %s", got.ID, v.ID)
		}
		// JSON-parse both for comparison; Postgres normalizes
		// JSONB whitespace ('{"score":0.9}' → '{"score": 0.9}'),
		// so byte-for-byte comparison would diverge across backends.
		var wantSig, gotSig map[string]any
		_ = json.Unmarshal(v.Signals, &wantSig)
		_ = json.Unmarshal(got.Signals, &gotSig)
		if !reflect.DeepEqual(wantSig, gotSig) {
			t.Errorf("Signals round-trip lost data: %s vs %s", got.Signals, v.Signals)
		}
	})

	t.Run("Record_second_verdict_for_same_task_returns_ErrDuplicateKey", func(t *testing.T) {
		err := repo.Record(ctx, &persistence.TaskJudgeVerdict{
			ID: uniqueID("jv"), ProjectID: project, TaskID: taskID,
			Role: "judge", Model: "claude-opus", Verdict: "factual",
		})
		if err == nil {
			t.Fatal("expected ErrDuplicateKey on second Record for same task")
		}
		if err != persistence.ErrDuplicateKey {
			t.Errorf("expected ErrDuplicateKey, got %v", err)
		}
	})

	t.Run("ListRecent_with_empty_project_returns_global", func(t *testing.T) {
		got, err := repo.ListRecent(ctx, "", 100)
		if err != nil {
			t.Fatalf("ListRecent: %v", err)
		}
		var found bool
		for _, r := range got {
			if r.ID == v.ID {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("global ListRecent didn't include the recorded verdict")
		}
	})

	// GitHub #369, outcome-quality LLD S8.11 row 8a: the verdict row carries
	// why the judge did not decide on full evidence. Before the column, an
	// llm_* or evidence_incomplete row was told apart only by a metric label
	// and the summary text. Every read path returns it; a full-evidence row
	// (FailureClass empty) reads back empty, i.e. NULL.
	t.Run("FailureClass_round_trips_on_every_read_path", func(t *testing.T) {
		failedTask := seedTaskRow(t, ctx, taskRepo)
		failed := &persistence.TaskJudgeVerdict{
			ID: uniqueID("jv"), ProjectID: project, TaskID: failedTask,
			Role: "judge", Model: "claude-opus", Verdict: persistence.JudgeVerdictAbstain,
			FailureClass: "llm_timeout",
			RecordedAt:   time.Now().UTC(),
		}
		if err := repo.Record(ctx, failed); err != nil {
			t.Fatalf("Record: %v", err)
		}
		got, err := repo.GetByTask(ctx, failedTask)
		if err != nil {
			t.Fatalf("GetByTask: %v", err)
		}
		if got.FailureClass != "llm_timeout" {
			t.Errorf("GetByTask FailureClass = %q, want llm_timeout", got.FailureClass)
		}
		if full, err := repo.GetByTask(ctx, taskID); err != nil {
			t.Fatalf("GetByTask full-evidence row: %v", err)
		} else if full.FailureClass != "" {
			t.Errorf("full-evidence row FailureClass = %q, want empty (NULL)", full.FailureClass)
		}
		check := func(name string, rows []*persistence.TaskJudgeVerdict) {
			t.Helper()
			for _, r := range rows {
				if r.ID == failed.ID {
					if r.FailureClass != "llm_timeout" {
						t.Errorf("%s FailureClass = %q, want llm_timeout", name, r.FailureClass)
					}
					return
				}
			}
			t.Errorf("%s did not return the failed verdict", name)
		}
		recent, err := repo.ListRecent(ctx, project, 100)
		if err != nil {
			t.Fatalf("ListRecent: %v", err)
		}
		check("ListRecent", recent)
		since, err := repo.ListRecentSince(ctx, project, time.Now().Add(-time.Hour), 100)
		if err != nil {
			t.Fatalf("ListRecentSince: %v", err)
		}
		check("ListRecentSince", since)
	})
}

// RunTaskPostMortemSuite — last-write-wins upsert contract.
// Takes taskRepo so the FK on task_post_mortems.task_id resolves.
func RunTaskPostMortemSuite(t *testing.T, repo persistence.TaskPostMortemRepository, taskRepo persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()
	taskID := seedTaskRow(t, ctx, taskRepo)

	pm := &persistence.TaskPostMortem{
		TaskID: taskID, ProjectID: uniqueID("proj"),
		Summary: "first", Model: "claude-opus",
	}

	t.Run("Record_then_Get_round_trips", func(t *testing.T) {
		if err := repo.Record(ctx, pm); err != nil {
			t.Fatalf("Record: %v", err)
		}
		got, err := repo.Get(ctx, taskID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Summary != "first" {
			t.Errorf("Summary = %q", got.Summary)
		}
	})

	t.Run("Get_unknown_returns_ErrNotFound", func(t *testing.T) {
		_, err := repo.Get(ctx, uniqueID("missing"))
		if err == nil {
			t.Fatal("expected ErrNotFound")
		}
		if err.Error() != persistence.ErrNotFound.Error() {
			t.Errorf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("Record_second_time_replaces_row", func(t *testing.T) {
		pm.Summary = "second"
		if err := repo.Record(ctx, pm); err != nil {
			t.Fatalf("Record#2: %v", err)
		}
		got, _ := repo.Get(ctx, taskID)
		if got.Summary != "second" {
			t.Errorf("upsert did not replace: %q", got.Summary)
		}
	})
}

// RunMemoryRetrievalAuditSuite — Record-only contract. The
// FeedbackStats + UnretrievedChunkIDs paths need a seeded
// project_memory_chunks table, which is cross-table state the
// shared suite doesn't manage. Per-backend tests cover those.
func RunMemoryRetrievalAuditSuite(t *testing.T, repo persistence.MemoryRetrievalAuditRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	t.Run("Record_persists_chunk_ids_array", func(t *testing.T) {
		audit := &persistence.MemoryRetrievalAudit{
			ProjectID: project,
			Query:     "what is x",
			ChunkIDs:  []string{"c1", "c2"},
		}
		if err := repo.Record(ctx, audit); err != nil {
			t.Fatalf("Record: %v", err)
		}
		if audit.ID == "" {
			t.Error("Record should populate ID when caller leaves empty")
		}
	})
}

// RunTradingOrderSuite exercises the broker→daemon audit channel's
// load-bearing identity-mismatch safeguard. A divergence here would
// re-open the NVDA bookkeeping corruption class.
func RunTradingOrderSuite(t *testing.T, repo persistence.TradingOrderRepository) {
	t.Helper()
	ctx := context.Background()
	limit := 178.50
	order := &persistence.TradingOrder{
		ID:             uniqueID("ord"),
		ProjectID:      uniqueID("proj"),
		IdempotencyKey: uniqueID("idem"),
		Mode:           "paper",
		Symbol:         "AAPL",
		Action:         "buy",
		OrderType:      "LMT",
		Qty:            6.0,
		LimitPrice:     &limit,
		TimeInForce:    "DAY",
		Status:         "submitted",
	}

	t.Run("Record_then_List_returns_row", func(t *testing.T) {
		if err := repo.Record(ctx, order); err != nil {
			t.Fatalf("Record: %v", err)
		}
		project := order.ProjectID
		list, err := repo.List(ctx, persistence.TradingOrderFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(list) != 1 || list[0].ID != order.ID {
			t.Fatalf("List returned %+v", list)
		}
	})

	t.Run("Record_same_identity_merges_status", func(t *testing.T) {
		order.Status = "filled"
		if err := repo.Record(ctx, order); err != nil {
			t.Fatalf("Record (same idem, same identity): %v", err)
		}
		project := order.ProjectID
		list, _ := repo.List(ctx, persistence.TradingOrderFilter{ProjectID: &project})
		if list[0].Status != "filled" {
			t.Errorf("status not merged: %s", list[0].Status)
		}
	})

	t.Run("Record_identity_mismatch_returns_ErrOrderIdentityMismatch", func(t *testing.T) {
		bad := &persistence.TradingOrder{
			ID:             uniqueID("ord"),
			ProjectID:      order.ProjectID,
			IdempotencyKey: order.IdempotencyKey,
			Mode:           "paper",
			Symbol:         "MSFT", // different from AAPL
			Action:         "buy",
			OrderType:      "LMT",
			Qty:            6.0,
			LimitPrice:     &limit,
			Status:         "submitted",
		}
		err := repo.Record(ctx, bad)
		if err == nil {
			t.Fatal("expected identity-mismatch error")
		}
		if !errors.Is(err, persistence.ErrOrderIdentityMismatch) {
			t.Fatalf("expected ErrOrderIdentityMismatch, got %v", err)
		}
	})

	t.Run("Record_is_monotonic", func(t *testing.T) { tradingOrderMonotonic(t, repo) })
}

// tradingOrderMonotonic pins the upsert's forward-only rule (trading-fill
// reconciliation design, finding #7 correction, 2026-09-24): every status
// row for an order upserts ONE row, so a stale row arriving late — a journal
// replay, a retried partial landing after filled — must not rewind it. The
// fill count only grows; a final status is sticky against a non-final one;
// final-to-final corrections (boot reconcile's cancelled -> filled) apply.
func tradingOrderMonotonic(t *testing.T, repo persistence.TradingOrderRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	base := persistence.TradingOrder{
		ID: uniqueID("ord"), ProjectID: project, IdempotencyKey: uniqueID("idem"), Mode: "paper",
		Symbol: "SAP", Action: "BUY", OrderType: "LMT", Qty: 10, TimeInForce: "DAY",
	}
	record := func(status, reason string, filled float64) {
		t.Helper()
		row := base
		row.ID = status + "-" + base.IdempotencyKey
		row.Status, row.LastStatusReason, row.FilledQty = status, reason, filled
		if err := repo.Record(ctx, &row); err != nil {
			t.Fatalf("Record %s: %v", status, err)
		}
	}
	read := func() *persistence.TradingOrder {
		t.Helper()
		list, err := repo.List(ctx, persistence.TradingOrderFilter{ProjectID: &project})
		if err != nil || len(list) != 1 {
			t.Fatalf("want exactly one row per order, got %d (%v)", len(list), err)
		}
		return list[0]
	}
	record("submitted", "", 0)
	record("partial", "", 4)
	record("filled", "", 10)
	record("partial", "", 4) // the stale partial, replayed late
	if got := read(); got.Status != "filled" || got.FilledQty != 10 {
		t.Fatalf("a late partial rewound the order: status %s filled %v", got.Status, got.FilledQty)
	}
	record("submitted", "trigger", 0)
	if got := read(); got.Status != "filled" || got.LastStatusReason != "" || got.FilledQty != 10 {
		t.Fatalf("a late submitted rewound the order: %s %q %v", got.Status, got.LastStatusReason, got.FilledQty)
	}

	// Final -> final is a correction and applies.
	base.IdempotencyKey = uniqueID("idem")
	record("cancelled", "boot_reconcile: broker reports cancelled", 0)
	record("filled", "boot_reconcile: broker reports filled", 10)
	if got := read2(t, repo, project, base.IdempotencyKey); got.Status != "filled" || got.FilledQty != 10 {
		t.Fatalf("a final-to-final correction was refused: %s %v", got.Status, got.FilledQty)
	}

	// A late orphaned does not rewind a cancelled row.
	base.IdempotencyKey = uniqueID("idem")
	record("cancelled", "agent_cancel_request", 0)
	record("orphaned", "boot_reconcile: broker did not recognise", 0)
	if got := read2(t, repo, project, base.IdempotencyKey); got.Status != "cancelled" || got.LastStatusReason != "agent_cancel_request" {
		t.Fatalf("a late orphaned rewound a cancelled row: %s %q", got.Status, got.LastStatusReason)
	}

	// orphaned is a placeholder: an authoritative final status replaces it.
	base.IdempotencyKey = uniqueID("idem")
	record("orphaned", "boot_reconcile: broker did not recognise", 0)
	record("filled", "boot_reconcile: broker reports filled", 10)
	if got := read2(t, repo, project, base.IdempotencyKey); got.Status != "filled" || got.FilledQty != 10 {
		t.Fatalf("orphaned -> filled did not apply: %s %v", got.Status, got.FilledQty)
	}
}

func read2(t *testing.T, repo persistence.TradingOrderRepository, project, idem string) *persistence.TradingOrder {
	t.Helper()
	list, err := repo.List(context.Background(), persistence.TradingOrderFilter{ProjectID: &project})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range list {
		if o.IdempotencyKey == idem {
			return o
		}
	}
	t.Fatalf("no row for %s", idem)
	return nil
}

// RunTradingFillSuite — fill ingestion + SumVolume. INSERT OR
// IGNORE idempotency on (id) pinned with a retry-same-fill case.
// Takes orderRepo so the FK on trading_fills.order_id resolves.
func RunTradingFillSuite(t *testing.T, repo persistence.TradingFillRepository, orderRepo persistence.TradingOrderRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	// Seed the two parent orders so the FK on trading_fills.order_id
	// resolves on Postgres. SQLite has FKs off in phase 2; the seed
	// is harmless there.
	seedOrder := func(orderID, symbol string) {
		t.Helper()
		if err := orderRepo.Record(ctx, &persistence.TradingOrder{
			ID:             orderID,
			ProjectID:      project,
			IdempotencyKey: uniqueID("idem"),
			Mode:           "paper",
			Symbol:         symbol,
			Action:         "buy",
			OrderType:      "MKT",
			Qty:            10,
			TimeInForce:    "DAY",
			Status:         "submitted",
		}); err != nil {
			t.Fatalf("seed order %s: %v", orderID, err)
		}
	}
	order1 := uniqueID("ord")
	order2 := uniqueID("ord")
	seedOrder(order1, "AAPL")
	seedOrder(order2, "MSFT")

	commission := 0.02
	fills := []persistence.TradingFill{
		{ID: uniqueID("f"), OrderID: order1, ProjectID: project, Symbol: "AAPL", Qty: 6, Price: 178.50, CommissionUSD: &commission},
		{ID: uniqueID("f"), OrderID: order1, ProjectID: project, Symbol: "AAPL", Qty: 4, Price: 179.00, CommissionUSD: &commission},
		{ID: uniqueID("f"), OrderID: order2, ProjectID: project, Symbol: "MSFT", Qty: 10, Price: 400, CommissionUSD: nil},
	}

	t.Run("Record_then_List_returns_rows", func(t *testing.T) {
		for i := range fills {
			if err := repo.Record(ctx, &fills[i]); err != nil {
				t.Fatalf("Record %s: %v", fills[i].ID, err)
			}
		}
		got, err := repo.List(ctx, persistence.TradingFillFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("List = %d, want 3", len(got))
		}
	})

	t.Run("Record_retry_same_id_is_noop", func(t *testing.T) {
		if err := repo.Record(ctx, &fills[0]); err != nil {
			t.Fatalf("retry: %v", err)
		}
		got, _ := repo.List(ctx, persistence.TradingFillFilter{ProjectID: &project})
		if len(got) != 3 {
			t.Errorf("retry created a duplicate: %d rows", len(got))
		}
	})

	t.Run("SumVolume_returns_qty_times_price_sum", func(t *testing.T) {
		volume, err := repo.SumVolume(ctx, persistence.TradingFillFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("SumVolume: %v", err)
		}
		want := 6*178.50 + 4*179.00 + 10*400.0
		if volume != want {
			t.Errorf("SumVolume = %v, want %v", volume, want)
		}
	})
	// GitHub #823 (trading-fill-reconciliation design, Amendment
	// 2026-11-18): an order's filled_qty follows the fills the daemon
	// stores, so a TRAIL stop-out whose broker row carried no count still
	// starts the rule engine's re-entry cooldown. Found at: production
	// (13 filled rows at 0, 2026-11-18); tested here at integration on both
	// drivers (the pgvector lane runs this suite on Postgres).
	t.Run("FilledQty_follows_the_stored_fills_823", func(t *testing.T) {
		orderQty := func(id string) float64 {
			t.Helper()
			rows, err := orderRepo.List(ctx, persistence.TradingOrderFilter{ProjectID: &project, PageSize: 500})
			if err != nil {
				t.Fatalf("list orders: %v", err)
			}
			for _, o := range rows {
				if o.ID == id {
					return o.FilledQty
				}
			}
			t.Fatalf("order %s not found", id)
			return 0
		}
		record := func(id string, qty float64, status string, filled float64) {
			t.Helper()
			if err := orderRepo.Record(ctx, &persistence.TradingOrder{
				ID: id, ProjectID: project, IdempotencyKey: id, Mode: "paper", Symbol: "SAP",
				Action: "SELL", OrderType: "TRAIL", Qty: qty, TimeInForce: "GTC", Status: status, FilledQty: filled,
			}); err != nil {
				t.Fatalf("record %s: %v", id, err)
			}
		}
		fill := func(id, orderID string, qty float64) {
			t.Helper()
			if err := repo.Record(ctx, &persistence.TradingFill{
				ID: id, OrderID: orderID, ProjectID: project, Symbol: "SAP", Qty: qty, Price: 224, Source: "broker_reconcile",
			}); err != nil {
				t.Fatalf("insert fill %s: %v", id, err)
			}
		}

		stop := uniqueID("ord")
		record(stop, 4, "filled", 0) // the broker's filled row, with no count
		fill(uniqueID("fill"), stop, 4)
		if got := orderQty(stop); got != 4 {
			t.Fatalf("filled_qty after the stop's fill = %v, want 4", got)
		}
		record(stop, 4, "filled", 0) // a later count-less row does not lower it
		if got := orderQty(stop); got != 4 {
			t.Fatalf("filled_qty after a count-less re-send = %v, want 4", got)
		}

		partial := uniqueID("ord")
		record(partial, 10, "partial", 0)
		fill(uniqueID("fill"), partial, 3)
		fill(uniqueID("fill"), partial, 2)
		if got := orderQty(partial); got != 5 {
			t.Fatalf("filled_qty after two partial fills = %v, want 5", got)
		}

		over := uniqueID("ord")
		record(over, 2, "filled", 0)
		fill(uniqueID("fill"), over, 3) // a sum above qty is a mismatch, never stored
		if got := orderQty(over); got != 0 {
			t.Fatalf("filled_qty after a fill above qty = %v, want 0 (left as the broker sent it)", got)
		}
	})
}

// RunTradingSafetyEventSuite — append-only safety event log,
// idempotent retries on (id).
func RunTradingSafetyEventSuite(t *testing.T, repo persistence.TradingSafetyEventRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	t.Run("Record_idempotent_and_List_returns_row", func(t *testing.T) {
		event := &persistence.TradingSafetyEvent{
			ID: uniqueID("evt"), ProjectID: project,
			Kind: "breaker_trip", Severity: "alert",
			Detail: []byte(`{"window_pct":-0.05}`),
		}
		if err := repo.Record(ctx, event); err != nil {
			t.Fatalf("Record: %v", err)
		}
		// Idempotent retry — INSERT OR IGNORE.
		if err := repo.Record(ctx, event); err != nil {
			t.Fatalf("Record retry: %v", err)
		}
		rows, err := repo.List(ctx, persistence.TradingSafetyEventFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("List = %d, want 1 (retry collapsed)", len(rows))
		}
		// JSON detail round-trips with possible whitespace
		// normalization on Postgres.
		var wantD, gotD map[string]any
		_ = json.Unmarshal(event.Detail, &wantD)
		_ = json.Unmarshal(rows[0].Detail, &gotD)
		if !reflect.DeepEqual(wantD, gotD) {
			t.Errorf("Detail round-trip mismatch: %s", rows[0].Detail)
		}
	})

	t.Run("Count_matches_list_length", func(t *testing.T) {
		n, err := repo.Count(ctx, persistence.TradingSafetyEventFilter{ProjectID: &project})
		if err != nil {
			t.Fatalf("Count: %v", err)
		}
		if n != 1 {
			t.Errorf("Count = %d, want 1", n)
		}
	})

	t.Run("List_filter_by_kind", func(t *testing.T) {
		kind := "breaker_trip"
		rows, _ := repo.List(ctx, persistence.TradingSafetyEventFilter{
			ProjectID: &project, Kind: &kind,
		})
		if len(rows) != 1 {
			t.Errorf("kind filter returned %d rows, want 1", len(rows))
		}
	})
}

// RunExecutionStepOutcomeSuite — Record/Finalize lifecycle for
// the outcome row that drives the spend-quality dashboards. Both
// backends must agree on FinalizePending's "find newest pending"
// pickup + SweepPending's batch finalize.
func RunExecutionStepOutcomeSuite(t *testing.T, repo persistence.ExecutionStepOutcomeRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	exec := uniqueID("exec")

	// container_memory_peak_bytes (agent container memory limits design
	// §2.3a): the agent's reported cgroup high-water mark. A real peak can
	// exceed 2^31 (the 2026-09 git format-patch runaway reached 2.99 GB), and
	// NULL means "not reported", which is not 0.
	t.Run("ContainerMemoryPeak_round_trips", func(t *testing.T) {
		peakExec, peakProject := uniqueID("exec"), uniqueID("proj")
		big := int64(2_990_000_000)
		for _, c := range []struct {
			step string
			peak *int64
		}{{"peak", &big}, {"none", nil}} {
			if err := repo.Record(ctx, &persistence.ExecutionStepOutcome{
				ID: uniqueID("oc"), ProjectID: peakProject, TaskID: uniqueID("t"), ExecutionID: peakExec,
				StepID: c.step, Role: "worker", Model: "m", Outcome: "ok",
				ContainerMemoryPeakBytes: c.peak, RecordedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatalf("Record %s: %v", c.step, err)
			}
		}
		got, err := repo.List(ctx, persistence.ExecutionStepOutcomeFilter{ExecutionIDs: []string{peakExec}})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		seen := 0
		for _, o := range got {
			switch o.StepID {
			case "peak":
				seen++
				if o.ContainerMemoryPeakBytes == nil || *o.ContainerMemoryPeakBytes != big {
					t.Fatalf("peak = %v, want %d", o.ContainerMemoryPeakBytes, big)
				}
			case "none":
				seen++
				if o.ContainerMemoryPeakBytes != nil {
					t.Fatalf("an unreported peak came back as %d, want NULL", *o.ContainerMemoryPeakBytes)
				}
			}
		}
		if seen != 2 {
			t.Fatalf("listed %d of the 2 rows", seen)
		}
	})

	// GitHub #954 (instincts design 2026-11-28): the verdict a step reports
	// about the project's own tests, and the workflow it ran in, round-trip;
	// NULL stays empty; HasTestVerdict lists only rows with a verdict, newest
	// first like every List.
	t.Run("TestVerdict_and_WorkflowID_round_trip_954", func(t *testing.T) {
		vExec, vProject := uniqueID("exec"), uniqueID("proj")
		base := time.Now().UTC()
		for i, c := range []struct{ step, verdict, wf string }{
			{"implement", "", "dev-pipeline"}, {"test", "failed", "dev-pipeline"},
			{"test", "passed", "dev-pipeline"}, {"legacy", "", ""},
		} {
			if err := repo.Record(ctx, &persistence.ExecutionStepOutcome{
				ID: uniqueID("oc"), ProjectID: vProject, TaskID: uniqueID("t"), ExecutionID: vExec,
				StepID: c.step, Role: "worker", Model: "m", Outcome: "ok",
				TestVerdict: c.verdict, WorkflowID: c.wf, RecordedAt: base.Add(time.Duration(i) * time.Millisecond),
			}); err != nil {
				t.Fatalf("Record %s: %v", c.step, err)
			}
		}
		all, err := repo.List(ctx, persistence.ExecutionStepOutcomeFilter{ExecutionIDs: []string{vExec}})
		if err != nil || len(all) != 4 {
			t.Fatalf("List = %d rows, %v; want 4", len(all), err)
		}
		for _, o := range all {
			if o.StepID == "legacy" && (o.TestVerdict != "" || o.WorkflowID != "") {
				t.Errorf("a row without verdict or workflow came back as %q, %q", o.TestVerdict, o.WorkflowID)
			}
			if o.StepID == "implement" && (o.TestVerdict != "" || o.WorkflowID != "dev-pipeline") {
				t.Errorf("implement came back as verdict %q, workflow %q", o.TestVerdict, o.WorkflowID)
			}
		}
		verdicts, err := repo.List(ctx, persistence.ExecutionStepOutcomeFilter{ExecutionID: &vExec, HasTestVerdict: true})
		if err != nil {
			t.Fatalf("List HasTestVerdict: %v", err)
		}
		if len(verdicts) != 2 || verdicts[0].TestVerdict != "passed" || verdicts[1].TestVerdict != "failed" {
			got := []string{}
			for _, o := range verdicts {
				got = append(got, o.TestVerdict)
			}
			t.Fatalf("HasTestVerdict rows = %v, want [passed failed] (newest first)", got)
		}
	})

	t.Run("Record_Finalize_Sweep_lifecycle", func(t *testing.T) {
		// Two pending rows under one execution.
		for i, step := range []string{"s1", "s2"} {
			if err := repo.Record(ctx, &persistence.ExecutionStepOutcome{
				ID:          uniqueID("oc"),
				ProjectID:   project,
				TaskID:      uniqueID("t"),
				ExecutionID: exec,
				StepID:      step,
				Role:        "worker",
				Model:       "m",
				Outcome:     "pending_validation",
				RecordedAt:  time.Now().UTC().Add(time.Duration(i) * time.Millisecond),
			}); err != nil {
				t.Fatalf("Record %s: %v", step, err)
			}
		}
		role, model, err := repo.FinalizePending(ctx, exec, "s1", "ok", "", "", nil)
		if err != nil {
			t.Fatalf("FinalizePending: %v", err)
		}
		if role != "worker" || model != "m" {
			t.Errorf("FinalizePending returned (%q, %q), want (worker, m)", role, model)
		}
		swept, err := repo.SweepPending(ctx, exec, "ok")
		if err != nil {
			t.Fatalf("SweepPending: %v", err)
		}
		if len(swept) != 1 || swept[0].StepID != "s2" {
			t.Fatalf("SweepPending returned %v", swept)
		}
	})

	t.Run("CountByRoleModelOutcome_groups_ok_rows", func(t *testing.T) {
		counts, err := repo.CountByRoleModelOutcome(ctx, "ok", time.Time{}, time.Time{}, project)
		if err != nil {
			t.Fatalf("CountByRoleModelOutcome: %v", err)
		}
		if len(counts) != 1 || counts[0].Count != 2 {
			t.Errorf("expected one (worker, m) row with count 2, got %+v", counts)
		}
	})

	// FinalizePending_is_CAS is the hardening regression (2026-06-15,
	// memory LLD review batch 4): once a pending row is finalized, a
	// second finalize of the same (execution, step) must be a no-op
	// (ErrNotFound), not a last-write-wins overwrite of the terminal
	// outcome. Two siblings racing to finalize a shared parent pending
	// row hit exactly this.
	t.Run("FinalizePending_is_CAS", func(t *testing.T) {
		exec2 := uniqueID("exec")
		if err := repo.Record(ctx, &persistence.ExecutionStepOutcome{
			ID:          uniqueID("oc"),
			ProjectID:   project,
			TaskID:      uniqueID("t"),
			ExecutionID: exec2,
			StepID:      "s1",
			Role:        "worker",
			Model:       "m",
			Outcome:     "pending_validation",
			RecordedAt:  time.Now().UTC(),
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		if _, _, err := repo.FinalizePending(ctx, exec2, "s1", "ok", "", "", nil); err != nil {
			t.Fatalf("first FinalizePending: %v", err)
		}
		// Second finalize (the losing sibling) must not overwrite.
		_, _, err := repo.FinalizePending(ctx, exec2, "s1", "error", "boom", "d", nil)
		if !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("second FinalizePending err = %v, want ErrNotFound (CAS rejects overwrite)", err)
		}
	})

	// Migration-106 budget-stamp round-trip (instinct ↔ tool-budget seam).
	// Two sub-cases: (a) all three columns set on an agent-step row, and
	// (b) all three left NULL (non-agent step / pre-migration row).
	t.Run("BudgetStamp_roundtrip_set", func(t *testing.T) {
		eff := 120
		used := 43
		id := uniqueID("oc")
		tier := "complex"
		if err := repo.Record(ctx, &persistence.ExecutionStepOutcome{
			ID:                  id,
			ProjectID:           project,
			TaskID:              uniqueID("t"),
			ExecutionID:         uniqueID("exec"),
			StepID:              "agent-s1",
			Role:                "coder",
			Model:               "m",
			Outcome:             "ok",
			RecordedAt:          time.Now().UTC(),
			ComplexityTier:      tier,
			EffectiveToolBudget: &eff,
			ToolCallsUsed:       &used,
			AgentImageID:        "sha256:agent-image",
		}); err != nil {
			t.Fatalf("Record (budget set): %v", err)
		}
		rows, err := repo.List(ctx, persistence.ExecutionStepOutcomeFilter{
			StepID: &[]string{"agent-s1"}[0],
		})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		var got *persistence.ExecutionStepOutcome
		for _, r := range rows {
			if r.ID == id {
				got = r
				break
			}
		}
		if got == nil {
			t.Fatalf("row %s not found in List result", id)
		}
		if got.ComplexityTier != tier {
			t.Errorf("ComplexityTier: got %q, want %q", got.ComplexityTier, tier)
		}
		if got.EffectiveToolBudget == nil || *got.EffectiveToolBudget != eff {
			t.Errorf("EffectiveToolBudget: got %v, want %d", got.EffectiveToolBudget, eff)
		}
		if got.ToolCallsUsed == nil || *got.ToolCallsUsed != used {
			t.Errorf("ToolCallsUsed: got %v, want %d", got.ToolCallsUsed, used)
		}
		if got.AgentImageID != "sha256:agent-image" {
			t.Errorf("AgentImageID: got %q", got.AgentImageID)
		}
	})

	t.Run("BudgetStamp_roundtrip_null", func(t *testing.T) {
		id := uniqueID("oc")
		stepID := "gate-s2-" + id
		if err := repo.Record(ctx, &persistence.ExecutionStepOutcome{
			ID:          id,
			ProjectID:   project,
			TaskID:      uniqueID("t"),
			ExecutionID: uniqueID("exec"),
			StepID:      stepID,
			Role:        "gate",
			Model:       "",
			Outcome:     "ok",
			RecordedAt:  time.Now().UTC(),
			// ComplexityTier, EffectiveToolBudget, ToolCallsUsed intentionally zero/nil
		}); err != nil {
			t.Fatalf("Record (budget null): %v", err)
		}
		rows, err := repo.List(ctx, persistence.ExecutionStepOutcomeFilter{
			StepID: &stepID,
		})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		var got *persistence.ExecutionStepOutcome
		for _, r := range rows {
			if r.ID == id {
				got = r
				break
			}
		}
		if got == nil {
			t.Fatalf("row %s not found in List result", id)
		}
		if got.ComplexityTier != "" {
			t.Errorf("ComplexityTier: got %q, want empty (NULL)", got.ComplexityTier)
		}
		if got.EffectiveToolBudget != nil {
			t.Errorf("EffectiveToolBudget: got %v, want nil (NULL)", got.EffectiveToolBudget)
		}
		if got.ToolCallsUsed != nil {
			t.Errorf("ToolCallsUsed: got %v, want nil (NULL)", got.ToolCallsUsed)
		}
	})

	// Migration-137 taint-lineage round-trip + TaintedStepsForTasks batch query.
	// Covers: the three columns round-trip; an Unknown-only row (used=true,
	// requires_review=false) IS returned by the batch query (F3); a batch over
	// multiple task IDs returns each task's tainted rows; and an untainted row is
	// NOT returned (the partial index excludes it).
	t.Run("TaintLineage_roundtrip_and_batch", func(t *testing.T) {
		taskHigh := uniqueID("t-high")
		taskUnknown := uniqueID("t-unk")
		taskClean := uniqueID("t-clean")
		execT := uniqueID("exec")
		highBlob := []byte(`[{"tool":"web_fetch","ref":"https://a.example","severity":2}]`)
		unkBlob := []byte(`[{"tool":"weird","ref":"weird","severity":3}]`)

		mk := func(taskID, stepID string, used, review bool, blob []byte) {
			if err := repo.Record(ctx, &persistence.ExecutionStepOutcome{
				ID: uniqueID("oc"), ProjectID: project, TaskID: taskID, ExecutionID: execT,
				StepID: stepID, Role: "worker", Model: "m", Outcome: "ok", RecordedAt: time.Now().UTC(),
				UntrustedContentUsed: used, UntrustedSources: blob, RequiresReview: review,
			}); err != nil {
				t.Fatalf("Record %s: %v", stepID, err)
			}
		}
		mk(taskHigh, "sh", true, true, highBlob)
		mk(taskUnknown, "su", true, false, unkBlob) // Unknown-only: used but not review (F3)
		mk(taskClean, "sc", false, false, nil)      // untainted — excluded by the partial index

		// Round-trip via List (the High row).
		rows, err := repo.List(ctx, persistence.ExecutionStepOutcomeFilter{StepID: &[]string{"sh"}[0]})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		// UntrustedSources is a JSONB column: Postgres canonicalizes it (reorders
		// object keys, adds whitespace) so a byte-exact compare against the compact
		// input spuriously fails, while SQLite stores it verbatim. Compare
		// semantically — the backend-agnostic contract — matching the
		// hallucination_signals JSONB precedent.
		if len(rows) == 0 || !rows[0].UntrustedContentUsed || !rows[0].RequiresReview || !jsonEqual(t, rows[0].UntrustedSources, highBlob) {
			t.Fatalf("taint columns did not round-trip: %+v", rows)
		}

		// Batch query across all three task IDs.
		got, err := repo.TaintedStepsForTasks(ctx, []string{taskHigh, taskUnknown, taskClean})
		if err != nil {
			t.Fatalf("TaintedStepsForTasks: %v", err)
		}
		byTask := map[string]persistence.TaintedStepRow{}
		for _, r := range got {
			byTask[r.TaskID] = r
		}
		if _, ok := byTask[taskClean]; ok {
			t.Errorf("untainted task must NOT be returned (partial index)")
		}
		hr, ok := byTask[taskHigh]
		if !ok || !hr.RequiresReview {
			t.Errorf("High task row missing or requires_review not set: %+v", hr)
		}
		ur, ok := byTask[taskUnknown]
		if !ok {
			t.Fatalf("Unknown-only task row MUST be returned (F3)")
		}
		if ur.RequiresReview {
			t.Errorf("Unknown-only row must have requires_review=false")
		}
		if !jsonEqual(t, ur.UntrustedSources, unkBlob) {
			t.Errorf("Unknown row sources blob mismatch: %s", ur.UntrustedSources)
		}
	})

	t.Run("TaintedStepsForTasks_empty_input", func(t *testing.T) {
		got, err := repo.TaintedStepsForTasks(ctx, nil)
		if err != nil {
			t.Fatalf("TaintedStepsForTasks(nil): %v", err)
		}
		if len(got) != 0 {
			t.Errorf("empty input must return no rows, got %d", len(got))
		}
	})
}

// RunKnowledgeEntitySuite — CRUD + AddAlias + UpdateLifecycle.
// SimilarByEmbedding is unimplemented on SQLite (no pgvector),
// so it stays per-backend and is not part of the shared contract.
func RunKnowledgeEntitySuite(t *testing.T, repo persistence.KnowledgeEntityRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	// Regression: 2026-08-19 audit. scanKnowledgeEntity returned ErrNotFound
	// on sqlite and (nil, nil) on postgres — the same method disagreeing with
	// itself across backends, with no suite case to catch it. All eight
	// consumers were written for the postgres shape, so on sqlite a missing
	// entity aborted graph.Subgraph instead of dropping the seed.
	t.Run("Get_miss_obeys_the_contract", func(t *testing.T) {
		AssertMissRepo(t, "KnowledgeEntityRepository.Get", repo.Get)
	})
	t.Run("GetByCanonical_miss_obeys_the_contract", func(t *testing.T) {
		AssertMiss(t, "KnowledgeEntityRepository.GetByCanonical", func() (*persistence.KnowledgeEntity, error) {
			return repo.GetByCanonical(ctx, project, "person", uniqueID("absent-name"))
		})
	})
	name := "Vadim-" + uniqueID("")
	ent := &persistence.KnowledgeEntity{
		ProjectID:     project,
		Type:          "person",
		CanonicalName: name,
		Aliases:       []byte(`["Vad"]`),
	}

	t.Run("Insert_then_GetByCanonical_round_trips", func(t *testing.T) {
		if err := repo.Insert(ctx, ent); err != nil {
			t.Fatalf("Insert: %v", err)
		}
		// Insert with a blank ID assigns the deterministic identity-triple
		// hash (idempotent extraction), not a random ID.
		if want := persistence.DeterministicEntityID(project, "person", name); ent.ID != want {
			t.Errorf("Insert assigned ID %q, want deterministic %q", ent.ID, want)
		}
		got, err := repo.GetByCanonical(ctx, project, "person", name)
		if err != nil {
			t.Fatalf("GetByCanonical: %v", err)
		}
		if got.ID != ent.ID {
			t.Errorf("ID mismatch: %s vs %s", got.ID, ent.ID)
		}
	})

	t.Run("Insert_duplicate_canonical_returns_ErrDuplicateKey", func(t *testing.T) {
		dup := &persistence.KnowledgeEntity{
			ProjectID: project, Type: "person", CanonicalName: name,
		}
		err := repo.Insert(ctx, dup)
		if err == nil {
			t.Fatal("expected ErrDuplicateKey")
		}
		if !errors.Is(err, persistence.ErrDuplicateKey) {
			t.Errorf("expected ErrDuplicateKey, got %v", err)
		}
	})

	t.Run("AddAlias_appends_without_duplicates", func(t *testing.T) {
		if err := repo.AddAlias(ctx, ent.ID, "Vad"); err != nil {
			t.Fatalf("AddAlias existing: %v", err)
		}
		if err := repo.AddAlias(ctx, ent.ID, "VG"); err != nil {
			t.Fatalf("AddAlias new: %v", err)
		}
		got, _ := repo.Get(ctx, ent.ID)
		var aliases []string
		_ = json.Unmarshal(got.Aliases, &aliases)
		if len(aliases) != 2 {
			t.Errorf("expected 2 aliases (Vad + VG), got %v", aliases)
		}
	})

	// GitHub #449: NameLike is one rule on both drivers.
	runKnowledgeEntityNameLikeCases(t, repo)
	// GitHub #459: vectorless entities are found and filled.
	runKnowledgeEntityReembedCases(t, repo)

	t.Run("UpdateLifecycle_flips_state", func(t *testing.T) {
		if err := repo.UpdateLifecycle(ctx, ent.ID, "quarantined"); err != nil {
			t.Fatalf("UpdateLifecycle: %v", err)
		}
		got, _ := repo.Get(ctx, ent.ID)
		if got.LifecycleState != "quarantined" {
			t.Errorf("lifecycle = %s, want quarantined", got.LifecycleState)
		}
	})
}

// RunKnowledgeEdgeSuite — Upsert merge semantic + DropChunkFromSources.
// Takes entityRepo to seed the two entities the edge references.
func RunKnowledgeEdgeSuite(t *testing.T, repo persistence.KnowledgeEdgeRepository, entityRepo persistence.KnowledgeEntityRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	t.Run("Get_miss_obeys_the_contract", func(t *testing.T) {
		AssertMissRepo(t, "KnowledgeEdgeRepository.Get", repo.Get)
	})

	// Seed the two entities the edge will reference.
	entA := &persistence.KnowledgeEntity{
		ProjectID: project, Type: "person", CanonicalName: "Alice-" + uniqueID(""),
	}
	entB := &persistence.KnowledgeEntity{
		ProjectID: project, Type: "person", CanonicalName: "Bob-" + uniqueID(""),
	}
	if err := entityRepo.Insert(ctx, entA); err != nil {
		t.Fatalf("seed entity A: %v", err)
	}
	if err := entityRepo.Insert(ctx, entB); err != nil {
		t.Fatalf("seed entity B: %v", err)
	}

	t.Run("UpsertEdge_merges_source_chunks_and_max_confidence", func(t *testing.T) {
		e1 := &persistence.KnowledgeEdge{
			ProjectID: project, FromEntity: entA.ID, ToEntity: entB.ID,
			Predicate: "works_with", SourceChunks: []string{"c1"}, Confidence: 0.5,
		}
		if err := repo.UpsertEdge(ctx, e1); err != nil {
			t.Fatalf("UpsertEdge#1: %v", err)
		}
		e2 := &persistence.KnowledgeEdge{
			ProjectID: project, FromEntity: entA.ID, ToEntity: entB.ID,
			Predicate: "works_with", SourceChunks: []string{"c2"}, Confidence: 0.9,
		}
		if err := repo.UpsertEdge(ctx, e2); err != nil {
			t.Fatalf("UpsertEdge#2: %v", err)
		}
		got, err := repo.List(ctx, persistence.KnowledgeEdgeFilter{ProjectID: project})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("Upsert did not merge: %d rows", len(got))
		}
		if len(got[0].SourceChunks) != 2 {
			t.Errorf("merged source_chunks = %v, want 2", got[0].SourceChunks)
		}
		if got[0].Confidence != 0.9 {
			t.Errorf("Confidence not max-merged: %v", got[0].Confidence)
		}
	})

	// Hardening 2026-06-15 (memory LLD review batch 4): edge integrity is
	// enforced at write time.
	t.Run("UpsertEdge_rejects_self_loop", func(t *testing.T) {
		err := repo.UpsertEdge(ctx, &persistence.KnowledgeEdge{
			ProjectID: project, FromEntity: entA.ID, ToEntity: entA.ID,
			Predicate: "self", SourceChunks: []string{"c1"},
		})
		if err == nil {
			t.Fatal("self-loop edge was accepted, want error")
		}
	})

	t.Run("UpsertEdge_rejects_cross_project_entity", func(t *testing.T) {
		// An entity in a DIFFERENT project.
		other := uniqueID("proj")
		entC := &persistence.KnowledgeEntity{
			ProjectID: other, Type: "person", CanonicalName: "Carol-" + uniqueID(""),
		}
		if err := entityRepo.Insert(ctx, entC); err != nil {
			t.Fatalf("seed cross-project entity: %v", err)
		}
		err := repo.UpsertEdge(ctx, &persistence.KnowledgeEdge{
			ProjectID: project, FromEntity: entA.ID, ToEntity: entC.ID,
			Predicate: "works_with", SourceChunks: []string{"c1"},
		})
		if err == nil {
			t.Fatal("edge to a cross-project entity was accepted, want error")
		}
	})

	// GitHub #450: DropChunkFromSources does the same thing, and returns
	// the same count, on both drivers. (Superseded 2026-10-21: this suite
	// used to skip it as "implementation-specific", which is how the
	// drivers came to disagree.)
	runDropChunkFromSourcesCases(t, repo, entityRepo)
}

// RunMemoryQuarantineSuite — Insert + ListPending + MarkReleased +
// CountByGate lifecycle. Postgres enforces source_artifact_id FK →
// artifacts(id); takes artifactRepo for seeding.
func RunMemoryQuarantineSuite(t *testing.T, repo persistence.MemoryQuarantineRepository, artifactRepo persistence.ArtifactRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	artifactID := seedArtifactRow(t, ctx, artifactRepo, project)

	t.Run("Insert_then_ListPending_returns_row", func(t *testing.T) {
		item := &persistence.MemoryQuarantineItem{
			ProjectID:        project,
			SourceArtifactID: artifactID,
			Content:          "leaked secret",
			ContentHash:      "h",
			FailedGate:       "secret_leak",
		}
		if err := repo.Insert(ctx, item); err != nil {
			t.Fatalf("Insert: %v", err)
		}
		pending, err := repo.ListPending(ctx, project, 10)
		if err != nil {
			t.Fatalf("ListPending: %v", err)
		}
		if len(pending) != 1 {
			t.Fatalf("ListPending = %d, want 1", len(pending))
		}
	})

	t.Run("CountByGate_groups_by_failed_gate", func(t *testing.T) {
		counts, err := repo.CountByGate(ctx, project)
		if err != nil {
			t.Fatalf("CountByGate: %v", err)
		}
		if counts["secret_leak"] != 1 {
			t.Errorf("CountByGate = %v, want secret_leak=1", counts)
		}
	})

	t.Run("MarkReleased_drops_from_pending_list", func(t *testing.T) {
		pending, _ := repo.ListPending(ctx, project, 10)
		if len(pending) == 0 {
			t.Fatal("nothing pending to release")
		}
		// Empty chunk-id is stored as NULL (FK on released_chunk_id
		// otherwise rejects unknown IDs on Postgres). Operators
		// sometimes release before the chunk lands.
		if err := repo.MarkReleased(ctx, pending[0].ID, ""); err != nil {
			t.Fatalf("MarkReleased: %v", err)
		}
		after, _ := repo.ListPending(ctx, project, 10)
		if len(after) != 0 {
			t.Errorf("ListPending after release = %d, want 0", len(after))
		}
	})

	// #639 (design 22, "Amendment 2026-11-04 (#639)", M2 step 3): the
	// repository mirror skips a version whose artifact has a pending or
	// dropped quarantine row, and ingests again one whose row was released.
	t.Run("ExistsForArtifact_counts_pending_and_dropped_not_released", func(t *testing.T) {
		// The released row above belongs to artifactID.
		if got, err := repo.ExistsForArtifact(ctx, project, artifactID); err != nil || got {
			t.Fatalf("released row: ExistsForArtifact = %v, %v; want false", got, err)
		}
		pendingArt := seedArtifactRow(t, ctx, artifactRepo, project)
		droppedArt := seedArtifactRow(t, ctx, artifactRepo, project)
		for _, a := range []string{pendingArt, droppedArt} {
			if err := repo.Insert(ctx, &persistence.MemoryQuarantineItem{
				ProjectID: project, SourceArtifactID: a, Content: "x", ContentHash: "h-" + a, FailedGate: "secret_leak",
			}); err != nil {
				t.Fatalf("Insert: %v", err)
			}
		}
		pending, _ := repo.ListPending(ctx, project, 10)
		for _, it := range pending {
			if it.SourceArtifactID == droppedArt {
				if err := repo.MarkDropped(ctx, it.ID); err != nil {
					t.Fatalf("MarkDropped: %v", err)
				}
			}
		}
		for _, a := range []string{pendingArt, droppedArt} {
			if got, err := repo.ExistsForArtifact(ctx, project, a); err != nil || !got {
				t.Errorf("%s: ExistsForArtifact = %v, %v; want true", a, got, err)
			}
		}
		if got, err := repo.ExistsForArtifact(ctx, uniqueID("other"), pendingArt); err != nil || got {
			t.Errorf("another project: ExistsForArtifact = %v, %v; want false", got, err)
		}
		if got, err := repo.ExistsForArtifact(ctx, project, "repomirror_none"); err != nil || got {
			t.Errorf("no row: ExistsForArtifact = %v, %v; want false", got, err)
		}
	})

	// Upgrade test 2026-12-26: on Postgres the artifact's deletion sets the
	// row's source_artifact_id to NULL, and the reader scanned it into a
	// string. One such row made the project's whole held-back list answer 500.
	t.Run("a_row_whose_artifact_is_deleted_stays_readable", func(t *testing.T) {
		gone := uniqueID("proj")
		art := seedArtifactRow(t, ctx, artifactRepo, gone)
		item := &persistence.MemoryQuarantineItem{
			ProjectID: gone, SourceArtifactID: art, Content: "held back", ContentHash: "h-" + art, FailedGate: "secret_leak",
		}
		if err := repo.Insert(ctx, item); err != nil {
			t.Fatalf("Insert: %v", err)
		}
		if err := artifactRepo.Delete(ctx, art); err != nil {
			t.Fatalf("delete the artifact: %v", err)
		}
		pending, err := repo.ListPending(ctx, gone, 10)
		if err != nil || len(pending) != 1 || pending[0].Content != "held back" {
			t.Errorf("ListPending = %d rows, %v; want the one held-back row", len(pending), err)
		}
		if got, err := repo.Get(ctx, item.ID); err != nil || got.ID != item.ID {
			t.Errorf("Get = %+v, %v; want the row", got, err)
		}
	})
}

// RunCorpusEpochSuite — Create/Activate/Deactivate/ListActive
// lifecycle. RollbackTo is implementation-specific (postgres uses
// SQL CTE; SQLite uses BEGIN IMMEDIATE) so it's covered by
// per-backend tests, not the shared contract.
func RunCorpusEpochSuite(t *testing.T, repo persistence.CorpusEpochRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	id1 := "epoch-" + uniqueID("")
	id2 := "epoch-" + uniqueID("")

	t.Run("CreateEpoch_Activate_ListActive_round_trip", func(t *testing.T) {
		for _, id := range []string{id1, id2} {
			if err := repo.CreateEpoch(ctx, &persistence.CorpusEpoch{ID: id, ProjectID: project}); err != nil {
				t.Fatalf("CreateEpoch %s: %v", id, err)
			}
			if err := repo.Activate(ctx, project, id, "test", "smoke"); err != nil {
				t.Fatalf("Activate %s: %v", id, err)
			}
		}
		active, err := repo.ListActive(ctx, project)
		if err != nil {
			t.Fatalf("ListActive: %v", err)
		}
		if len(active) != 2 {
			t.Fatalf("ListActive = %d, want 2", len(active))
		}
	})

	t.Run("Activate_is_idempotent", func(t *testing.T) {
		if err := repo.Activate(ctx, project, id1, "test", "again"); err != nil {
			t.Fatalf("re-Activate: %v", err)
		}
		active, _ := repo.ListActive(ctx, project)
		if len(active) != 2 {
			t.Errorf("re-Activate created a dup: %d active", len(active))
		}
	})

	t.Run("Deactivate_removes_from_active_set", func(t *testing.T) {
		if err := repo.Deactivate(ctx, project, id1, "test"); err != nil {
			t.Fatalf("Deactivate: %v", err)
		}
		active, _ := repo.ListActive(ctx, project)
		if len(active) != 1 || active[0] != id2 {
			t.Errorf("after Deactivate: %v", active)
		}
	})
}

// RunIngestQueueSuite — Enqueue → ClaimBatch → MarkDone / MarkFailed
// lifecycle. Postgres enforces source_artifact_id FK → artifacts(id);
// takes artifactRepo for seeding.
func RunIngestQueueSuite(t *testing.T, repo persistence.IngestQueueRepository, artifactRepo persistence.ArtifactRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	// Migration 200 (memory rollback x supersession design, amendment
	// 2026-09-26): a document ingest's path survives the enqueue -> claim
	// boundary, and an item without one claims back with none.
	t.Run("DocumentPath_round_trips", func(t *testing.T) {
		docProject := uniqueID("proj-doc")
		withPath := seedArtifactRow(t, ctx, artifactRepo, docProject)
		without := seedArtifactRow(t, ctx, artifactRepo, docProject)
		path := "https://docs.vornik.io"
		scope := "github.com/acme/widgets"
		for _, it := range []*persistence.IngestQueueItem{
			{ProjectID: docProject, SourceArtifactID: withPath, ProducerRole: "rag-ingester", RepoScope: &scope, DocumentPath: &path},
			{ProjectID: docProject, SourceArtifactID: without, ProducerRole: "rag-ingester"},
		} {
			if err := repo.Enqueue(ctx, it); err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
		}
		claimed, err := repo.ClaimBatch(ctx, docProject, 10)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("ClaimBatch = %d, %v", len(claimed), err)
		}
		for _, it := range claimed {
			switch it.SourceArtifactID {
			case withPath:
				if it.DocumentPath == nil || *it.DocumentPath != path {
					t.Errorf("DocumentPath = %v, want %q", it.DocumentPath, path)
				}
			case without:
				if it.DocumentPath != nil {
					t.Errorf("an item enqueued without a path claimed back with %q", *it.DocumentPath)
				}
			}
		}
	})

	t.Run("Enqueue_then_ClaimBatch_returns_processing_rows", func(t *testing.T) {
		// Distinct artifacts per row: the active-idempotency index allows
		// at most one active row per (project, artifact), so multiple
		// queued rows means multiple artifacts.
		for i := 0; i < 3; i++ {
			art := seedArtifactRow(t, ctx, artifactRepo, project)
			if err := repo.Enqueue(ctx, &persistence.IngestQueueItem{
				ProjectID:        project,
				SourceArtifactID: art,
				ProducerRole:     "worker",
				Priority:         int16(i),
			}); err != nil {
				t.Fatalf("Enqueue %d: %v", i, err)
			}
		}
		depth, err := repo.QueueDepth(ctx, project)
		if err != nil {
			t.Fatalf("QueueDepth: %v", err)
		}
		if depth != 3 {
			t.Errorf("QueueDepth = %d, want 3", depth)
		}
		claimed, err := repo.ClaimBatch(ctx, project, 10)
		if err != nil {
			t.Fatalf("ClaimBatch: %v", err)
		}
		if len(claimed) != 3 {
			t.Fatalf("ClaimBatch = %d, want 3", len(claimed))
		}
		for _, item := range claimed {
			if item.State != "processing" {
				t.Errorf("claimed item state = %s, want processing", item.State)
			}
			if item.Attempts != 1 {
				t.Errorf("claimed item attempts = %d, want 1", item.Attempts)
			}
		}
	})

	// Hardening 2026-06-15 (memory LLD review batch 2): a second enqueue
	// of the same (project, artifact) while a row is still active must be
	// a no-op, not a duplicate that re-ingests identical content. Once the
	// prior row reaches a terminal state the artifact can be re-enqueued.
	t.Run("Enqueue_idempotent_while_active", func(t *testing.T) {
		art := seedArtifactRow(t, ctx, artifactRepo, project)
		for i := 0; i < 3; i++ {
			if err := repo.Enqueue(ctx, &persistence.IngestQueueItem{
				ProjectID: project, SourceArtifactID: art, ProducerRole: "worker",
			}); err != nil {
				t.Fatalf("Enqueue %d: %v", i, err)
			}
		}
		claimed, err := repo.ClaimBatch(ctx, project, 10)
		if err != nil {
			t.Fatalf("ClaimBatch: %v", err)
		}
		active := 0
		for _, it := range claimed {
			if it.SourceArtifactID == art {
				active++
			}
		}
		if active != 1 {
			t.Fatalf("duplicate enqueue created %d active rows for one artifact, want 1", active)
		}
		// After the row goes terminal, the artifact can be re-enqueued.
		if _, err := repo.MarkFailed(ctx, claimed[0].ID, 1, "done-ish"); err != nil {
			t.Fatalf("MarkFailed: %v", err)
		}
		if err := repo.Enqueue(ctx, &persistence.IngestQueueItem{
			ProjectID: project, SourceArtifactID: art, ProducerRole: "worker",
		}); err != nil {
			t.Fatalf("re-enqueue after terminal: %v", err)
		}
		reclaimed, err := repo.ClaimBatch(ctx, project, 10)
		if err != nil {
			t.Fatalf("ClaimBatch after re-enqueue: %v", err)
		}
		if len(reclaimed) != 1 || reclaimed[0].SourceArtifactID != art {
			t.Fatalf("re-enqueue after terminal did not produce a fresh active row: %+v", reclaimed)
		}
	})

	t.Run("MarkFailed_terminal_when_attempts_exhausted", func(t *testing.T) {
		art := seedArtifactRow(t, ctx, artifactRepo, project)
		_ = repo.Enqueue(ctx, &persistence.IngestQueueItem{
			ProjectID: project, SourceArtifactID: art,
			ProducerRole: "worker",
		})
		claimed, _ := repo.ClaimBatch(ctx, project, 1)
		if len(claimed) == 0 {
			t.Fatal("nothing to claim")
		}
		terminal, err := repo.MarkFailed(ctx, claimed[0].ID, 1, "boom")
		if err != nil {
			t.Fatalf("MarkFailed: %v", err)
		}
		if !terminal {
			t.Error("MarkFailed should return terminal=true at attempts >= max")
		}
	})

	t.Run("MarkFailed_re-queues_when_attempts_remain", func(t *testing.T) {
		art := seedArtifactRow(t, ctx, artifactRepo, project)
		_ = repo.Enqueue(ctx, &persistence.IngestQueueItem{
			ProjectID: project, SourceArtifactID: art,
			ProducerRole: "worker",
		})
		claimed, _ := repo.ClaimBatch(ctx, project, 1)
		if len(claimed) == 0 {
			t.Fatal("nothing to claim")
		}
		terminal, err := repo.MarkFailed(ctx, claimed[0].ID, 10, "transient")
		if err != nil {
			t.Fatalf("MarkFailed retry: %v", err)
		}
		if terminal {
			t.Error("MarkFailed should NOT be terminal when attempts < max")
		}
	})
}

// RunTradingSnapshotSuite — equity/cash time series.
func RunTradingSnapshotSuite(t *testing.T, repo persistence.TradingPositionsSnapshotRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	base := time.Now().UTC().Add(-1 * time.Hour)

	t.Run("Record_then_ListSince_returns_oldest_first", func(t *testing.T) {
		for i := 0; i < 3; i++ {
			if err := repo.Record(ctx, &persistence.TradingPositionsSnapshot{
				ID:              uniqueID("snap"),
				ProjectID:       project,
				RecordedAt:      base.Add(time.Duration(i) * time.Minute),
				CashUSD:         10000 + float64(i),
				EquityUSD:       11000 + float64(i),
				UnrealisedPLUSD: 100 * float64(i),
				PositionsJSON:   []byte(`{"AAPL":10}`),
			}); err != nil {
				t.Fatalf("Record %d: %v", i, err)
			}
		}
		since := base.Add(30 * time.Second)
		got, err := repo.ListSince(ctx, project, since, 0)
		if err != nil {
			t.Fatalf("ListSince: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("ListSince = %d, want 2 (last 2 of 3)", len(got))
		}
		// Oldest-first: first row's UnrealisedPL = 100 (i=1).
		if got[0].UnrealisedPLUSD != 100 {
			t.Errorf("oldest-first violated: first = %v", got[0].UnrealisedPLUSD)
		}
	})
}

// RunExecutionRepositorySuite exercises persistence.ExecutionRepository.
// Covers the contract surface 19 consumer-packages depend on: CRUD +
// terminal-state markers (RecordCompletion/Failure) + the
// SupersedeNonTerminalForTask sweep that the orphan-PAUSED follow-on
// (2026-05-22 incident) added + the GetByTaskIDs batch shape (autonomy
// state builder) + CountByStatus aggregation.
//
// Takes a TaskRepository alongside ExecutionRepository because
// postgres enforces the executions.task_id FK to tasks(id); the
// suite seeds task rows before creating their executions. SQLite
// builds with FKs off so this would be optional there, but the
// shared suite enforces the production-shape contract.
func RunExecutionRepositorySuite(t *testing.T, repo persistence.ExecutionRepository, taskRepo persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()

	// seedTask creates an empty Task row with the given ID. Used by
	// every sub-test that needs an Execution whose task_id FK must
	// resolve.
	seedTask := func(t *testing.T, taskID, projectID string) {
		t.Helper()
		task := newQueuedTask(projectID)
		task.ID = taskID
		if err := taskRepo.Create(ctx, task); err != nil {
			t.Fatalf("seedTask Create: %v", err)
		}
	}

	t.Run("List_orders_rows_of_one_time_by_id", func(t *testing.T) { // GitHub #1597, #1598
		own, prefix, at := uniqueID("p1597"), uniqueID("ex1597"), time.Now().UTC().Truncate(time.Second)
		for _, n := range []string{"2", "3", "1"} {
			seedTask(t, prefix+"t"+n, own)
			if err := repo.Create(ctx, &persistence.Execution{ID: prefix + n, TaskID: prefix + "t" + n, ProjectID: own, WorkflowID: "wf",
				Status: persistence.ExecutionStatusCompleted, CreatedAt: at, UpdatedAt: at}); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := repo.List(ctx, persistence.ExecutionFilter{ProjectID: &own, PageSize: 3})
		if err != nil || len(rows) != 3 || rows[0].ID != prefix+"3" || rows[2].ID != prefix+"1" {
			t.Fatalf("List = %v, %v; want 3, 2, 1", rows, err)
		}
	})

	newExec := func(t *testing.T, taskID, projectID string, status persistence.ExecutionStatus) *persistence.Execution {
		t.Helper()
		seedTask(t, taskID, projectID)
		return &persistence.Execution{
			ID:         uniqueID("exec"),
			TaskID:     taskID,
			ProjectID:  projectID,
			WorkflowID: "wf-x",
			Status:     status,
			CreatedAt:  time.Now().UTC().Truncate(time.Millisecond),
			UpdatedAt:  time.Now().UTC().Truncate(time.Millisecond),
		}
	}
	// newExecForTask is the variant that reuses an already-seeded
	// task — for cases (GetByTaskID, SupersedeNonTerminalForTask)
	// where multiple executions share one task.
	newExecForTask := func(taskID, projectID string, status persistence.ExecutionStatus) *persistence.Execution {
		return &persistence.Execution{
			ID:         uniqueID("exec"),
			TaskID:     taskID,
			ProjectID:  projectID,
			WorkflowID: "wf-x",
			Status:     status,
			CreatedAt:  time.Now().UTC().Truncate(time.Millisecond),
			UpdatedAt:  time.Now().UTC().Truncate(time.Millisecond),
		}
	}

	t.Run("Create_then_Get_round_trips", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "proj-1", persistence.ExecutionStatusRunning)
		e.WorkflowSnapshot = []byte(`{"steps":[{"id":"snapshot-contract"}]}`)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, err := repo.Get(ctx, e.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.ID != e.ID || got.TaskID != e.TaskID || got.WorkflowID != e.WorkflowID {
			t.Errorf("round-trip mismatch: got %+v want %+v", got, e)
		}
		if string(got.WorkflowSnapshot) != string(e.WorkflowSnapshot) {
			t.Errorf("workflow snapshot round-trip = %s, want %s", got.WorkflowSnapshot, e.WorkflowSnapshot)
		}
	})

	t.Run("Update_preserves_workflow_snapshot", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "proj-1", persistence.ExecutionStatusRunning)
		e.WorkflowSnapshot = []byte(`{"steps":[{"id":"preserved-snapshot"}]}`)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		e.Status = persistence.ExecutionStatusPaused
		if err := repo.Update(ctx, e); err != nil {
			t.Fatalf("Update: %v", err)
		}
		got, err := repo.Get(ctx, e.ID)
		if err != nil {
			t.Fatalf("Get after Update: %v", err)
		}
		if string(got.WorkflowSnapshot) != string(e.WorkflowSnapshot) {
			t.Errorf("Update cleared workflow snapshot: got %s, want %s", got.WorkflowSnapshot, e.WorkflowSnapshot)
		}
	})

	t.Run("GetByTaskID_returns_most_recent", func(t *testing.T) {
		taskID := uniqueID("task")
		seedTask(t, taskID, "p1")
		first := newExecForTask(taskID, "p1", persistence.ExecutionStatusCompleted)
		if err := repo.Create(ctx, first); err != nil {
			t.Fatalf("Create first: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
		second := newExecForTask(taskID, "p1", persistence.ExecutionStatusRunning)
		second.WorkflowSnapshot = []byte(`{"steps":[{"id":"latest-snapshot"}]}`)
		if err := repo.Create(ctx, second); err != nil {
			t.Fatalf("Create second: %v", err)
		}
		got, err := repo.GetByTaskID(ctx, taskID)
		if err != nil {
			t.Fatalf("GetByTaskID: %v", err)
		}
		// "Current or most recent" — implementations may prefer the
		// non-terminal row when present (the running one here) OR the
		// newest-created. Either is acceptable per the docstring; pin
		// the weaker invariant: SOME execution for this task is returned.
		if got == nil {
			t.Fatal("GetByTaskID returned nil for a task with executions")
		}
		if got.TaskID != taskID {
			t.Errorf("wrong task: got %s", got.TaskID)
		}
		if string(got.WorkflowSnapshot) != string(second.WorkflowSnapshot) {
			t.Errorf("GetByTaskID workflow snapshot = %s, want %s", got.WorkflowSnapshot, second.WorkflowSnapshot)
		}
	})

	t.Run("GetByTaskIDs_batch_keys_absent_for_no_execution", func(t *testing.T) {
		t1 := uniqueID("task")
		t2 := uniqueID("task")
		tGhost := uniqueID("task") // no execution; tGhost intentionally
		// has no seeded task row either since the contract is
		// "absent from map when no execution row exists" — the
		// FK only matters at execution insert, not at lookup.
		e1 := newExec(t, t1, "p", persistence.ExecutionStatusRunning)
		e1.WorkflowSnapshot = []byte(`{"steps":[{"id":"batch-snapshot-1"}]}`)
		e2 := newExec(t, t2, "p", persistence.ExecutionStatusCompleted)
		e2.WorkflowSnapshot = []byte(`{"steps":[{"id":"batch-snapshot-2"}]}`)
		if err := repo.Create(ctx, e1); err != nil {
			t.Fatalf("Create t1: %v", err)
		}
		if err := repo.Create(ctx, e2); err != nil {
			t.Fatalf("Create t2: %v", err)
		}
		got, err := repo.GetByTaskIDs(ctx, []string{t1, t2, tGhost})
		if err != nil {
			t.Fatalf("GetByTaskIDs: %v", err)
		}
		// Contract: keys for tasks without an execution are ABSENT
		// (not zero-valued). The autonomy state builder relies on
		// `if _, ok := m[taskID]; ok` to distinguish "no row" from
		// "missing field".
		if _, ok := got[tGhost]; ok {
			t.Errorf("task with no execution must be absent, got: %+v", got[tGhost])
		}
		if _, ok := got[t1]; !ok {
			t.Errorf("task with execution must be present, missing: %s", t1)
		}
		if string(got[t1].WorkflowSnapshot) != string(e1.WorkflowSnapshot) {
			t.Errorf("GetByTaskIDs t1 workflow snapshot = %s, want %s", got[t1].WorkflowSnapshot, e1.WorkflowSnapshot)
		}
		if string(got[t2].WorkflowSnapshot) != string(e2.WorkflowSnapshot) {
			t.Errorf("GetByTaskIDs t2 workflow snapshot = %s, want %s", got[t2].WorkflowSnapshot, e2.WorkflowSnapshot)
		}
	})

	t.Run("UpdateStatus_persists_transition", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := repo.UpdateStatus(ctx, e.ID, persistence.ExecutionStatusPaused); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}
		got, _ := repo.Get(ctx, e.ID)
		if got.Status != persistence.ExecutionStatusPaused {
			t.Errorf("status = %s, want paused", got.Status)
		}
	})

	// TransitionStatusConditional + UpdateWorkflowID: the narrow writers the
	// pause path needs (pause-write-ownership design §5.3/§5.6). Both lanes
	// run this suite, so the Postgres `= ANY($3)` form and the SQLite
	// placeholder-IN form are held to identical semantics.
	t.Run("TransitionStatusConditional_applies_only_from_the_named_statuses", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		ok, err := repo.TransitionStatusConditional(ctx, e.ID,
			[]persistence.ExecutionStatus{persistence.ExecutionStatusRunning, persistence.ExecutionStatusPending},
			persistence.ExecutionStatusPaused)
		if err != nil {
			t.Fatalf("TransitionStatusConditional: %v", err)
		}
		if !ok {
			t.Fatal("transition from RUNNING must apply and report true")
		}
		got, _ := repo.Get(ctx, e.ID)
		if got.Status != persistence.ExecutionStatusPaused {
			t.Errorf("status = %s, want PAUSED", got.Status)
		}
	})

	t.Run("TransitionStatusConditional_refuses_a_status_outside_the_from_set", func(t *testing.T) {
		// The case the pause path depends on: an execution that reached a
		// terminal state while a pause was being decided must NOT be
		// reopened as PAUSED, or Recover() re-runs a finished workflow.
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusCompleted)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		ok, err := repo.TransitionStatusConditional(ctx, e.ID,
			[]persistence.ExecutionStatus{persistence.ExecutionStatusRunning, persistence.ExecutionStatusPending},
			persistence.ExecutionStatusPaused)
		if err != nil {
			t.Fatalf("TransitionStatusConditional: %v", err)
		}
		if ok {
			t.Error("transition from COMPLETED must report false")
		}
		got, _ := repo.Get(ctx, e.ID)
		if got.Status != persistence.ExecutionStatusCompleted {
			t.Errorf("status = %s, want COMPLETED (row must be untouched)", got.Status)
		}
	})

	t.Run("TransitionStatusConditional_rejects_an_empty_from_set", func(t *testing.T) {
		// An unconditional overwrite must not be spellable by accident.
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if _, err := repo.TransitionStatusConditional(ctx, e.ID, nil, persistence.ExecutionStatusPaused); err == nil {
			t.Error("empty from set must be an error, not an unconditional write")
		}
	})

	t.Run("UpdateWorkflowID_touches_nothing_else", func(t *testing.T) {
		// Why this method exists: the executor persisted the resolved
		// workflow id with a WHOLE-ROW Update, which also wrote the
		// in-memory struct's status and state_snapshot. That erased
		// concurrent pauses (design §3.2) and, in 2026-06-11, started_at
		// (the COALESCE case below). The narrow writer has nothing to
		// clobber.
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		e.StateSnapshot = []byte(`{"currentStepId":"implement","pausedReason":"shutdown"}`)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := repo.UpdateWorkflowID(ctx, e.ID, "wf-resolved"); err != nil {
			t.Fatalf("UpdateWorkflowID: %v", err)
		}
		got, _ := repo.Get(ctx, e.ID)
		if got.WorkflowID != "wf-resolved" {
			t.Errorf("workflow_id = %q, want wf-resolved", got.WorkflowID)
		}
		if got.Status != persistence.ExecutionStatusRunning {
			t.Errorf("status = %s, want RUNNING (untouched)", got.Status)
		}
		// Compare SEMANTICALLY, not byte-wise: Postgres stores this column
		// as jsonb and hands back its own normalised key order, so a byte
		// comparison passes on SQLite and fails on Postgres for a row
		// nothing touched. (That divergence broke CI once already, on
		// 2026-07-24.) What this case is actually about is that the narrow
		// writer changed no CONTENT.
		var wantSnap, gotSnap map[string]any
		if err := json.Unmarshal(e.StateSnapshot, &wantSnap); err != nil {
			t.Fatalf("unmarshal want snapshot: %v", err)
		}
		if err := json.Unmarshal(got.StateSnapshot, &gotSnap); err != nil {
			t.Fatalf("unmarshal got snapshot: %v", err)
		}
		if !reflect.DeepEqual(wantSnap, gotSnap) {
			t.Errorf("state_snapshot = %v, want it untouched (%v)", gotSnap, wantSnap)
		}
	})

	// Regression (2026-06-11): /ui/executions showed blank Started +
	// Duration for every row because started_at was NULL in the DB even
	// for completed runs. Root cause: the executor stamps started_at via
	// UpdateStatus(RUNNING) — DB-side only — then calls the full-row
	// Update(ctx, execution) to persist the resolved workflow_id while the
	// in-memory struct still has StartedAt == nil. The naive Update wrote
	// started_at = $param, clobbering the stamp back to NULL. Update must
	// preserve an already-set started_at when handed a nil (COALESCE),
	// since no caller ever intentionally resets started_at to NULL.
	t.Run("Update_preserves_started_at_stamped_by_UpdateStatus", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusPending)
		e.WorkflowID = "default-workflow"
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		// Executor step 1: RUNNING transition stamps started_at in the DB.
		if err := repo.UpdateStatus(ctx, e.ID, persistence.ExecutionStatusRunning); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}
		stamped, _ := repo.Get(ctx, e.ID)
		if stamped.StartedAt == nil {
			t.Fatal("precondition: UpdateStatus(RUNNING) must stamp started_at")
		}
		// Executor step 2: persist the resolved workflow_id via a full-row
		// Update. The in-memory struct's StartedAt is still nil here.
		e.Status = persistence.ExecutionStatusRunning
		e.WorkflowID = "research"
		e.StartedAt = nil
		if err := repo.Update(ctx, e); err != nil {
			t.Fatalf("Update: %v", err)
		}
		got, _ := repo.Get(ctx, e.ID)
		if got.WorkflowID != "research" {
			t.Errorf("workflow_id = %q, want research — Update must still persist it", got.WorkflowID)
		}
		if got.StartedAt == nil {
			t.Error("started_at clobbered to NULL by full-row Update — /ui/executions Started+Duration go blank")
		}
	})

	t.Run("SaveStateSnapshot_then_Get_round_trips_snapshot_bytes", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		snap := []byte(`{"step":"x","visit_counts":{"x":1}}`)
		if err := repo.SaveStateSnapshot(ctx, e.ID, snap, "x", []string{"a", "b"}); err != nil {
			t.Fatalf("SaveStateSnapshot: %v", err)
		}
		got, _ := repo.Get(ctx, e.ID)
		// Compare semantically — postgres JSONB normalizes
		// whitespace + key order, sqlite preserves the byte
		// representation. The contract is "the same JSON
		// document round-trips", not byte-equality.
		if !jsonEqual(t, got.StateSnapshot, snap) {
			t.Errorf("snapshot content lost: got %q want %q", got.StateSnapshot, snap)
		}
		if got.CurrentStepID == nil || *got.CurrentStepID != "x" {
			t.Errorf("current_step_id = %v, want x", got.CurrentStepID)
		}
	})

	t.Run("SetWorkflowSnapshot_GetWorkflowSnapshot_round_trip", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		wf := []byte(`{"workflowId":"x","steps":{"a":{"type":"agent"}}}`)
		if err := repo.SetWorkflowSnapshot(ctx, e.ID, wf); err != nil {
			t.Fatalf("SetWorkflowSnapshot: %v", err)
		}
		got, err := repo.GetWorkflowSnapshot(ctx, e.ID)
		if err != nil {
			t.Fatalf("GetWorkflowSnapshot: %v", err)
		}
		if !jsonEqual(t, got, wf) {
			t.Errorf("workflow snapshot lost: got %q want %q", got, wf)
		}
	})

	t.Run("SetWorkflowSnapshot_empty_payload_is_no_op", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		// Pre-populate via a real write so the no-op test has
		// something to NOT clobber.
		wf := []byte(`{"a":1}`)
		_ = repo.SetWorkflowSnapshot(ctx, e.ID, wf)
		// Empty/zero-byte payload must NOT overwrite the existing
		// snapshot — docstring contract.
		if err := repo.SetWorkflowSnapshot(ctx, e.ID, nil); err != nil {
			t.Fatalf("SetWorkflowSnapshot nil: %v", err)
		}
		got, _ := repo.GetWorkflowSnapshot(ctx, e.ID)
		if !jsonEqual(t, got, wf) {
			t.Errorf("empty-payload SetWorkflowSnapshot clobbered: got %q want %q", got, wf)
		}
	})

	t.Run("RecordCompletion_marks_terminal_with_result", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		result := []byte(`{"ok":true}`)
		if err := repo.RecordCompletion(ctx, e.ID, result); err != nil {
			t.Fatalf("RecordCompletion: %v", err)
		}
		got, _ := repo.Get(ctx, e.ID)
		if got.Status != persistence.ExecutionStatusCompleted {
			t.Errorf("status after completion = %s", got.Status)
		}
		if !jsonEqual(t, got.Result, result) {
			t.Errorf("result content lost: got %q want %q", got.Result, result)
		}
		if got.CompletedAt == nil {
			t.Error("completed_at must be set on RecordCompletion")
		}
	})

	t.Run("RecordFailure_marks_terminal_with_error", func(t *testing.T) {
		e := newExec(t, uniqueID("task"), "p", persistence.ExecutionStatusRunning)
		if err := repo.Create(ctx, e); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := repo.RecordFailure(ctx, e.ID, "kaboom", "transient_5xx"); err != nil {
			t.Fatalf("RecordFailure: %v", err)
		}
		got, _ := repo.Get(ctx, e.ID)
		if got.Status != persistence.ExecutionStatusFailed {
			t.Errorf("status after failure = %s", got.Status)
		}
		if got.ErrorMessage == nil || *got.ErrorMessage != "kaboom" {
			t.Errorf("error_message lost: %v", got.ErrorMessage)
		}
		if got.ErrorCode == nil || *got.ErrorCode != "transient_5xx" {
			t.Errorf("error_code lost: %v", got.ErrorCode)
		}
	})

	t.Run("SupersedeNonTerminalForTask_sweeps_orphans", func(t *testing.T) {
		// Reproduce the 2026-05-22 orphan-PAUSED incident: a task has
		// one PAUSED exec (awaiting_children) + one RUNNING. Both
		// must flip to CANCELLED with error_code=superseded_*.
		taskID := uniqueID("task")
		seedTask(t, taskID, "p")
		paused := newExecForTask(taskID, "p", persistence.ExecutionStatusPaused)
		_ = repo.Create(ctx, paused)
		running := newExecForTask(taskID, "p", persistence.ExecutionStatusRunning)
		_ = repo.Create(ctx, running)

		n, err := repo.SupersedeNonTerminalForTask(ctx, taskID)
		if err != nil {
			t.Fatalf("SupersedeNonTerminalForTask: %v", err)
		}
		if n != 2 {
			t.Errorf("expected 2 rows superseded, got %d", n)
		}
		gotPaused, _ := repo.Get(ctx, paused.ID)
		gotRunning, _ := repo.Get(ctx, running.ID)
		if gotPaused.Status != persistence.ExecutionStatusCancelled {
			t.Errorf("paused exec status = %s, want cancelled", gotPaused.Status)
		}
		if gotRunning.Status != persistence.ExecutionStatusCancelled {
			t.Errorf("running exec status = %s, want cancelled", gotRunning.Status)
		}
		// Idempotent — second call sweeps nothing.
		n2, _ := repo.SupersedeNonTerminalForTask(ctx, taskID)
		if n2 != 0 {
			t.Errorf("second sweep should be idempotent, swept %d", n2)
		}
	})

	t.Run("SupersedeStaleForTaskStart_sweeps_previous_run", func(t *testing.T) {
		// Reproduce the 2026-07-14 "one paused task, three PAUSED badges"
		// incident: a NON-terminal task (parked on an operator checkpoint)
		// carries the PAUSED execution its previous run left behind. Starting
		// a new run must finalize it — the terminal cascade never fires for a
		// task that keeps parking and resuming, so the row would otherwise
		// linger as a phantom card on the fleet view.
		taskID := uniqueID("task")
		seedTask(t, taskID, "p") // stays non-terminal
		stale := newExecForTask(taskID, "p", persistence.ExecutionStatusPaused)
		_ = repo.Create(ctx, stale)

		n, err := repo.SupersedeStaleForTaskStart(ctx, taskID)
		if err != nil {
			t.Fatalf("SupersedeStaleForTaskStart: %v", err)
		}
		if n != 1 {
			t.Errorf("expected 1 row superseded, got %d", n)
		}
		got, _ := repo.Get(ctx, stale.ID)
		if got.Status != persistence.ExecutionStatusCancelled {
			t.Errorf("stale exec status = %s, want CANCELLED", got.Status)
		}
		if got.ErrorCode == nil || *got.ErrorCode != "superseded_by_new_run" {
			t.Errorf("stale exec error_code = %v, want superseded_by_new_run", got.ErrorCode)
		}
		if got.CompletedAt == nil {
			t.Error("stale exec completed_at must be set")
		}
		// Idempotent — a task starting a run with no leftovers sweeps nothing.
		n2, _ := repo.SupersedeStaleForTaskStart(ctx, taskID)
		if n2 != 0 {
			t.Errorf("second sweep should be idempotent, swept %d", n2)
		}
	})

	t.Run("SupersedeOrphanPausedExecutions_global_backstop", func(t *testing.T) {
		// Orphan: PAUSED exec whose parent task is already terminal — must
		// be finalized regardless of which path stranded it.
		orphanTask := uniqueID("task")
		seedTask(t, orphanTask, "p")
		if err := taskRepo.UpdateStatus(ctx, orphanTask, persistence.TaskStatusCompleted); err != nil {
			t.Fatalf("mark orphan task terminal: %v", err)
		}
		orphan := newExecForTask(orphanTask, "p", persistence.ExecutionStatusPaused)
		_ = repo.Create(ctx, orphan)

		// Control: PAUSED exec whose task is still NON-terminal (a
		// legitimate pause) — must be left alone.
		liveTask := uniqueID("task")
		seedTask(t, liveTask, "p") // stays QUEUED
		live := newExecForTask(liveTask, "p", persistence.ExecutionStatusPaused)
		_ = repo.Create(ctx, live)

		n, err := repo.SupersedeOrphanPausedExecutions(ctx)
		if err != nil {
			t.Fatalf("SupersedeOrphanPausedExecutions: %v", err)
		}
		if n < 1 {
			t.Errorf("expected >=1 orphan swept, got %d", n)
		}
		gotOrphan, _ := repo.Get(ctx, orphan.ID)
		if gotOrphan.Status != persistence.ExecutionStatusCancelled {
			t.Errorf("orphan status = %s, want CANCELLED", gotOrphan.Status)
		}
		if gotOrphan.ErrorCode == nil || *gotOrphan.ErrorCode != "superseded_orphan_paused" {
			t.Errorf("orphan error_code = %v, want superseded_orphan_paused", gotOrphan.ErrorCode)
		}
		if gotOrphan.CompletedAt == nil {
			t.Error("orphan completed_at must be set")
		}
		gotLive, _ := repo.Get(ctx, live.ID)
		if gotLive.Status != persistence.ExecutionStatusPaused {
			t.Errorf("legitimate PAUSED exec (non-terminal task) = %s, want still PAUSED", gotLive.Status)
		}

		// Idempotent: the now-CANCELLED orphan is no longer PAUSED, the
		// live one is still protected by its non-terminal task.
		gotLive2, _ := repo.Get(ctx, live.ID)
		if gotLive2.Status != persistence.ExecutionStatusPaused {
			t.Errorf("control exec changed on idempotency re-check: %s", gotLive2.Status)
		}
	})

	t.Run("CountByStatus_aggregates_per_project", func(t *testing.T) {
		project := uniqueID("proj")
		other := uniqueID("proj-other")
		_ = repo.Create(ctx, newExec(t, uniqueID("t"), project, persistence.ExecutionStatusRunning))
		_ = repo.Create(ctx, newExec(t, uniqueID("t"), project, persistence.ExecutionStatusRunning))
		_ = repo.Create(ctx, newExec(t, uniqueID("t"), project, persistence.ExecutionStatusCompleted))
		_ = repo.Create(ctx, newExec(t, uniqueID("t"), other, persistence.ExecutionStatusRunning))

		counts, err := repo.CountByStatus(ctx, project)
		if err != nil {
			t.Fatalf("CountByStatus: %v", err)
		}
		if counts[persistence.ExecutionStatusRunning] != 2 {
			t.Errorf("running count = %d, want 2 (other project's 1 must be excluded)", counts[persistence.ExecutionStatusRunning])
		}
		if counts[persistence.ExecutionStatusCompleted] != 1 {
			t.Errorf("completed count = %d, want 1", counts[persistence.ExecutionStatusCompleted])
		}
	})

	t.Run("List_filter_by_task_isolates_rows", func(t *testing.T) {
		taskID := uniqueID("task")
		seedTask(t, taskID, "p")
		for i := 0; i < 2; i++ {
			_ = repo.Create(ctx, newExecForTask(taskID, "p", persistence.ExecutionStatusCompleted))
		}
		_ = repo.Create(ctx, newExec(t, uniqueID("other-task"), "p", persistence.ExecutionStatusCompleted))
		got, err := repo.List(ctx, persistence.ExecutionFilter{TaskID: &taskID, PageSize: 50})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("task filter returned %d rows, want 2", len(got))
		}
	})

	t.Run("List_orders_newest_execution_first", func(t *testing.T) {
		taskID := uniqueID("task")
		seedTask(t, taskID, "p")
		base := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
		older := newExecForTask(taskID, "p", persistence.ExecutionStatusCompleted)
		older.CreatedAt = base
		newer := newExecForTask(taskID, "p", persistence.ExecutionStatusCompleted)
		newer.CreatedAt = base.Add(time.Minute)
		if err := repo.Create(ctx, older); err != nil {
			t.Fatal(err)
		}
		if err := repo.Create(ctx, newer); err != nil {
			t.Fatal(err)
		}
		got, err := repo.List(ctx, persistence.ExecutionFilter{TaskID: &taskID, PageSize: 1})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 1 || got[0].ID != newer.ID {
			t.Fatalf("latest execution = %+v, want %s", got, newer.ID)
		}
	})
}

// RunExtractedDocumentSuite exercises persistence.ExtractedDocumentRepository.
// Covers the contract the document-ingest workflow (B-7) depends on:
// idempotent Upsert keyed on (source_artifact, extractor name, version),
// GetByArtifact's "most recent" promise, and the per-project listing
// that powers the /ui/projects/{id}/documents page.
func RunExtractedDocumentSuite(t *testing.T, repo persistence.ExtractedDocumentRepository) {
	t.Helper()
	ctx := context.Background()

	// Regression: 2026-08-19. Get returned (nil, nil) for an absent row while
	// every test double returned an error, so no test reached the dereference
	// in rag.index that the miss fed — and the panic crash-looped the daemon
	// 28 times in ten minutes (7f0b5337).
	t.Run("Get_miss_obeys_the_contract", func(t *testing.T) {
		AssertMissRepo(t, "ExtractedDocumentRepository.Get", repo.Get)
	})
	t.Run("GetByArtifact_miss_obeys_the_contract", func(t *testing.T) {
		AssertMiss(t, "ExtractedDocumentRepository.GetByArtifact", func() (*persistence.ExtractedDocument, error) {
			return repo.GetByArtifact(ctx, uniqueID("absent-art"))
		})
	})

	newDoc := func(projectID, artifactID, extName, extVersion string) *persistence.ExtractedDocument {
		return &persistence.ExtractedDocument{
			ID:               uniqueID("extdoc"),
			ProjectID:        projectID,
			SourceArtifactID: artifactID,
			ExtractorName:    extName,
			ExtractorVersion: extVersion,
			MimeType:         "text/markdown",
			StoragePath:      "/tmp/" + uniqueID("p"),
			MetadataBlob:     []byte(`{"title":"t"}`),
			OutlineBlob:      []byte(`[]`),
			SectionCount:     1,
			TotalTextBytes:   100,
			Status:           persistence.ExtractedDocumentStatusOK,
			ExtractedAt:      time.Now().UTC().Truncate(time.Millisecond),
		}
	}

	t.Run("Upsert_then_Get_round_trips", func(t *testing.T) {
		d := newDoc("p1", uniqueID("art"), "vornik-extract-text", "0.1.0")
		if err := repo.Upsert(ctx, d); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		got, err := repo.Get(ctx, d.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.ID != d.ID || got.SourceArtifactID != d.SourceArtifactID {
			t.Errorf("round-trip mismatch: %+v vs %+v", got, d)
		}
		if got.SectionCount != 1 {
			t.Errorf("section_count lost: %d", got.SectionCount)
		}
	})

	// Regression: 2026-08-19. document-ingest failed every run with
	// "rag.index: extracted doc <id> not found".
	//
	// ON CONFLICT ... DO UPDATE deliberately does NOT touch `id`, so the
	// pre-existing row keeps it — that is the documented promise, so memory-chunk
	// provenance pointers stay valid. But Upsert issued the statement with
	// ExecContext and no RETURNING, so the caller's in-memory doc kept an ID that
	// was never stored. extractor.Runner.Run returns exactly that struct, and
	// rag.index then looked the phantom ID up and got nothing.
	//
	// It needed two things to line up, which is why it hid: the artifact had to
	// have been extracted once already (the --attach upload path auto-extracts,
	// so it always had been), and the caller had to trust the returned ID.
	t.Run("Upsert_writes_the_persisted_ID_back_on_conflict", func(t *testing.T) {
		artifactID := uniqueID("art")
		first := newDoc("p1", artifactID, "vornik-extract-text", "0.1.0")
		if err := repo.Upsert(ctx, first); err != nil {
			t.Fatalf("first Upsert: %v", err)
		}

		// Same triple, fresh ID — exactly what the runner does on a re-extract.
		second := newDoc("p1", artifactID, "vornik-extract-text", "0.1.0")
		minted := second.ID
		if minted == first.ID {
			t.Fatal("test setup: the second doc must carry a different ID")
		}
		if err := repo.Upsert(ctx, second); err != nil {
			t.Fatalf("second Upsert: %v", err)
		}

		if second.ID != first.ID {
			t.Errorf("Upsert left the caller holding ID %q, but the stored row is %q — "+
				"a caller that trusts the returned ID (extractor.Runner.Run does) then "+
				"looks up a row that does not exist", second.ID, first.ID)
		}
		if got, err := repo.Get(ctx, second.ID); err != nil {
			t.Fatalf("Get: %v", err)
		} else if got == nil {
			t.Fatalf("the ID Upsert left on the doc (%q) resolves to no row", second.ID)
		}
		if got, err := repo.Get(ctx, minted); err == nil && got != nil {
			t.Errorf("the discarded minted ID %q must not resolve — two rows for one "+
				"triple would mean the conflict target is wrong", minted)
		}
	})

	t.Run("Upsert_idempotent_on_same_source_extractor_version_triple", func(t *testing.T) {
		artifactID := uniqueID("art")
		// First upsert: creates a row.
		d1 := newDoc("p1", artifactID, "vornik-extract-text", "0.1.0")
		if err := repo.Upsert(ctx, d1); err != nil {
			t.Fatalf("Upsert d1: %v", err)
		}
		// Second upsert with same (artifact, extractor, version) and
		// different secondary fields: must UPDATE in place,
		// preserving the ID per the docstring "row's ID is
		// preserved on update so existing memory-chunk provenance
		// pointers remain valid".
		d2 := newDoc("p1", artifactID, "vornik-extract-text", "0.1.0")
		d2.SectionCount = 5
		if err := repo.Upsert(ctx, d2); err != nil {
			t.Fatalf("Upsert d2: %v", err)
		}
		// d2's row should match d1's ID (preserved); the original
		// row's section_count is updated.
		got, err := repo.GetByArtifact(ctx, artifactID)
		if err != nil {
			t.Fatalf("GetByArtifact: %v", err)
		}
		if got.ID != d1.ID {
			t.Errorf("ID NOT preserved across upsert: d1.ID=%s, got.ID=%s", d1.ID, got.ID)
		}
	})

	t.Run("Upsert_different_version_creates_new_row", func(t *testing.T) {
		artifactID := uniqueID("art")
		d1 := newDoc("p1", artifactID, "vornik-extract-pdf", "1.0.0")
		d2 := newDoc("p1", artifactID, "vornik-extract-pdf", "1.1.0") // bumped
		_ = repo.Upsert(ctx, d1)
		_ = repo.Upsert(ctx, d2)
		if d1.ID == d2.ID {
			t.Errorf("different versions must produce different rows; both IDs = %s", d1.ID)
		}
	})

	// GitHub #422 (found at review, 2026-10-17): GetByArtifact ordered
	// extractor_version as TEXT, so "1.9.0" outranked "1.10.0" and the cache
	// checks missed on every call while agents read the stale extraction.
	// "Latest" now means the most recently written row (extracted_at), which
	// these three cases pin; each fails under the old ORDER BY
	// extractor_version DESC. Versions of different extractor names are not
	// comparable at all (the swarmd-to-vornik rename put both in production).
	// Each case inserts the row it expects LAST in time FIRST, so an order by
	// insertion (rowid, serial) cannot pass for an order by extracted_at.
	// see LLD § https://docs.vornik.io 5.1.2
	base := time.Now().UTC().Truncate(time.Millisecond)
	t.Run("GetByArtifact_returns_1.10_written_after_1.9", func(t *testing.T) {
		artifactID := uniqueID("art")
		older := newDoc("p1", artifactID, "vornik-extract-pdf", "1.9.0")
		older.ExtractedAt = base.Add(-time.Hour)
		newer := newDoc("p1", artifactID, "vornik-extract-pdf", "1.10.0")
		newer.ExtractedAt = base
		for _, d := range []*persistence.ExtractedDocument{newer, older} {
			if err := repo.Upsert(ctx, d); err != nil {
				t.Fatalf("Upsert %s: %v", d.ExtractorVersion, err)
			}
		}
		got, err := repo.GetByArtifact(ctx, artifactID)
		if err != nil {
			t.Fatalf("GetByArtifact: %v", err)
		}
		if got.ExtractorVersion != "1.10.0" || got.ID != newer.ID {
			t.Errorf("GetByArtifact = %s (%s), want the 1.10.0 row written last (%s): "+
				"extractor_version must not be ordered as text", got.ExtractorVersion, got.ID, newer.ID)
		}
	})
	t.Run("GetByArtifact_returns_the_row_written_last_after_a_rollback", func(t *testing.T) {
		artifactID := uniqueID("art")
		upgraded := newDoc("p1", artifactID, "vornik-extract-pdf", "1.2.0")
		upgraded.ExtractedAt = base.Add(-time.Hour)
		rolledBack := newDoc("p1", artifactID, "vornik-extract-pdf", "1.1.0")
		rolledBack.ExtractedAt = base
		for _, d := range []*persistence.ExtractedDocument{rolledBack, upgraded} {
			if err := repo.Upsert(ctx, d); err != nil {
				t.Fatalf("Upsert %s: %v", d.ExtractorVersion, err)
			}
		}
		got, err := repo.GetByArtifact(ctx, artifactID)
		if err != nil {
			t.Fatalf("GetByArtifact: %v", err)
		}
		if got.ID != rolledBack.ID {
			t.Errorf("GetByArtifact = %s, want the 1.1.0 row the rolled-back extractor wrote last", got.ExtractorVersion)
		}
	})
	t.Run("GetByArtifact_compares_rows_across_extractor_names_by_recency", func(t *testing.T) {
		artifactID := uniqueID("art")
		legacy := newDoc("p1", artifactID, "swarmd-extract-pdf", "0.2.0")
		legacy.ExtractedAt = base
		renamed := newDoc("p1", artifactID, "vornik-extract-pdf", "0.1.0")
		renamed.ExtractedAt = base.Add(time.Minute)
		for _, d := range []*persistence.ExtractedDocument{renamed, legacy} {
			if err := repo.Upsert(ctx, d); err != nil {
				t.Fatalf("Upsert %s: %v", d.ExtractorName, err)
			}
		}
		got, err := repo.GetByArtifact(ctx, artifactID)
		if err != nil {
			t.Fatalf("GetByArtifact: %v", err)
		}
		if got.ID != renamed.ID {
			t.Errorf("GetByArtifact = %s, want vornik-extract-pdf (written last)", got.ExtractorName)
		}
	})

	t.Run("GetByArtifact_ErrNotFound_for_unknown_artifact", func(t *testing.T) {
		got, err := repo.GetByArtifact(ctx, uniqueID("ghost"))
		if !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("GetByArtifact on unknown artifact: want ErrNotFound, got %v", err)
		}
		if got != nil {
			t.Errorf("expected nil for missing artifact, got %+v", got)
		}
	})

	t.Run("ListByProject_orders_extracted_at_DESC", func(t *testing.T) {
		project := uniqueID("proj")
		for i := 0; i < 3; i++ {
			d := newDoc(project, uniqueID("art"), "vornik-extract-text", "0.1.0")
			d.ExtractedAt = time.Now().UTC().Add(time.Duration(i) * time.Second)
			_ = repo.Upsert(ctx, d)
		}
		got, err := repo.ListByProject(ctx, project, 10)
		if err != nil {
			t.Fatalf("ListByProject: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("ListByProject returned %d, want 3", len(got))
		}
		// Newest-first per docstring.
		for i := 0; i < len(got)-1; i++ {
			if got[i].ExtractedAt.Before(got[i+1].ExtractedAt) {
				t.Errorf("ListByProject not DESC by extracted_at at index %d", i)
			}
		}
	})

	t.Run("Delete_removes_row", func(t *testing.T) {
		d := newDoc("p", uniqueID("art"), "vornik-extract-text", "0.1.0")
		_ = repo.Upsert(ctx, d)
		if err := repo.Delete(ctx, d.ID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		// Contract: an absent row is (nil, persistence.ErrNotFound) at both
		// backends — see internal/persistence/misscontract. This case used to
		// pin the opposite, which is how the permissive miss survived long
		// enough to crash-loop the daemon through rag.index (7f0b5337).
		// Operator-facing tools still distinguish "no extraction yet" from
		// "extraction failed"; they test for ErrNotFound rather than nil.
		got, err := repo.Get(ctx, d.ID)
		if !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("Get on deleted row: want ErrNotFound, got err: %v", err)
		}
		if got != nil {
			t.Fatalf("Get on deleted row should return nil, got: %+v", got)
		}
	})
}

// RunMemoryIngestAuditSuite exercises persistence.MemoryIngestAuditRepository.
// Covers the per-call ingest audit trail introduced by LLD-22 (migration
// 74) and the B-16 List(filter) extension. Both paths matter for the
// /ui/admin/memory-audit ingest panel + the SaaS-tier "show every
// deposit by API key X this week" compliance surface.
func RunMemoryIngestAuditSuite(t *testing.T, repo persistence.MemoryIngestAuditRepository) {
	t.Helper()
	ctx := context.Background()

	newAudit := func(project, source string, decision string) *persistence.MemoryIngestAudit {
		actorKind := "companion:claude-code"
		actorID := uniqueID("akey")
		repoScope := "github.com/owner/repo"
		return &persistence.MemoryIngestAudit{
			ID:             uniqueID("ming"),
			ProjectID:      project,
			ActorKind:      &actorKind,
			ActorID:        &actorID,
			SourceName:     source,
			ContentHash:    uniqueID("hash"),
			ContentBytes:   1234,
			Decision:       decision,
			ChunksAdmitted: 1,
			IngestedAt:     time.Now().UTC().Truncate(time.Millisecond),
			RepoScope:      &repoScope,
		}
	}

	t.Run("Record_then_ListByProject_round_trips", func(t *testing.T) {
		project := uniqueID("proj")
		a := newAudit(project, "decision-foo.md", persistence.MemoryIngestAuditAdmitted)
		if err := repo.Record(ctx, a); err != nil {
			t.Fatalf("Record: %v", err)
		}
		got, err := repo.ListByProject(ctx, project, 10)
		if err != nil {
			t.Fatalf("ListByProject: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("ListByProject returned %d, want 1", len(got))
		}
		if got[0].SourceName != "decision-foo.md" {
			t.Errorf("source_name lost: %s", got[0].SourceName)
		}
		if got[0].ActorKind == nil || *got[0].ActorKind != "companion:claude-code" {
			t.Errorf("actor_kind lost: %v", got[0].ActorKind)
		}
		if got[0].RepoScope == nil || *got[0].RepoScope != "github.com/owner/repo" {
			t.Errorf("repo_scope lost: %v", got[0].RepoScope)
		}
	})

	// GitHub #76 (2026-10-05 audit), design 22 round 2: a reinstate is an
	// admit whose row names the reinstated chunk; a fresh admit names none.
	t.Run("ReinstatedChunkID_round_trips", func(t *testing.T) {
		project := uniqueID("proj")
		chunkID := uniqueID("chunk")
		a := newAudit(project, "companion:hermes:note", persistence.MemoryIngestAuditAdmitted)
		a.ReinstatedChunkID = &chunkID
		if err := repo.Record(ctx, a); err != nil {
			t.Fatalf("Record: %v", err)
		}
		fresh := newAudit(project, "companion:hermes:note", persistence.MemoryIngestAuditAdmitted)
		fresh.IngestedAt = a.IngestedAt.Add(-time.Second)
		if err := repo.Record(ctx, fresh); err != nil {
			t.Fatalf("Record fresh: %v", err)
		}
		got, err := repo.ListByProject(ctx, project, 10)
		if err != nil || len(got) != 2 {
			t.Fatalf("ListByProject: %d rows, %v", len(got), err)
		}
		if got[0].ReinstatedChunkID == nil || *got[0].ReinstatedChunkID != chunkID {
			t.Errorf("reinstated_chunk_id lost: %v", got[0].ReinstatedChunkID)
		}
		if got[0].GateFailed != nil {
			t.Errorf("gate_failed on a reinstate = %v, want NULL", *got[0].GateFailed)
		}
		if got[1].ReinstatedChunkID != nil {
			t.Errorf("a fresh admit names a reinstated chunk: %v", *got[1].ReinstatedChunkID)
		}
	})

	t.Run("ListByProject_orders_newest_first", func(t *testing.T) {
		project := uniqueID("proj")
		for i := 0; i < 3; i++ {
			a := newAudit(project, fmt.Sprintf("doc-%d", i), persistence.MemoryIngestAuditAdmitted)
			a.IngestedAt = time.Now().UTC().Add(time.Duration(i) * time.Second)
			_ = repo.Record(ctx, a)
		}
		got, _ := repo.ListByProject(ctx, project, 10)
		if len(got) != 3 {
			t.Fatalf("got %d rows", len(got))
		}
		for i := 0; i < len(got)-1; i++ {
			if got[i].IngestedAt.Before(got[i+1].IngestedAt) {
				t.Errorf("ListByProject not DESC at index %d", i)
			}
		}
	})

	t.Run("ListByProject_limit_caps", func(t *testing.T) {
		project := uniqueID("proj")
		for i := 0; i < 5; i++ {
			_ = repo.Record(ctx, newAudit(project, "x", persistence.MemoryIngestAuditAdmitted))
		}
		got, _ := repo.ListByProject(ctx, project, 2)
		if len(got) != 2 {
			t.Errorf("limit=2 returned %d", len(got))
		}
	})

	t.Run("List_rejects_unbounded_pagesize", func(t *testing.T) {
		_, err := repo.List(ctx, persistence.MemoryIngestAuditFilter{})
		if err == nil {
			t.Fatal("List with PageSize=0 must error (would otherwise unbound the admin page)")
		}
	})

	t.Run("List_filter_by_decision_isolates_rows", func(t *testing.T) {
		project := uniqueID("proj")
		_ = repo.Record(ctx, newAudit(project, "admitted-doc", persistence.MemoryIngestAuditAdmitted))
		_ = repo.Record(ctx, newAudit(project, "quarantined-doc", persistence.MemoryIngestAuditQuarantined))
		_ = repo.Record(ctx, newAudit(project, "rejected-doc", persistence.MemoryIngestAuditRejected))

		got, err := repo.List(ctx, persistence.MemoryIngestAuditFilter{
			ProjectID: project,
			Decision:  persistence.MemoryIngestAuditQuarantined,
			PageSize:  10,
		})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("decision=quarantined returned %d rows, want 1", len(got))
		}
		if got[0].Decision != persistence.MemoryIngestAuditQuarantined {
			t.Errorf("wrong decision returned: %s", got[0].Decision)
		}
	})

	t.Run("List_filter_by_actor_kind_isolates_rows", func(t *testing.T) {
		project := uniqueID("proj")
		a1 := newAudit(project, "companion-doc", persistence.MemoryIngestAuditAdmitted)
		a2 := newAudit(project, "agent-doc", persistence.MemoryIngestAuditAdmitted)
		agentKind := "agent"
		a2.ActorKind = &agentKind
		_ = repo.Record(ctx, a1)
		_ = repo.Record(ctx, a2)

		got, _ := repo.List(ctx, persistence.MemoryIngestAuditFilter{
			ProjectID: project,
			ActorKind: "companion:claude-code",
			PageSize:  10,
		})
		if len(got) != 1 {
			t.Errorf("actor_kind filter returned %d, want 1", len(got))
		}
	})

	t.Run("List_filter_by_repo_scope_isolates_rows", func(t *testing.T) {
		project := uniqueID("proj")
		a1 := newAudit(project, "scoped-x", persistence.MemoryIngestAuditAdmitted)
		a2 := newAudit(project, "scoped-y", persistence.MemoryIngestAuditAdmitted)
		other := "github.com/other/repo"
		a2.RepoScope = &other
		_ = repo.Record(ctx, a1)
		_ = repo.Record(ctx, a2)

		got, _ := repo.List(ctx, persistence.MemoryIngestAuditFilter{
			ProjectID: project,
			RepoScope: "github.com/owner/repo",
			PageSize:  10,
		})
		if len(got) != 1 {
			t.Errorf("repo_scope filter returned %d, want 1", len(got))
		}
	})
}

// seedHealingTrigger inserts a workflow_healing_triggers row so the
// candidate suite can satisfy the FK trigger_id →
// workflow_healing_triggers(id). Returns the seeded trigger ID.
func seedHealingTrigger(t *testing.T, ctx context.Context, repo persistence.WorkflowHealingTriggerRepository, projectID, workflowID string) string {
	t.Helper()
	now := time.Now().UTC()
	tr := &persistence.HealingTrigger{
		ProjectID:            projectID,
		WorkflowID:           workflowID,
		TriggerClass:         persistence.HealingTriggerFailureRateSpike,
		BaselineStart:        now.Add(-48 * time.Hour),
		BaselineEnd:          now.Add(-24 * time.Hour),
		ComparisonStart:      now.Add(-24 * time.Hour),
		ComparisonEnd:        now,
		MetricName:           "failure_rate",
		BaselineValue:        0.1,
		ComparisonValue:      0.4,
		ThresholdValue:       0.25,
		EvidenceExecutionIDs: []string{uniqueID("exec"), uniqueID("exec")},
	}
	if err := repo.Insert(ctx, tr); err != nil {
		t.Fatalf("seedHealingTrigger: %v", err)
	}
	return tr.ID
}

// RunHealingCandidateSuite exercises the
// WorkflowHealingCandidateRepository contract: insert/get round-trip,
// list filtering, status transitions, and the promote/reject
// terminal guards. Takes triggerRepo to seed the FK parent
// (workflow_healing_candidates.trigger_id →
// workflow_healing_triggers(id) on Postgres).
func RunHealingCandidateSuite(t *testing.T, repo persistence.WorkflowHealingCandidateRepository, triggerRepo persistence.WorkflowHealingTriggerRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	workflow := "wf-" + uniqueID("x")
	triggerID := seedHealingTrigger(t, ctx, triggerRepo, project, workflow)

	newCandidate := func() *persistence.HealingCandidate {
		return &persistence.HealingCandidate{
			TriggerID:           triggerID,
			ProjectID:           project,
			WorkflowID:          workflow,
			ProposalID:          uniqueID("wpr"),
			BaselineGenomeHash:  "abc123",
			CandidateGenomeHash: "def456",
			CandidateClass:      persistence.HealingCandidateRetryBudget,
			ProposalDiff:        "--- a\n+++ b",
			Motivation:          "retry loop on step build",
			ExpectedEffect:      "fewer retries",
			RiskLevel:           persistence.HealingRiskLow,
		}
	}

	t.Run("Get_unknown_returns_ErrNotFound", func(t *testing.T) {
		_, err := repo.Get(ctx, uniqueID("missing"))
		if !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("Get unknown: want ErrNotFound, got %v", err)
		}
	})

	t.Run("Insert_then_Get_roundtrips_and_defaults", func(t *testing.T) {
		c := newCandidate()
		if err := repo.Insert(ctx, c); err != nil {
			t.Fatalf("Insert: %v", err)
		}
		if c.ID == "" {
			t.Fatal("Insert did not stamp ID")
		}
		got, err := repo.Get(ctx, c.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Status != persistence.HealingCandidateDraft {
			t.Errorf("default status = %q, want draft", got.Status)
		}
		if got.ProposalID != c.ProposalID || got.WorkflowID != workflow {
			t.Errorf("roundtrip mismatch: %+v", got)
		}
		if got.CandidateClass != persistence.HealingCandidateRetryBudget {
			t.Errorf("class = %q", got.CandidateClass)
		}
		if got.RiskLevel != persistence.HealingRiskLow {
			t.Errorf("risk = %q", got.RiskLevel)
		}
		if got.PromotedAt != nil {
			t.Errorf("PromotedAt should be nil before promotion")
		}
	})

	t.Run("Insert_rejects_missing_required_fields", func(t *testing.T) {
		if err := repo.Insert(ctx, &persistence.HealingCandidate{ProjectID: project}); err == nil {
			t.Fatal("Insert with missing trigger_id/proposal_id should error")
		}
	})

	t.Run("List_filters_by_trigger_and_status", func(t *testing.T) {
		c := newCandidate()
		if err := repo.Insert(ctx, c); err != nil {
			t.Fatalf("Insert: %v", err)
		}
		got, err := repo.List(ctx, persistence.HealingCandidateListFilter{TriggerID: triggerID})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) < 1 {
			t.Fatalf("List by trigger returned %d rows", len(got))
		}
		for _, row := range got {
			if row.TriggerID != triggerID {
				t.Errorf("List leaked row from trigger %q", row.TriggerID)
			}
		}
		// Status filter: nothing is promoted yet.
		promoted, err := repo.List(ctx, persistence.HealingCandidateListFilter{
			TriggerID: triggerID,
			Status:    persistence.HealingCandidatePromoted,
		})
		if err != nil {
			t.Fatalf("List(promoted): %v", err)
		}
		if len(promoted) != 0 {
			t.Errorf("expected no promoted rows, got %d", len(promoted))
		}
	})

	t.Run("SetStatus_moves_through_trial_states", func(t *testing.T) {
		c := newCandidate()
		_ = repo.Insert(ctx, c)
		if err := repo.SetStatus(ctx, c.ID, persistence.HealingCandidateTrialRunning); err != nil {
			t.Fatalf("SetStatus(running): %v", err)
		}
		got, _ := repo.Get(ctx, c.ID)
		if got.Status != persistence.HealingCandidateTrialRunning {
			t.Errorf("status = %q, want trial_running", got.Status)
		}
		if err := repo.SetStatus(ctx, c.ID, persistence.HealingCandidateTrialPassed); err != nil {
			t.Fatalf("SetStatus(passed): %v", err)
		}
	})

	t.Run("SetStatus_rejects_terminal_target", func(t *testing.T) {
		c := newCandidate()
		_ = repo.Insert(ctx, c)
		if err := repo.SetStatus(ctx, c.ID, persistence.HealingCandidatePromoted); err == nil {
			t.Fatal("SetStatus to a terminal status should error")
		}
	})

	t.Run("SetStatus_unknown_returns_ErrNotFound", func(t *testing.T) {
		err := repo.SetStatus(ctx, uniqueID("missing"), persistence.HealingCandidateTrialRunning)
		if !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("want ErrNotFound, got %v", err)
		}
	})

	t.Run("Promote_stamps_and_is_terminal", func(t *testing.T) {
		c := newCandidate()
		_ = repo.Insert(ctx, c)
		if err := repo.Promote(ctx, c.ID, "operator@example.com"); err != nil {
			t.Fatalf("Promote: %v", err)
		}
		got, _ := repo.Get(ctx, c.ID)
		if got.Status != persistence.HealingCandidatePromoted {
			t.Errorf("status = %q, want promoted", got.Status)
		}
		if got.PromotedBy != "operator@example.com" {
			t.Errorf("promoted_by = %q", got.PromotedBy)
		}
		if got.PromotedAt == nil {
			t.Errorf("promoted_at not stamped")
		}
		// Second promote on a terminal row is a no-op → ErrNotFound.
		if err := repo.Promote(ctx, c.ID, "other@example.com"); !errors.Is(err, persistence.ErrNotFound) {
			t.Errorf("re-promote: want ErrNotFound, got %v", err)
		}
		// Reject after promote also refuses.
		if err := repo.Reject(ctx, c.ID); !errors.Is(err, persistence.ErrNotFound) {
			t.Errorf("reject-after-promote: want ErrNotFound, got %v", err)
		}
	})

	t.Run("Reject_is_terminal", func(t *testing.T) {
		c := newCandidate()
		_ = repo.Insert(ctx, c)
		if err := repo.Reject(ctx, c.ID); err != nil {
			t.Fatalf("Reject: %v", err)
		}
		got, _ := repo.Get(ctx, c.ID)
		if got.Status != persistence.HealingCandidateRejected {
			t.Errorf("status = %q, want rejected", got.Status)
		}
		if err := repo.SetStatus(ctx, c.ID, persistence.HealingCandidateTrialRunning); !errors.Is(err, persistence.ErrNotFound) {
			t.Errorf("set-status-after-reject: want ErrNotFound, got %v", err)
		}
	})
}

// RunHealingTrialSuite exercises the WorkflowHealingTrialRepository
// contract: insert/get round-trip with JSONB blobs, list-by-candidate
// ordering, and the Finish transition. Takes triggerRepo +
// candidateRepo to seed the FK chain
// (trial.candidate_id → candidate.id → trigger.id).
func RunHealingTrialSuite(t *testing.T, repo persistence.WorkflowHealingTrialRepository, candidateRepo persistence.WorkflowHealingCandidateRepository, triggerRepo persistence.WorkflowHealingTriggerRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	workflow := "wf-" + uniqueID("x")
	triggerID := seedHealingTrigger(t, ctx, triggerRepo, project, workflow)

	cand := &persistence.HealingCandidate{
		TriggerID:      triggerID,
		ProjectID:      project,
		WorkflowID:     workflow,
		ProposalID:     uniqueID("wpr"),
		CandidateClass: persistence.HealingCandidateVerifierInsertion,
	}
	if err := candidateRepo.Insert(ctx, cand); err != nil {
		t.Fatalf("seed candidate: %v", err)
	}

	t.Run("Get_unknown_returns_ErrNotFound", func(t *testing.T) {
		_, err := repo.Get(ctx, uniqueID("missing"))
		if !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("want ErrNotFound, got %v", err)
		}
	})

	t.Run("Insert_then_Get_roundtrips_jsonb_and_defaults", func(t *testing.T) {
		tr := &persistence.HealingTrial{
			CandidateID:          cand.ID,
			Mode:                 persistence.HealingTrialModeStatic,
			EvidenceExecutionIDs: []string{"exec-1", "exec-2"},
		}
		if err := repo.Insert(ctx, tr); err != nil {
			t.Fatalf("Insert: %v", err)
		}
		if tr.ID == "" {
			t.Fatal("Insert did not stamp ID")
		}
		got, err := repo.Get(ctx, tr.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Verdict != persistence.HealingTrialPending {
			t.Errorf("default verdict = %q, want pending", got.Verdict)
		}
		if got.Mode != persistence.HealingTrialModeStatic {
			t.Errorf("mode = %q", got.Mode)
		}
		if len(got.EvidenceExecutionIDs) != 2 || got.EvidenceExecutionIDs[0] != "exec-1" {
			t.Errorf("evidence roundtrip = %v", got.EvidenceExecutionIDs)
		}
		if got.BaselineSummary != "{}" || got.Scorecard != "{}" {
			t.Errorf("empty blobs should default to '{}', got baseline=%q scorecard=%q", got.BaselineSummary, got.Scorecard)
		}
		if got.FinishedAt != nil {
			t.Errorf("FinishedAt should be nil before Finish")
		}
	})

	t.Run("Insert_rejects_missing_required_fields", func(t *testing.T) {
		if err := repo.Insert(ctx, &persistence.HealingTrial{CandidateID: cand.ID}); err == nil {
			t.Fatal("Insert without mode should error")
		}
		if err := repo.Insert(ctx, &persistence.HealingTrial{Mode: persistence.HealingTrialModeStatic}); err == nil {
			t.Fatal("Insert without candidate_id should error")
		}
	})

	t.Run("Finish_stamps_verdict_and_blobs", func(t *testing.T) {
		tr := &persistence.HealingTrial{
			CandidateID: cand.ID,
			Mode:        persistence.HealingTrialModeReplay,
		}
		_ = repo.Insert(ctx, tr)
		bsum := `{"runs":5,"successes":4}`
		csum := `{"runs":5,"successes":5}`
		score := `{"success_delta":0.2,"verdict":"passed"}`
		if err := repo.Finish(ctx, tr.ID, persistence.HealingTrialPassed, bsum, csum, score); err != nil {
			t.Fatalf("Finish: %v", err)
		}
		got, _ := repo.Get(ctx, tr.ID)
		if got.Verdict != persistence.HealingTrialPassed {
			t.Errorf("verdict = %q, want passed", got.Verdict)
		}
		if got.FinishedAt == nil {
			t.Errorf("finished_at not stamped")
		}
		if !jsonEqual(t, []byte(got.CandidateSummary), []byte(csum)) {
			t.Errorf("candidate_summary = %q, want %q", got.CandidateSummary, csum)
		}
		if !jsonEqual(t, []byte(got.Scorecard), []byte(score)) {
			t.Errorf("scorecard = %q, want %q", got.Scorecard, score)
		}
	})

	t.Run("Finish_unknown_returns_ErrNotFound", func(t *testing.T) {
		err := repo.Finish(ctx, uniqueID("missing"), persistence.HealingTrialFailed, "{}", "{}", "{}")
		if !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("want ErrNotFound, got %v", err)
		}
	})

	t.Run("ListByCandidate_newest_first", func(t *testing.T) {
		c2 := &persistence.HealingCandidate{
			TriggerID:      triggerID,
			ProjectID:      project,
			WorkflowID:     workflow,
			ProposalID:     uniqueID("wpr"),
			CandidateClass: persistence.HealingCandidateArchitect,
		}
		_ = candidateRepo.Insert(ctx, c2)
		first := &persistence.HealingTrial{CandidateID: c2.ID, Mode: persistence.HealingTrialModeStatic}
		_ = repo.Insert(ctx, first)
		second := &persistence.HealingTrial{CandidateID: c2.ID, Mode: persistence.HealingTrialModeReplay}
		second.StartedAt = time.Now().UTC().Add(1 * time.Second)
		_ = repo.Insert(ctx, second)

		got, err := repo.ListByCandidate(ctx, c2.ID)
		if err != nil {
			t.Fatalf("ListByCandidate: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("want 2 trials, got %d", len(got))
		}
		if got[0].ID != second.ID {
			t.Errorf("newest-first ordering broken: got[0]=%s want %s", got[0].ID, second.ID)
		}
		for _, row := range got {
			if row.CandidateID != c2.ID {
				t.Errorf("ListByCandidate leaked row from %q", row.CandidateID)
			}
		}
	})
}

// RunIdentityRepositorySuite exercises the persistence.IdentityRepository
// contract: user/group/membership/project writes plus the resolver's
// single-round-trip join (ResolvePrincipalRows) consumed by
// internal/authz. The matrix codifies the Task-4 slice-review pins:
// the revoked_at filter is real (revoked binding → zero rows), the
// admin/user mixed shape (admin row carries a genuinely-nil ProjectID),
// literal '*' project passthrough, wholesale project replacement, and
// the best-effort touch. Fixtures use uniqueID-stamped IDs (prefixes
// user/grp/grpname/uident) so concurrent runs never collide; see the
// repotest_integration_test.go cleanup hook for the matching purge.
func RunIdentityRepositorySuite(t *testing.T, repo persistence.IdentityRepository) {
	t.Helper()
	ctx := context.Background()

	mkUser := func(t *testing.T) *persistence.User {
		t.Helper()
		u := &persistence.User{
			ID:          uniqueID("user"),
			DisplayName: "test user",
			CreatedAt:   time.Now().UTC(),
		}
		if err := repo.CreateUser(ctx, u); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		return u
	}
	mkGroup := func(t *testing.T, role string, projects ...string) *persistence.Group {
		t.Helper()
		g := &persistence.Group{
			ID:        uniqueID("grp"),
			Name:      uniqueID("grpname"),
			Role:      role,
			CreatedAt: time.Now().UTC(),
		}
		if err := repo.CreateGroup(ctx, g); err != nil {
			t.Fatalf("CreateGroup: %v", err)
		}
		if len(projects) > 0 {
			if err := repo.SetGroupProjects(ctx, g.ID, projects); err != nil {
				t.Fatalf("SetGroupProjects: %v", err)
			}
		}
		return g
	}
	bind := func(t *testing.T, userID, channel, externalID string) {
		t.Helper()
		bound, err := repo.BindIdentity(ctx, &persistence.UserIdentity{
			ID:         uniqueID("uident"),
			UserID:     userID,
			Channel:    channel,
			ExternalID: externalID,
			Display:    "bound",
			CreatedAt:  time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("BindIdentity: %v", err)
		}
		if !bound {
			t.Fatalf("BindIdentity(%s, %s) did not bind: already held by another user", channel, externalID)
		}
	}
	projectSet := func(rows []persistence.PrincipalRow) map[string]bool {
		out := map[string]bool{}
		for _, r := range rows {
			if r.ProjectID != nil {
				out[*r.ProjectID] = true
			}
		}
		return out
	}

	t.Run("resolve_multi_group_union", func(t *testing.T) {
		u := mkUser(t)
		projA := uniqueID("proj")
		projB := uniqueID("proj")
		g1 := mkGroup(t, "user", projA)
		g2 := mkGroup(t, "user", projB, projA)
		if err := repo.AddGroupMember(ctx, g1.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember g1: %v", err)
		}
		if err := repo.AddGroupMember(ctx, g2.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember g2: %v", err)
		}
		ch, ext := "google", uniqueID("ext")
		bind(t, u.ID, ch, ext)

		rows, err := repo.ResolvePrincipalRows(ctx, ch, ext)
		if err != nil {
			t.Fatalf("ResolvePrincipalRows: %v", err)
		}
		got := projectSet(rows)
		if !got[projA] || !got[projB] {
			t.Fatalf("union project set %v missing %s/%s", got, projA, projB)
		}
		for _, r := range rows {
			if r.UserID != u.ID {
				t.Errorf("row leaked from user %q", r.UserID)
			}
			if r.Role == nil || *r.Role != "user" {
				t.Errorf("expected role=user, got %v", r.Role)
			}
		}
	})

	t.Run("resolve_unknown_identity_zero_rows", func(t *testing.T) {
		rows, err := repo.ResolvePrincipalRows(ctx, "google", uniqueID("ghost"))
		if err != nil {
			t.Fatalf("ResolvePrincipalRows: %v", err)
		}
		if len(rows) != 0 {
			t.Fatalf("unknown identity yielded %d rows, want 0", len(rows))
		}
	})

	t.Run("revoked_identity_not_resolved", func(t *testing.T) {
		// Carry-forward (a) [SECURITY PIN]: a revoked binding must
		// yield zero resolver rows, full stop.
		u := mkUser(t)
		g := mkGroup(t, "user", uniqueID("proj"))
		if err := repo.AddGroupMember(ctx, g.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember: %v", err)
		}
		ch, ext := "telegram", uniqueID("ext")
		bind(t, u.ID, ch, ext)
		// Sanity: active binding resolves before revoke.
		if rows, err := repo.ResolvePrincipalRows(ctx, ch, ext); err != nil || len(rows) == 0 {
			t.Fatalf("pre-revoke resolve: rows=%d err=%v", len(rows), err)
		}
		if err := repo.RevokeIdentity(ctx, ch, ext); err != nil {
			t.Fatalf("RevokeIdentity: %v", err)
		}
		rows, err := repo.ResolvePrincipalRows(ctx, ch, ext)
		if err != nil {
			t.Fatalf("post-revoke resolve: %v", err)
		}
		if len(rows) != 0 {
			t.Fatalf("revoked binding yielded %d rows, want 0", len(rows))
		}
	})

	t.Run("rebind_after_revoke_repoints_row", func(t *testing.T) {
		// Carry-forward (e): revoke, rebind to a DIFFERENT user, the
		// resolver must see the new user.
		u1 := mkUser(t)
		u2 := mkUser(t)
		ch, ext := "github", uniqueID("ext")
		bind(t, u1.ID, ch, ext)
		if err := repo.RevokeIdentity(ctx, ch, ext); err != nil {
			t.Fatalf("RevokeIdentity: %v", err)
		}
		// Rebind the same (channel, external_id) to u2 — BindIdentity
		// upserts on the UNIQUE constraint, clearing revoked_at.
		bind(t, u2.ID, ch, ext)
		rows, err := repo.ResolvePrincipalRows(ctx, ch, ext)
		if err != nil {
			t.Fatalf("ResolvePrincipalRows: %v", err)
		}
		if len(rows) == 0 {
			t.Fatal("rebound identity yielded zero rows")
		}
		if rows[0].UserID != u2.ID {
			t.Fatalf("rebind repoint failed: rows[0].UserID=%q want %q", rows[0].UserID, u2.ID)
		}
	})

	t.Run("disabled_user_flag_surfaces", func(t *testing.T) {
		// Carry-forward (d): the repo layer does NOT error on a
		// disabled user — it returns non-empty rows with Disabled=true.
		// authz is the layer that denies; the repo just reports.
		u := mkUser(t)
		g := mkGroup(t, "user", uniqueID("proj"))
		if err := repo.AddGroupMember(ctx, g.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember: %v", err)
		}
		if err := repo.SetUserDisabled(ctx, u.ID, true); err != nil {
			t.Fatalf("SetUserDisabled: %v", err)
		}
		ch, ext := "slack", uniqueID("ext")
		bind(t, u.ID, ch, ext)
		rows, err := repo.ResolvePrincipalRows(ctx, ch, ext)
		if err != nil {
			t.Fatalf("ResolvePrincipalRows: %v", err)
		}
		if len(rows) == 0 {
			t.Fatal("disabled user yielded zero rows; repo must not filter")
		}
		for _, r := range rows {
			if !r.Disabled {
				t.Errorf("expected Disabled=true, got false for user %q", r.UserID)
			}
		}
	})

	t.Run("group_role_check_constraint", func(t *testing.T) {
		// CHECK (role IN ('admin','user')) — "superuser" must be
		// rejected by the DB.
		g := &persistence.Group{
			ID:        uniqueID("grp"),
			Name:      uniqueID("grpname"),
			Role:      "superuser",
			CreatedAt: time.Now().UTC(),
		}
		if err := repo.CreateGroup(ctx, g); err == nil {
			t.Fatal("expected CHECK-constraint error for role=superuser, got nil")
		}
	})

	t.Run("admin_plus_user_groups_row_shape", func(t *testing.T) {
		// Carry-forward (b): a user in an admin-role group AND a
		// user-role group with two projects yields exactly 3 rows —
		// one admin row with a genuinely-nil ProjectID, and two user
		// rows each with a non-nil ProjectID.
		u := mkUser(t)
		admin := mkGroup(t, "admin") // admin groups ignore group_projects
		projA := uniqueID("proj")
		projB := uniqueID("proj")
		user := mkGroup(t, "user", projA, projB)
		if err := repo.AddGroupMember(ctx, admin.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember admin: %v", err)
		}
		if err := repo.AddGroupMember(ctx, user.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember user: %v", err)
		}
		ch, ext := "google", uniqueID("ext")
		bind(t, u.ID, ch, ext)
		rows, err := repo.ResolvePrincipalRows(ctx, ch, ext)
		if err != nil {
			t.Fatalf("ResolvePrincipalRows: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("admin+user shape: got %d rows, want 3 (1 admin×NULL + 2 user×project)", len(rows))
		}
		var adminRows, userRows int
		gotProjects := map[string]bool{}
		for _, r := range rows {
			if r.Role == nil {
				t.Fatalf("unexpected nil role in mixed-group shape: %+v", r)
			}
			switch *r.Role {
			case "admin":
				adminRows++
				if r.ProjectID != nil {
					t.Errorf("admin row ProjectID must be genuinely nil, got %q", *r.ProjectID)
				}
			case "user":
				userRows++
				if r.ProjectID == nil {
					t.Errorf("user row ProjectID must be non-nil")
				} else {
					gotProjects[*r.ProjectID] = true
				}
			default:
				t.Errorf("unexpected role %q", *r.Role)
			}
		}
		if adminRows != 1 {
			t.Errorf("admin rows = %d, want 1", adminRows)
		}
		if userRows != 2 {
			t.Errorf("user rows = %d, want 2", userRows)
		}
		if !gotProjects[projA] || !gotProjects[projB] {
			t.Errorf("user project set %v missing %s/%s", gotProjects, projA, projB)
		}
	})

	t.Run("star_project_literal_passthrough", func(t *testing.T) {
		// Carry-forward (c): project_id '*' is a literal string, not
		// an expansion — the resolver row carries it verbatim.
		u := mkUser(t)
		g := mkGroup(t, "user", "*")
		if err := repo.AddGroupMember(ctx, g.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember: %v", err)
		}
		ch, ext := "google", uniqueID("ext")
		bind(t, u.ID, ch, ext)
		rows, err := repo.ResolvePrincipalRows(ctx, ch, ext)
		if err != nil {
			t.Fatalf("ResolvePrincipalRows: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("star group: got %d rows, want 1", len(rows))
		}
		if rows[0].ProjectID == nil || *rows[0].ProjectID != "*" {
			t.Fatalf("expected literal '*' ProjectID, got %v", rows[0].ProjectID)
		}
	})

	t.Run("set_group_projects_wholesale_replace", func(t *testing.T) {
		// SetGroupProjects is wholesale, not additive: setting {c}
		// after {a,b} must leave only c visible to the resolver.
		u := mkUser(t)
		projA := uniqueID("proj")
		projB := uniqueID("proj")
		projC := uniqueID("proj")
		g := mkGroup(t, "user", projA, projB)
		if err := repo.AddGroupMember(ctx, g.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember: %v", err)
		}
		if err := repo.SetGroupProjects(ctx, g.ID, []string{projC}); err != nil {
			t.Fatalf("SetGroupProjects replace: %v", err)
		}
		ch, ext := "google", uniqueID("ext")
		bind(t, u.ID, ch, ext)
		rows, err := repo.ResolvePrincipalRows(ctx, ch, ext)
		if err != nil {
			t.Fatalf("ResolvePrincipalRows: %v", err)
		}
		got := projectSet(rows)
		if len(got) != 1 || !got[projC] {
			t.Fatalf("wholesale replace: project set %v, want only %s", got, projC)
		}
	})

	t.Run("resolve_user_by_id", func(t *testing.T) {
		// Session-path resolver: ResolveUserPrincipalRows keys on
		// users.id directly (no binding join — login already resolved
		// it). Same joined-row contract; assert non-empty + project
		// surfaces.
		u := mkUser(t)
		proj := uniqueID("proj")
		g := mkGroup(t, "user", proj)
		if err := repo.AddGroupMember(ctx, g.ID, u.ID); err != nil {
			t.Fatalf("AddGroupMember: %v", err)
		}
		rows, err := repo.ResolveUserPrincipalRows(ctx, u.ID)
		if err != nil {
			t.Fatalf("ResolveUserPrincipalRows: %v", err)
		}
		if len(rows) == 0 {
			t.Fatal("ResolveUserPrincipalRows yielded zero rows for an existing user")
		}
		for _, r := range rows {
			if r.UserID != u.ID {
				t.Errorf("row leaked from user %q", r.UserID)
			}
		}
		if got := projectSet(rows); !got[proj] {
			t.Fatalf("project set %v missing %s", got, proj)
		}
	})

	t.Run("resolve_user_by_id_unknown_zero_rows", func(t *testing.T) {
		rows, err := repo.ResolveUserPrincipalRows(ctx, uniqueID("ghostuser"))
		if err != nil {
			t.Fatalf("ResolveUserPrincipalRows: %v", err)
		}
		if len(rows) != 0 {
			t.Fatalf("unknown user yielded %d rows, want 0", len(rows))
		}
	})

	t.Run("touch_last_used_best_effort", func(t *testing.T) {
		// TouchIdentityLastUsed on a revoked binding affects zero rows
		// but must return nil — it is fired async and stale is harmless.
		u := mkUser(t)
		ch, ext := "telegram", uniqueID("ext")
		bind(t, u.ID, ch, ext)
		if err := repo.RevokeIdentity(ctx, ch, ext); err != nil {
			t.Fatalf("RevokeIdentity: %v", err)
		}
		if err := repo.TouchIdentityLastUsed(ctx, ch, ext); err != nil {
			t.Fatalf("TouchIdentityLastUsed on revoked binding must be nil, got %v", err)
		}
	})
}

// RunExecutionNarrationSuite exercises the
// persistence.ExecutionNarrationRepository contract: Insert assigns
// a monotonic per-execution seq (starting at 0), ListByExecution
// returns rows ordered by seq ascending and scoped to the requested
// execution only, and the degraded/metadata/step_id fields round-
// trip. Both backends must agree — a divergence here means the
// narrator's story would render in a different order on Postgres vs
// SQLite.
//
// It takes an ExecutionRepository and TaskRepository alongside the
// ExecutionNarrationRepository under test because postgres enforces
// the execution_narration.execution_id
// FK to executions(id) (ON DELETE CASCADE — narrated-execution-design
// .md §5.3), and executions.task_id in turn FKs to tasks(id) — the
// same two-hop parent chain RunExecutionRepositorySuite seeds via
// TaskRepository. SQLite builds with FKs off so seeding would be
// optional there, but the shared suite seeds real parent rows on
// both backends to enforce the production-shape contract.
//
// (Incident 2026-07-09/10: the suite used to call repo.Insert with a
// bare uniqueID("exec") string and no parent executions row. SQLite
// silently accepted it; Postgres rejected every Insert with
// "violates foreign key constraint execution_narration_execution_id_
// fkey", failing insert_assigns_monotonic_seq_per_execution and
// list_by_execution_ordered_by_seq_and_scoped in CI while the SQLite
// run of the identical suite passed. Fixed by seeding a real
// task+execution row per execution_id before inserting narration.)
func RunExecutionNarrationSuite(t *testing.T, repo persistence.ExecutionNarrationRepository, execRepo persistence.ExecutionRepository, taskRepo persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()

	// seedExecution creates a task row and an execution row (with ID
	// execID) so a narration row's execution_id FK resolves on
	// Postgres. taskRepo seeds the execution's task_id FK in turn.
	seedExecution := func(t *testing.T, execID, projectID string) {
		t.Helper()
		task := newQueuedTask(projectID)
		if err := taskRepo.Create(ctx, task); err != nil {
			t.Fatalf("seedExecution: taskRepo.Create: %v", err)
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		exec := &persistence.Execution{
			ID:         execID,
			TaskID:     task.ID,
			ProjectID:  projectID,
			WorkflowID: "wf-x",
			Status:     persistence.ExecutionStatusRunning,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if err := execRepo.Create(ctx, exec); err != nil {
			t.Fatalf("seedExecution: execRepo.Create: %v", err)
		}
	}

	t.Run("insert_assigns_monotonic_seq_per_execution", func(t *testing.T) {
		runNarrationSeqAssignmentCase(ctx, t, repo, seedExecution)
	})
	t.Run("list_by_execution_ordered_by_seq_and_scoped", func(t *testing.T) {
		runNarrationListOrderingCase(ctx, t, repo, seedExecution)
	})
	t.Run("list_by_execution_unknown_returns_empty", func(t *testing.T) {
		rows, err := repo.ListByExecution(ctx, uniqueID("ghost-exec"))
		if err != nil {
			t.Fatalf("ListByExecution: %v", err)
		}
		if len(rows) != 0 {
			t.Fatalf("unknown execution returned %d rows, want 0", len(rows))
		}
	})
}

// runNarrationSeqAssignmentCase asserts Insert assigns a monotonic,
// 0-based seq per execution_id, and that a second execution_id gets
// its own independent counter starting at 0.
func runNarrationSeqAssignmentCase(ctx context.Context, t *testing.T, repo persistence.ExecutionNarrationRepository, seedExecution func(t *testing.T, execID, projectID string)) {
	t.Helper()
	exec := uniqueID("exec")
	project := uniqueID("proj")
	task := uniqueID("task")
	seedExecution(t, exec, project)

	var seqs []int64
	for i, kind := range []string{
		persistence.ExecutionNarrationKindStep,
		persistence.ExecutionNarrationKindTool,
		persistence.ExecutionNarrationKindCompletion,
	} {
		seq, err := repo.Insert(ctx, &persistence.ExecutionNarration{
			ID:          uniqueID("nar"),
			ProjectID:   project,
			TaskID:      task,
			ExecutionID: exec,
			StepID:      fmt.Sprintf("s%d", i),
			Kind:        kind,
			Text:        fmt.Sprintf("line %d", i),
		})
		if err != nil {
			t.Fatalf("Insert %d: %v", i, err)
		}
		seqs = append(seqs, seq)
	}
	for i, s := range seqs {
		if s != int64(i) {
			t.Errorf("seq[%d] = %d, want %d (0-based monotonic per execution)", i, s, i)
		}
	}

	// A second, unrelated execution starts its own seq at 0 — seq is
	// per-execution, not global.
	other := uniqueID("exec")
	seedExecution(t, other, project)
	seq, err := repo.Insert(ctx, &persistence.ExecutionNarration{
		ID:          uniqueID("nar"),
		ProjectID:   project,
		TaskID:      task,
		ExecutionID: other,
		Kind:        persistence.ExecutionNarrationKindMilestone,
		Text:        "unrelated",
	})
	if err != nil {
		t.Fatalf("Insert (other execution): %v", err)
	}
	if seq != 0 {
		t.Errorf("seq for a fresh execution_id = %d, want 0", seq)
	}
}

// runNarrationListOrderingCase asserts ListByExecution returns rows
// ordered by seq, scoped to the requested execution only, and that
// degraded/metadata/step_id round-trip.
func runNarrationListOrderingCase(ctx context.Context, t *testing.T, repo persistence.ExecutionNarrationRepository, seedExecution func(t *testing.T, execID, projectID string)) {
	t.Helper()
	exec := uniqueID("exec")
	project := uniqueID("proj")
	task := uniqueID("task")
	seedExecution(t, exec, project)
	meta := []byte(`{"hint":"read_this"}`)

	texts := []string{"first", "second", "third"}
	for _, text := range texts {
		degraded := text == "second"
		var metaArg []byte
		if text == "third" {
			metaArg = meta
		}
		if _, err := repo.Insert(ctx, &persistence.ExecutionNarration{
			ID:          uniqueID("nar"),
			ProjectID:   project,
			TaskID:      task,
			ExecutionID: exec,
			StepID:      "s1",
			Kind:        persistence.ExecutionNarrationKindStep,
			Text:        text,
			Degraded:    degraded,
			Metadata:    metaArg,
		}); err != nil {
			t.Fatalf("Insert %q: %v", text, err)
		}
	}
	// Noise row under a different execution — must not leak in.
	noiseExec := uniqueID("exec")
	seedExecution(t, noiseExec, project)
	if _, err := repo.Insert(ctx, &persistence.ExecutionNarration{
		ID:          uniqueID("nar"),
		ProjectID:   project,
		TaskID:      task,
		ExecutionID: noiseExec,
		Kind:        persistence.ExecutionNarrationKindMilestone,
		Text:        "noise",
	}); err != nil {
		t.Fatalf("Insert (noise): %v", err)
	}

	rows, err := repo.ListByExecution(ctx, exec)
	if err != nil {
		t.Fatalf("ListByExecution: %v", err)
	}
	if len(rows) != len(texts) {
		t.Fatalf("ListByExecution returned %d rows, want %d", len(rows), len(texts))
	}
	assertNarrationRowsMatch(t, rows, texts, exec)
	if !rows[1].Degraded {
		t.Errorf("row[1] (%q) should be Degraded=true", rows[1].Text)
	}
	if rows[0].Degraded || rows[2].Degraded {
		t.Errorf("only row[1] should be Degraded")
	}
	if !jsonEqual(t, rows[2].Metadata, meta) {
		t.Errorf("row[2].Metadata = %s, want %s", rows[2].Metadata, meta)
	}
	if len(rows[0].Metadata) != 0 {
		t.Errorf("row[0].Metadata should be empty, got %s", rows[0].Metadata)
	}
}

func assertNarrationRowsMatch(t *testing.T, rows []*persistence.ExecutionNarration, texts []string, exec string) {
	t.Helper()
	for i, row := range rows {
		if row.Text != texts[i] {
			t.Errorf("row[%d].Text = %q, want %q (seq order)", i, row.Text, texts[i])
		}
		if row.Seq != int64(i) {
			t.Errorf("row[%d].Seq = %d, want %d", i, row.Seq, i)
		}
		if row.ExecutionID != exec {
			t.Errorf("row[%d].ExecutionID = %q, want %q", i, row.ExecutionID, exec)
		}
		if row.StepID != "s1" {
			t.Errorf("row[%d].StepID = %q, want s1", i, row.StepID)
		}
	}
}

// RunStepLatencySuite — StepLatencyP95ByStep contract: per-(project,
// workflow, step, role, model) p95 over the window, workflow id joined from
// the owning execution, durationless rows skipped (LLD 2026-07-11-control-
// plane-actionable-proposals §4.4). Takes the execution + task repos because
// the aggregation JOINs executions (and postgres enforces the task FK).
// pendingOutcomeSweeper is the optional capability RunPendingOutcomeBackstopSuite
// exercises. Declared here rather than on
// persistence.ExecutionStepOutcomeRepository so one caller's backstop does not
// force the method onto every test double in the tree.
type pendingOutcomeSweeper interface {
	SweepPendingForTerminalExecutions(ctx context.Context, olderThan time.Duration, limit int) (int64, error)
}

// taskOrphanSweeper is the per-task sweep the executor's supersede paths call
// the moment they terminalise a task's leftover executions. Same optional-
// capability shape as pendingOutcomeSweeper above, for the same reason.
type taskOrphanSweeper interface {
	SweepPendingForTaskOrphans(ctx context.Context, taskID string) (int64, error)
}

// RunPendingOutcomeBackstopSuite pins the contract of the pending-outcome
// backstop on every backend that implements it.
//
// Regression, measured 2026-08-18: 393 of adaptive's 673 step outcomes over 30
// days were stuck at pending_validation — documented as "never the final state"
// — because SweepPending only covers the execution its caller closes, while
// cascadeOrphanExecutions, supersedeStaleExecutions and the watchdog's
// orphan-PAUSED sweep terminalise a task's OTHER executions without touching
// the rows beneath them. pending_validation counts as neither ok nor failure,
// so the fleet's highest-volume workflow had no usable step-outcome record.
//
// The four properties below are the whole contract, and each one is a way the
// sweep could do damage if it were written carelessly.
func RunPendingOutcomeBackstopSuite(t *testing.T, outcomes persistence.ExecutionStepOutcomeRepository, execs persistence.ExecutionRepository, tasks persistence.TaskRepository) {
	t.Helper()
	sweeper, ok := outcomes.(pendingOutcomeSweeper)
	if !ok {
		t.Skip("backend does not implement SweepPendingForTerminalExecutions")
	}
	h := newPendingOutcomeFixture(t, outcomes, execs, tasks)

	// The stranded row: terminal execution, well past the settle grace.
	stranded := h.seedExec(t, persistence.ExecutionStatusCancelled, time.Hour)
	h.seedPending(t, stranded)
	// Still running: its step may yet be finalized by a consumer.
	live := h.seedExec(t, persistence.ExecutionStatusRunning, 0)
	h.seedPending(t, live)
	// Terminal but only just — inside the grace, where a terminal path is
	// plausibly mid-sweep and would finalize this row correctly itself.
	fresh := h.seedExec(t, persistence.ExecutionStatusCompleted, time.Minute)
	h.seedPending(t, fresh)

	// The sweep spans every project, so on the shared Postgres lane database
	// rows earlier tests left can qualify too (#374): sweep them all, and judge
	// this suite's three rows one by one below rather than by the count.
	n, err := sweeper.SweepPendingForTerminalExecutions(h.ctx, 10*time.Minute, 1_000_000)
	if err != nil {
		t.Fatalf("SweepPendingForTerminalExecutions: %v", err)
	}
	if n < 1 {
		t.Errorf("swept %d rows, want at least the stranded one", n)
	}
	if got := h.outcomeOf(t, stranded); got != string(stepoutcome.Orphaned) {
		t.Errorf("stranded row = %q, want %q — a row under a terminal execution must never "+
			"stay pending_validation, which counts as neither ok nor failure. And it must not "+
			"be `superseded` either: that is the OPERATOR's word for retry-from-step, and using "+
			"it here made 809 of 835 such rows unreadable (design 2026-09-04-orphaned-step-outcomes)",
			got, stepoutcome.Orphaned)
	}
	if got := h.outcomeOf(t, live); got != "pending_validation" {
		t.Errorf("row under a RUNNING execution = %q, want pending_validation left alone: "+
			"its consumer may still finalize it properly", got)
	}
	if got := h.outcomeOf(t, fresh); got != "pending_validation" {
		t.Errorf("row under a just-terminal execution = %q, want pending_validation: the "+
			"settle grace exists so this sweep cannot race a terminal path mid-sweep", got)
	}

	runPendingOutcomeGuardCases(t, h, sweeper)
	runTaskOrphanSweepCases(t, outcomes, execs, tasks)
}

// runTaskOrphanSweepCases pins the per-task sweep the supersede paths call.
//
// It is the same contract as the backstop with the grace removed — the caller
// has just terminalised these executions itself, so there is nothing to race —
// and one property the backstop does not have: it must not touch another task's
// rows, because it is handed a task id rather than a global predicate.
func runTaskOrphanSweepCases(t *testing.T, outcomes persistence.ExecutionStepOutcomeRepository,
	execs persistence.ExecutionRepository, tasks persistence.TaskRepository) {
	t.Helper()
	sweeper, ok := outcomes.(taskOrphanSweeper)
	if !ok {
		t.Skip("backend does not implement SweepPendingForTaskOrphans")
	}
	h := newPendingOutcomeFixture(t, outcomes, execs, tasks)

	// One task with a cancelled execution (the supersede shape) and a live
	// one; a second task that must be untouched.
	mine := newQueuedTask(h.project)
	if err := tasks.Create(h.ctx, mine); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	cancelled := h.seedExecForTask(t, mine.ID, persistence.ExecutionStatusCancelled)
	running := h.seedExecForTask(t, mine.ID, persistence.ExecutionStatusRunning)
	h.seedPending(t, cancelled)
	h.seedPending(t, running)

	other := h.seedExec(t, persistence.ExecutionStatusCancelled, time.Hour)
	h.seedPending(t, other)

	n, err := sweeper.SweepPendingForTaskOrphans(h.ctx, mine.ID)
	if err != nil {
		t.Fatalf("SweepPendingForTaskOrphans: %v", err)
	}
	if n != 1 {
		t.Errorf("swept %d rows, want 1 — only the terminal execution of THIS task qualifies", n)
	}
	if got := h.outcomeOf(t, cancelled); got != string(stepoutcome.Orphaned) {
		t.Errorf("row under this task's cancelled execution = %q, want %q", got, stepoutcome.Orphaned)
	}
	if got := h.outcomeOf(t, running); got != "pending_validation" {
		t.Errorf("row under a RUNNING execution = %q, want pending_validation: its consumer may still finalize it", got)
	}
	if got := h.outcomeOf(t, other); got != "pending_validation" {
		t.Errorf("another task's row = %q, want untouched — this sweep is scoped by task id", got)
	}
	// Idempotent: a second call finds nothing.
	if again, err := sweeper.SweepPendingForTaskOrphans(h.ctx, mine.ID); err != nil || again != 0 {
		t.Errorf("second sweep = (%d, %v), want (0, nil)", again, err)
	}
	// An empty task id is a no-op, not a table-wide update.
	if n, err := sweeper.SweepPendingForTaskOrphans(h.ctx, ""); err != nil || n != 0 {
		t.Errorf("empty task id = (%d, %v), want (0, nil) — never a global sweep", n, err)
	}
	if got := h.outcomeOf(t, other); got != "pending_validation" {
		t.Errorf("another task's row after the empty-id call = %q, want untouched", got)
	}
}

// runPendingOutcomeGuardCases covers the two ways a careless sweep does damage
// beyond mislabelling: running twice, and being handed a non-positive batch.
func runPendingOutcomeGuardCases(t *testing.T, h *pendingOutcomeFixture, sweeper pendingOutcomeSweeper) {
	t.Helper()
	// Idempotent: nothing left to do on a second pass. The first pass was
	// unbounded, so no qualifying row is left anywhere in the table (#374).
	again, err := sweeper.SweepPendingForTerminalExecutions(h.ctx, 10*time.Minute, 1_000_000)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if again != 0 {
		t.Errorf("second sweep relabelled %d rows, want 0 — the sweep must be idempotent", again)
	}

	// A non-positive limit is a no-op, not an unbounded sweep: a caller that
	// computes its batch size must not accidentally relabel the whole table.
	old := h.seedExec(t, persistence.ExecutionStatusFailed, time.Hour)
	h.seedPending(t, old)
	if zero, zerr := sweeper.SweepPendingForTerminalExecutions(h.ctx, 10*time.Minute, 0); zerr != nil || zero != 0 {
		t.Errorf("limit=0 swept %d rows (err %v), want 0 and no error", zero, zerr)
	}
	if got := h.outcomeOf(t, old); got != "pending_validation" {
		t.Errorf("limit=0 relabelled a row (%q) — a non-positive batch must be a no-op", got)
	}
}

// stuckStepRecorder is the watchdog's insert for the step of an execution it
// failed as stuck. Optional capability, like pendingOutcomeSweeper.
type stuckStepRecorder interface {
	RecordStuckStepOutcome(ctx context.Context, o *persistence.ExecutionStepOutcome, since time.Time) (bool, error)
}

// RunStuckStepOutcomeSuite pins the duplicate guard of the watchdog's step row
// (outcome-quality-design §S8.8, GitHub #369; found at review): the row is not
// written when the step already has one recorded at or after the last
// checkpoint (the executor got there first), it is written when the only row
// is older (an earlier visit of the same step), and a second write with the
// same id writes nothing (one row per execution, however often the watchdog
// retries).
func RunStuckStepOutcomeSuite(t *testing.T, outcomes persistence.ExecutionStepOutcomeRepository, execs persistence.ExecutionRepository, tasks persistence.TaskRepository) {
	t.Helper()
	rec, ok := outcomes.(stuckStepRecorder)
	if !ok {
		t.Fatal("backend does not implement RecordStuckStepOutcome: the watchdog cannot record a stuck step")
	}
	h := newPendingOutcomeFixture(t, outcomes, execs, tasks)
	checkpoint := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	stuckRow := func(execID string) *persistence.ExecutionStepOutcome {
		dur := int64(1234)
		now := time.Now().UTC().Truncate(time.Millisecond)
		return &persistence.ExecutionStepOutcome{
			ID: "outc_stuck_" + execID, ProjectID: h.project, TaskID: uniqueID("t"),
			ExecutionID: execID, StepID: "route", Role: "lead", Model: "m",
			Outcome: "failed", ErrorClass: "stuck_execution", ErrorDetail: "watchdog: execution stuck",
			DurationMS: &dur, FinalizedAt: &now, RecordedAt: now,
		}
	}
	rowsFor := func(execID string) []*persistence.ExecutionStepOutcome {
		t.Helper()
		rows, err := outcomes.List(h.ctx, persistence.ExecutionStepOutcomeFilter{ExecutionID: &execID})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		return rows
	}

	// No row for the step: written, and a retry with the same id writes nothing.
	fresh := h.seedExec(t, persistence.ExecutionStatusFailed, 0)
	ins, err := rec.RecordStuckStepOutcome(h.ctx, stuckRow(fresh), checkpoint)
	if err != nil || !ins {
		t.Fatalf("first write: inserted=%v err=%v, want true, nil", ins, err)
	}
	ins, err = rec.RecordStuckStepOutcome(h.ctx, stuckRow(fresh), checkpoint)
	if err != nil || ins {
		t.Fatalf("second write with the same id: inserted=%v err=%v, want false, nil", ins, err)
	}
	got := rowsFor(fresh)
	if len(got) != 1 {
		t.Fatalf("rows = %d, want 1", len(got))
	}
	r := got[0]
	if r.Outcome != "failed" || r.ErrorClass != "stuck_execution" || r.Role != "lead" || r.Model != "m" ||
		r.DurationMS == nil || *r.DurationMS != 1234 || r.FinalizedAt == nil {
		t.Errorf("row round-trip: %+v", r)
	}

	// The executor recorded the step after the checkpoint: the watchdog writes nothing.
	raced := h.seedExec(t, persistence.ExecutionStatusFailed, 0)
	h.seedPending(t, raced) // recorded now, after the checkpoint
	ins, err = rec.RecordStuckStepOutcome(h.ctx, stuckRow(raced), checkpoint)
	if err != nil || ins {
		t.Fatalf("after the executor's row: inserted=%v err=%v, want false, nil", ins, err)
	}
	if n := len(rowsFor(raced)); n != 1 {
		t.Fatalf("rows = %d, want only the executor's", n)
	}

	// The step's only row predates the checkpoint (an earlier visit): written.
	looped := h.seedExec(t, persistence.ExecutionStatusFailed, 0)
	h.seedPending(t, looped)
	ins, err = rec.RecordStuckStepOutcome(h.ctx, stuckRow(looped), time.Now().UTC().Add(time.Minute))
	if err != nil || !ins {
		t.Fatalf("after an earlier visit's row: inserted=%v err=%v, want true, nil", ins, err)
	}
	if n := len(rowsFor(looped)); n != 2 {
		t.Fatalf("rows = %d, want the earlier visit's and the watchdog's", n)
	}
	runStuckStepBoundary(t, h, rec, stuckRow)
}

// runStuckStepBoundary: a row recorded exactly at the checkpoint blocks the
// watchdog's row (>=); one a microsecond before it does not. Both drivers
// order timestamps exactly (SQLite as fixed-width nanosecond text).
func runStuckStepBoundary(t *testing.T, h *pendingOutcomeFixture, rec stuckStepRecorder, stuckRow func(string) *persistence.ExecutionStepOutcome) {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	edge := func(recordedAt time.Time) string {
		t.Helper()
		execID := h.seedExec(t, persistence.ExecutionStatusFailed, 0)
		if err := h.outcomes.Record(h.ctx, &persistence.ExecutionStepOutcome{
			ID: uniqueID("oc"), ProjectID: h.project, TaskID: uniqueID("t"),
			ExecutionID: execID, StepID: "route", Role: "lead", Model: "m",
			Outcome: "pending_validation", RecordedAt: recordedAt,
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		return execID
	}
	onEdge := edge(at)
	if ins, err := rec.RecordStuckStepOutcome(h.ctx, stuckRow(onEdge), at); err != nil || ins {
		t.Fatalf("a row exactly at the checkpoint: inserted=%v err=%v, want false, nil", ins, err)
	}
	before := edge(at.Add(-time.Microsecond))
	if ins, err := rec.RecordStuckStepOutcome(h.ctx, stuckRow(before), at); err != nil || !ins {
		t.Fatalf("a row a microsecond before the checkpoint: inserted=%v err=%v, want true, nil", ins, err)
	}
}

// pendingOutcomeFixture seeds executions and pending outcome rows for the
// backstop suite.
type pendingOutcomeFixture struct {
	ctx      context.Context
	project  string
	outcomes persistence.ExecutionStepOutcomeRepository
	execs    persistence.ExecutionRepository
	tasks    persistence.TaskRepository
}

func newPendingOutcomeFixture(t *testing.T, outcomes persistence.ExecutionStepOutcomeRepository, execs persistence.ExecutionRepository, tasks persistence.TaskRepository) *pendingOutcomeFixture {
	t.Helper()
	return &pendingOutcomeFixture{
		ctx: context.Background(), project: uniqueID("proj"),
		outcomes: outcomes, execs: execs, tasks: tasks,
	}
}

func (h *pendingOutcomeFixture) seedExec(t *testing.T, status persistence.ExecutionStatus, completedAgo time.Duration) string {
	t.Helper()
	task := newQueuedTask(h.project)
	if err := h.tasks.Create(h.ctx, task); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	at := time.Now().UTC().Add(-completedAgo).Truncate(time.Millisecond)
	e := &persistence.Execution{
		ID: uniqueID("exec"), TaskID: task.ID, ProjectID: h.project,
		WorkflowID: "wf", Status: status, CreatedAt: at, UpdatedAt: at,
	}
	if err := h.execs.Create(h.ctx, e); err != nil {
		t.Fatalf("seed execution: %v", err)
	}
	return e.ID
}

// seedPending records one pending_validation row for the lead's `route` step —
// the step that was actually stranded in production, and the only shape this
// suite needs.
// seedExecForTask seeds an execution under an EXISTING task, which the
// per-task sweep needs (seedExec mints a fresh task per execution).
func (h *pendingOutcomeFixture) seedExecForTask(t *testing.T, taskID string, status persistence.ExecutionStatus) string {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Millisecond)
	e := &persistence.Execution{
		ID: uniqueID("exec"), TaskID: taskID, ProjectID: h.project,
		WorkflowID: "wf", Status: status, CreatedAt: at, UpdatedAt: at,
	}
	if err := h.execs.Create(h.ctx, e); err != nil {
		t.Fatalf("seed execution: %v", err)
	}
	return e.ID
}

func (h *pendingOutcomeFixture) seedPending(t *testing.T, execID string) {
	const step = "route"
	t.Helper()
	if err := h.outcomes.Record(h.ctx, &persistence.ExecutionStepOutcome{
		ID: uniqueID("oc"), ProjectID: h.project, TaskID: uniqueID("t"),
		ExecutionID: execID, StepID: step, Role: "lead", Model: "m",
		Outcome: "pending_validation", RecordedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

// outcomeOf reads back the `route` row's outcome for one execution.
func (h *pendingOutcomeFixture) outcomeOf(t *testing.T, execID string) string {
	const step = "route"
	t.Helper()
	rows, err := h.outcomes.List(h.ctx, persistence.ExecutionStepOutcomeFilter{ExecutionID: &execID})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, r := range rows {
		if r.StepID == step {
			return r.Outcome
		}
	}
	t.Fatalf("no outcome row for %s/%s", execID, step)
	return ""
}

func RunStepLatencySuite(t *testing.T, outcomes persistence.ExecutionStepOutcomeRepository, execs persistence.ExecutionRepository, tasks persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")

	seedExec := func(t *testing.T, workflowID string) string {
		t.Helper()
		task := newQueuedTask(project)
		if err := tasks.Create(ctx, task); err != nil {
			t.Fatalf("seed task: %v", err)
		}
		e := &persistence.Execution{
			ID: uniqueID("exec"), TaskID: task.ID, ProjectID: project,
			WorkflowID: workflowID, Status: persistence.ExecutionStatusCompleted,
			CreatedAt: time.Now().UTC().Truncate(time.Millisecond),
			UpdatedAt: time.Now().UTC().Truncate(time.Millisecond),
		}
		if err := execs.Create(ctx, e); err != nil {
			t.Fatalf("seed execution: %v", err)
		}
		return e.ID
	}
	record := func(t *testing.T, execID, step, role, model string, durMS int64, at time.Time) {
		t.Helper()
		var d *int64
		if durMS >= 0 {
			d = &durMS
		}
		if err := outcomes.Record(ctx, &persistence.ExecutionStepOutcome{
			ID: uniqueID("oc"), ProjectID: project, TaskID: uniqueID("t"),
			ExecutionID: execID, StepID: step, Role: role, Model: model,
			Outcome: "ok", DurationMS: d, RecordedAt: at,
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	recordOutcome := func(t *testing.T, execID, step, role, model string, durMS int64, outcome string, at time.Time) {
		t.Helper()
		d := durMS
		if err := outcomes.Record(ctx, &persistence.ExecutionStepOutcome{
			ID: uniqueID("oc"), ProjectID: project, TaskID: uniqueID("t"),
			ExecutionID: execID, StepID: step, Role: role, Model: model,
			Outcome: outcome, DurationMS: &d, RecordedAt: at,
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	now := time.Now().UTC()
	execA := seedExec(t, "wf-a")
	execB := seedExec(t, "wf-b")
	// wf-a/implement: 10s, 20s, 30s → p95 = 30s (nearest-rank of 3).
	record(t, execA, "implement", "coder", "m1", 10_000, now)
	record(t, execA, "implement", "coder", "m1", 20_000, now)
	record(t, execA, "implement", "coder", "m1", 30_000, now)
	// wf-b/review: one row.
	record(t, execB, "review", "reviewer", "m2", 5_000, now)
	// Durationless row must be skipped.
	record(t, execA, "implement", "coder", "m1", -1, now)
	// Out-of-window row must be excluded.
	record(t, execA, "implement", "coder", "m1", 999_000, now.Add(-48*time.Hour))
	// "tail" reproduces the 2026-08-10 ingest incident's shape: 19 fast runs
	// and one slow one, so p95 (nearest-rank 19th of 20) sits at 10s while the
	// observed max is 100s. The reclaim path floors its suggestion at the MAX,
	// so the two must be reported separately (LLD 2026-08-10 §6.1 / D4).
	for i := 0; i < 19; i++ {
		record(t, execA, "tail", "coder", "m1", 10_000, now)
	}
	record(t, execA, "tail", "coder", "m1", 100_000, now)
	// "truncated" carries a degraded outcome. A step that timed out is not
	// over-provisioned, so the count must reach the detector.
	recordOutcome(t, execA, "truncated", "coder", "m1", 30_000, "ok", now)
	recordOutcome(t, execA, "truncated", "coder", "m1", 60_000, "timeout", now)
	// "schema" degrades WITHOUT truncating.
	recordOutcome(t, execA, "schema", "coder", "m1", 20_000, "ok", now)
	recordOutcome(t, execA, "schema", "coder", "m1", 25_000, "schema_violation", now)
	// "capped" timed out because the EXECUTION's wall clock ran out, not the
	// step's timeout: degraded (no reclaim) but not a truncation (no raise) —
	// audit 2026-10-12, GitHub #142, outcome-quality LLD §S7 #2: the shared
	// label drove inert step-timeout raises.
	{
		d := int64(40_000)
		if err := outcomes.Record(ctx, &persistence.ExecutionStepOutcome{
			ID: uniqueID("oc"), ProjectID: project, TaskID: uniqueID("t"),
			ExecutionID: execA, StepID: "capped", Role: "coder", Model: "m1",
			Outcome: "timeout", ErrorClass: persistence.StepClassWallClockExceeded,
			DurationMS: &d, RecordedAt: now,
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	stats, err := outcomes.StepLatencyP95ByStep(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("StepLatencyP95ByStep: %v", err)
	}
	var implement, review, tail, truncated, schema, capped *persistence.StepLatencyStat
	for i := range stats {
		s := &stats[i]
		if s.ProjectID != project {
			continue // other suites' residue
		}
		switch s.StepID {
		case "implement":
			implement = s
		case "review":
			review = s
		case "tail":
			tail = s
		case "truncated":
			truncated = s
		case "schema":
			schema = s
		case "capped":
			capped = s
		}
	}
	if tail == nil || truncated == nil {
		t.Fatalf("missing tail/truncated aggregation rows: %+v", stats)
	}
	if tail.P95Seconds != 10 || tail.MaxSeconds != 100 {
		t.Errorf("tail p95/max: got (%v, %v), want (10, 100) — max must be reported separately from p95",
			tail.P95Seconds, tail.MaxSeconds)
	}
	if truncated.DegradedCount != 1 || truncated.TimeoutCount != 1 {
		t.Errorf("truncated Degraded/Timeout = (%d, %d), want (1, 1)",
			truncated.DegradedCount, truncated.TimeoutCount)
	}
	// A non-timeout degradation counts as degraded (so no reclaim) but NOT as a
	// timeout (so no raise): raising a ceiling cannot fix a schema violation.
	if schema == nil {
		t.Fatalf("missing schema aggregation row: %+v", stats)
	}
	if schema.DegradedCount != 1 || schema.TimeoutCount != 0 {
		t.Errorf("schema Degraded/Timeout = (%d, %d), want (1, 0)",
			schema.DegradedCount, schema.TimeoutCount)
	}
	// The execution's wall clock, not the step's timeout, ended "capped": a
	// step-timeout raise cannot address it (outcome-quality LLD §S7 #2).
	if capped == nil {
		t.Fatalf("missing capped aggregation row: %+v", stats)
	}
	if capped.DegradedCount != 1 || capped.TimeoutCount != 0 {
		t.Errorf("capped Degraded/Timeout = (%d, %d), want (1, 0): a wall-clock stop would drive an inert step-timeout raise",
			capped.DegradedCount, capped.TimeoutCount)
	}
	if implement.DegradedCount != 0 {
		t.Errorf("implement DegradedCount = %d, want 0 (all rows are ok)", implement.DegradedCount)
	}
	if implement == nil || review == nil {
		t.Fatalf("missing aggregation rows: %+v", stats)
	}
	if implement.WorkflowID != "wf-a" || implement.Role != "coder" || implement.Model != "m1" {
		t.Errorf("implement attribution wrong: %+v", implement)
	}
	if implement.Count != 3 || implement.P95Seconds != 30 {
		t.Errorf("implement p95/count: got (%v, %d), want (30, 3)", implement.P95Seconds, implement.Count)
	}
	if review.WorkflowID != "wf-b" || review.Count != 1 || review.P95Seconds != 5 {
		t.Errorf("review row wrong: %+v", review)
	}
}
