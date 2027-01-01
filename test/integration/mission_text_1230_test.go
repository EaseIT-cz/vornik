//go:build integration

package integration_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/internal/registry"
)

// TestMissionTextPostgres1230: Postgres refuses text that is not UTF-8 or
// holds a NUL, SQLite stores both. A file cut inside a character failed the
// turn, and a NUL in a question made its end fail for ever (review of GitHub
// #1230, 2026-12-23).
func TestMissionTextPostgres1230(t *testing.T) {
	db := connectDB(t)
	repo := postgres.NewMissionRepository(db)
	ctx := context.Background()
	project := persistence.GenerateID("p1230")
	broken := "cut \xc3 and\x00 more"
	turns := 0
	svc := missions.New(missions.Deps{
		Missions: repo, Tasks: postgres.NewTaskRepository(db),
		Executions: postgres.NewExecutionRepository(db), Artifacts: postgres.NewArtifactRepository(db),
		Project: func(id string) *registry.Project { return &registry.Project{ID: id} },
		Turn: func(ctx context.Context, req dispatcher.Request) dispatcher.Result {
			if req.Project == project { // the shared database may hold other missions
				turns++
			}
			ask := chat.ToolCall{ID: "c\x00", Type: "function", Function: chat.FunctionCall{Name: "mission_ask", Arguments: `{"question":"which\u0000 one?"}`}}
			for _, m := range []chat.Message{
				{Role: "assistant", Content: broken, ToolCalls: []chat.ToolCall{{ID: "r\xff", Type: "function", Function: chat.FunctionCall{Name: "read\x00", Arguments: broken}}, ask}},
				{Role: "tool", Content: broken, ToolCallID: "r\xff"},
			} {
				if _, err := req.Unattended.Store(ctx, m); err != nil {
					return dispatcher.Result{Err: err}
				}
			}
			answer := req.Unattended.RunTool(ctx, ask)
			_, err := req.Unattended.Store(ctx, chat.Message{Role: "tool", Content: answer, ToolCallID: ask.ID})
			return dispatcher.Result{Err: err}
		},
		Scrub:      func(s string) string { return s },
		CostCap:    func(context.Context, *registry.Project, time.Time) (string, error) { return "", nil },
		ModelKnown: func(string) bool { return true },
		Window:     func(string) int { return 100_000 },
		Notify:     func(context.Context, string, string, string) error { return errors.New("no channel") },
		Log:        zerolog.Nop(),
	})
	m, err := svc.Start(ctx, missions.StartParams{ProjectID: project, Charter: "keep " + broken})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.Stop(context.Background(), m.ID, time.Now()) })
	if err := svc.Say(ctx, m.ID, broken); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		svc.Tick(ctx)
		got, err := repo.Get(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == persistence.MissionWaitingOperator {
			if got.Notice != "which one?" {
				t.Fatalf("notice %q", got.Notice)
			}
			break
		}
		if got.FailedTurns > 0 || time.Now().After(deadline) {
			t.Fatalf("the turn did not end with its question: %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	msgs, err := repo.Messages(ctx, m.ID)
	if err != nil || turns != 1 || len(msgs) != 5 {
		t.Fatalf("%d turns, %d messages, %v", turns, len(msgs), err)
	}
	for _, msg := range msgs {
		if text := msg.Content + msg.ToolCalls + msg.ToolCallID; !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			t.Errorf("message %d: %q", msg.Seq, text)
		}
	}
}
