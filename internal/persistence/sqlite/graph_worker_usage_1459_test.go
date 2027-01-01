package sqlite_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/memory/graph"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// model1459 finds nothing in one chunk and is cut off in the other.
type model1459 struct{}

func (model1459) Complete(_ context.Context, msgs []chat.Message) (*chat.ChatResponse, error) {
	resp := &chat.ChatResponse{Model: "scripted"}
	content, finish := "[]", "stop"
	resp.Usage.PromptTokens, resp.Usage.CompletionTokens = 200, 100
	if strings.Contains(msgs[len(msgs)-1].Content, "too much to think about") {
		content, finish = "", "length"
		resp.Usage.CompletionTokens = 8192
	}
	resp.Choices = append(resp.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: chat.Message{Role: "assistant", Content: content}, FinishReason: finish})
	return resp, nil
}

func (m model1459) CompleteWithTools(ctx context.Context, msgs []chat.Message, _ []chat.Tool) (*chat.ChatResponse, error) {
	return m.Complete(ctx, msgs)
}

func (m model1459) CompleteWithToolsStream(ctx context.Context, msgs []chat.Message, _ []chat.Tool, _ chat.StreamCallback) (*chat.ChatResponse, error) {
	return m.Complete(ctx, msgs)
}

func (model1459) Model() string            { return "scripted" }
func (model1459) SetMetrics(*chat.Metrics) {}

// price1459 is one dollar for 1,000 tokens.
type price1459 struct{}

func (price1459) CostUSDWithCache(_ string, prompt, completion, _, _ int) float64 {
	return float64(prompt+completion) / 1000
}

// GitHub #1459, found in production: 2,056 failed graph runs on 2026-12-25 left
// no usage row. The real worker drains two chunks from a real database: the one
// that is cut off is paid three times and then quarantined, the one without an
// entity is paid once. The sum that the project's limits read holds all four.
func TestGraphWorker_1459_WhatFailedOrFoundNothingIsInTheLedger(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	const project = "proj-1459"
	seed := seedChunkForSuite(db)
	for id, text := range map[string]string{"chunk-cut-off": "too much to think about", "chunk-nothing": "an uneventful note"} {
		if err := seed(ctx, id, project, text, true, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	usage := sqlite.NewTaskLLMUsageRepository(db.DB)
	entities := sqlite.NewKnowledgeEntityRepository(db.DB)
	p := &graph.Pipeline{
		Extractor: graph.NewExtractor(model1459{}, ""),
		Resolver:  graph.NewResolver(model1459{}, "", entities, nil),
		Relations: graph.NewRelationshipExtractor(model1459{}, ""),
		Validator: graph.NewValidator(model1459{}, ""),
		Entities:  entities,
		Edges:     sqlite.NewKnowledgeEdgeRepository(db.DB),
		Mentions:  sqlite.NewEntityMentionRepository(db.DB),
	}
	p.SetSpend(llmspend.New(usage, price1459{}, persistence.TaskLLMUsageSourceKGExtraction, graph.RoleExtractor))
	w := graph.NewWorker(sqlite.NewChunkGraphExtractionRepository(db.DB), p, zerolog.Nop(),
		graph.WorkerConfig{PollInterval: 10 * time.Millisecond})
	w.Start(ctx)
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		var pending int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM project_memory_chunks WHERE needs_graph_extraction`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d chunks still wait for the worker", pending)
		}
	}
	w.Stop()

	rows := map[string]int{}
	rs, err := db.QueryContext(ctx, `SELECT step_id, count(*) FROM task_llm_usage WHERE source = 'kg_extraction' GROUP BY step_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()
	for rs.Next() {
		var id string
		var n int
		if err := rs.Scan(&id, &n); err != nil {
			t.Fatal(err)
		}
		rows[id] = n
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	if rows["chunk-cut-off"] != graph.MaxExtractionAttempts || rows["chunk-nothing"] != 1 {
		t.Errorf("usage rows = %v, want %d for the chunk that was cut off and 1 for the one without an entity",
			rows, graph.MaxExtractionAttempts)
	}
	spent, err := usage.SumCostByProject(ctx, project, time.Time{}, time.Time{})
	if want := 3*8.392 + 0.3; err != nil || spent < want-0.001 || spent > want+0.001 {
		t.Errorf("the project spent $%.3f (err %v), want $%.3f", spent, err, want)
	}
}
