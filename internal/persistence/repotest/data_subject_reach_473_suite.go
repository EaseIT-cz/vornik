package repotest

// GitHub #473 (GDPR design §4.24): the recipients a subject's rows reached,
// by the four paths, on both drivers.

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/datasubject"
)

// ReachStore is the surface the reach suite drives.
type ReachStore interface {
	DataSubjectStore
	ReachCalls(ctx context.Context, subjectID string) ([]datasubject.ReachCall, error)
}

// SeedRetrieval inserts a memory_retrieval_audit row whose chunk_ids holds
// chunkID (a text array on PostgreSQL, JSON text on SQLite).
type SeedRetrieval func(ctx context.Context, id, projectID, executionID, chunkID string) error

// RunDataSubjectReachSuite seeds a chat turn and a memory chunk linked to a
// subject, calls on every path and calls on none, and checks which are found.
func RunDataSubjectReachSuite(t *testing.T, s ReachStore, exec Exec, seedRetrieval SeedRetrieval) {
	t.Helper()
	ctx := context.Background()
	proj, other := uniqueID("proj"), uniqueID("proj")
	turn, chunk := uniqueID("chat"), uniqueID("chunk")
	task, unrelated, retriever := uniqueID("task"), uniqueID("task"), uniqueID("task")
	execRetrieved := uniqueID("exec")
	when := "2026-11-20 09:30:00+00"
	seed := func(q string, args ...any) {
		t.Helper()
		if err := exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	seed(`INSERT INTO chat_audit_log (id, ts, project_id, user_message, model, recipient) VALUES ($1, $2, $3, 'hi', 'claude-x', 'claude-cli:anthropic')`, turn, when, proj)
	// The chunk's task exists: PostgreSQL holds a foreign key to it.
	seed(`INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at) VALUES ($1, $2, 'COMPLETED', '{}', $3, $3)`, task, proj, when)
	seed(`INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash, created_at, task_id) VALUES ($1, $2, 'n', 'text', $1, $3, $4)`, chunk, proj, when, task)
	usage := func(id, project, taskID, execID, model, recipient string, cache bool) {
		t.Helper()
		seed(`INSERT INTO task_llm_usage (id, project_id, task_id, execution_id, role, model, recorded_at, recipient, cache_hit)
			VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), 'r', $5, $6, $7, $8)`, id, project, taskID, execID, model, when, recipient, cache)
	}
	usage(uniqueID("u"), proj, task, uniqueID("exec"), "m", "bedrock:aws/eu-central-1", false)
	usage(uniqueID("u"), proj, task, uniqueID("exec"), "old", "", false) // before #473
	usage(uniqueID("u"), proj, task, uniqueID("exec"), "m", "", true)    // a cache hit: no call
	usage(uniqueID("u"), proj, retriever, execRetrieved, "q", "http:192.168.10.2", false)
	usage(uniqueID("u"), proj, "", "", "emb", "embedding:api.openai.com", false)
	usage(uniqueID("u"), proj, unrelated, uniqueID("exec"), "m", "http:unrelated.example", false)
	usage(uniqueID("u"), other, "", "", "emb", "http:other.example", false)
	if err := seedRetrieval(ctx, uniqueID("ret"), proj, execRetrieved, chunk); err != nil {
		t.Fatalf("seed retrieval: %v", err)
	}
	subj := mustSubject(ctx, t, s, "reached")
	for _, l := range []datasubject.Link{chatLink(turn, proj, datasubject.SourceAuthenticated, datasubject.ConfidenceCertain),
		{Table: datasubject.TableProjectMemoryChunks, RowID: chunk, ProjectID: proj, Source: datasubject.SourceKGExtraction,
			Confidence: datasubject.ConfidencePossible, Exclusivity: datasubject.UnknownExclusivity}} {
		if err := s.AddLink(ctx, subj, l); err != nil {
			t.Fatalf("link: %v", err)
		}
	}
	calls, err := s.ReachCalls(ctx, subj)
	if err != nil {
		t.Fatal(err)
	}
	r := datasubject.BuildReach(calls)
	got := map[string]string{}
	for _, rb := range r.ReceivedBy {
		got[rb.Recipient] = rb.Via
		if rb.First != "2026-11-20" {
			t.Errorf("%s: first %q, want the call's date", rb.Recipient, rb.First)
		}
	}
	want := map[string]string{
		"claude-cli:anthropic":     datasubject.ViaChatTurn,
		"bedrock:aws/eu-central-1": datasubject.ViaTask,
		"http:192.168.10.2":        datasubject.ViaRetrievedChunk,
		"embedding:api.openai.com": datasubject.ViaBackground,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s reached via %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	for _, absent := range []string{"http:unrelated.example", "http:other.example"} {
		if _, ok := got[absent]; ok {
			t.Errorf("%s was reached by no linked row, but is listed", absent)
		}
	}
	if len(r.NotRecorded) != 1 || r.NotRecorded[0].Model != "old" {
		t.Errorf("not recorded %+v, want the one pre-#473 call (the cache hit is no call)", r.NotRecorded)
	}
}
