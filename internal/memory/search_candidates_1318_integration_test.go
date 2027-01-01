//go:build integration

package memory_test

// GitHub #1318 (found at: review of the search code, 2026-12-24; the level a
// user observes it: a recall over a real pgvector database). A project of 120
// matching notes, a real hybrid search and the real LLMReranker with a scripted
// model.
//
//   - Each widened round of the sufficiency loop, and of the routing widen of a
//     recall with sufficient: true, paid for a rerank of the same 20 candidates.
//   - A limit of 50 returned at most 40.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/memoryfirewall"
	"vornik.io/vornik/internal/persistence"
)

const marker1318 = "plumbago"

// scorer1318 scores a candidate 0.9 when its note number is in relevant, else
// 0.1, and records the notes of every call.
type scorer1318 struct {
	chat.Provider // nil: only Complete is used
	relevant      map[string]bool
	calls         [][]string
}

var note1318 = regexp.MustCompile(`note-(\d+)\.md`)

func (p *scorer1318) Complete(_ context.Context, msgs []chat.Message) (*chat.ChatResponse, error) {
	scores := map[string]float64{}
	var notes []string
	for i, m := range note1318.FindAllStringSubmatch(msgs[1].Content, -1) {
		notes = append(notes, m[1])
		scores[fmt.Sprint(i)] = 0.1
		if p.relevant[m[1]] {
			scores[fmt.Sprint(i)] = 0.9
		}
	}
	p.calls = append(p.calls, notes)
	body, err := json.Marshal(map[string]any{"scores": scores})
	if err != nil {
		return nil, err
	}
	var resp chat.ChatResponse
	err = json.Unmarshal(fmt.Appendf(nil, `{"choices":[{"message":{"content":%q}}]}`, body), &resp)
	return &resp, err
}

// vector1318 is a unit vector at angle a from the query's.
func vector1318(a float64) []float32 {
	v := make([]float32, 1024)
	v[0], v[1] = float32(math.Cos(a)), float32(math.Sin(a))
	return v
}

func setup1318(t *testing.T, perArm int, model *scorer1318) (*memory.Searcher, string) {
	t.Helper()
	db := openIngestRecallDB(t)
	project := persistence.GenerateID("itest-gh1318")
	t.Cleanup(func() { cleanupProjects(t, db, project) })
	seed1318(t, db, project)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"index": 0, "embedding": vector1318(0)}}})
	}))
	t.Cleanup(srv.Close)
	cfg := memory.DefaultConfig()
	cfg.Enabled, cfg.EmbeddingEndpoint, cfg.EmbeddingModel, cfg.EmbeddingDimension = true, srv.URL+"/v1", "test", 1024
	cfg.SearchCandidatesPerArm = perArm
	mgr, err := memory.New(cfg, db, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	s := mgr.Searcher
	s.SetSufficiency(memory.SufficiencyConfig{Enabled: true, MinHighRel: 3, ScoreFloor: 0.6, MaxRounds: 3})
	if model != nil {
		s.SetReranker(memory.NewConfiguredReranker(true, model, "", 0, 0, 0, zerolog.Nop()))
	}
	return s, project
}

// seed1318 stores 120 notes; both arms rank note 0 first and note 119 last.
func seed1318(t *testing.T, db *sql.DB, project string) {
	t.Helper()
	for i := range 120 {
		vec := strings.ReplaceAll(fmt.Sprint(vector1318(float64(i)*0.01)), " ", ",")
		if _, err := db.Exec(`INSERT INTO project_memory_chunks
			(id, project_id, source_name, content, content_hash, embedding)
			VALUES ($1, $2, $3, $4, $1, $5::vector)`,
			fmt.Sprintf("%s-%03d", project, i), project, fmt.Sprintf("note-%d.md", i),
			"The "+marker1318+" relay, one of many.", vec); err != nil {
			t.Fatal(err)
		}
	}
}

var operational = memoryfirewall.RequestContext{Purpose: memoryfirewall.PurposeOperational}

// At the default every round holds the same candidates, so one rerank is
// enough. Before the fix the model was called three times.
func TestIntegration_ARoundWithNothingNewCostsNoRerank_1318(t *testing.T) {
	ctx := context.Background()
	db := openIngestRecallDB(t)
	model := &scorer1318{}
	s, project := setup1318(t, 0, model)
	res, err := s.RecallSufficient(ctx, project, marker1318, memory.SearchOptions{Limit: 10}, operational)
	if err != nil || len(res) != 10 {
		t.Fatalf("got %d results, %v", len(res), err)
	}
	if len(model.calls) != 1 {
		t.Errorf("sufficiency loop: %d reranks, want 1: %v", len(model.calls), model.calls)
	}

	// The routing widen (a companion recall with sufficient: true): old,
	// unverified notes of low confidence give a low verdict, so it widens.
	if _, err := db.Exec(`UPDATE project_memory_chunks SET confidence = 0.05, validation_status = 'unverified',
		created_at = NOW() - INTERVAL '5 years' WHERE project_id = $1`, project); err != nil {
		t.Fatal(err)
	}
	model.calls = nil
	_, verdict, err := s.RecallWithRouting(ctx, project, marker1318,
		memory.SearchOptions{Limit: 10, RepoScope: "github.com/example/a", Rerank: true, Routing: true}, operational)
	if err != nil {
		t.Fatal(err)
	}
	if verdict == nil || verdict.WidenRounds == 0 {
		t.Fatalf("the widen did not run (%+v); the test shows nothing", verdict)
	}
	if len(model.calls) != 1 {
		t.Errorf("routing widen: %d reranks, want 1: %v", len(model.calls), model.calls)
	}
}

// With the arms raised, a widened round reranks candidates the first did not
// hold, and finds the relevant ones.
func TestIntegration_RaisedArmsGiveARoundNewCandidates_1318(t *testing.T) {
	relevant := map[string]bool{"30": true, "31": true, "32": true}
	for perArm, wantFound := range map[int]bool{0: false, 50: true} {
		model := &scorer1318{relevant: relevant}
		s, project := setup1318(t, perArm, model)
		res, err := s.RecallSufficient(context.Background(), project, marker1318, memory.SearchOptions{Limit: 10}, operational)
		if err != nil || len(res) == 0 {
			t.Fatalf("got %d results, %v", len(res), err)
		}
		if found := res[0].Score == 0.9; found != wantFound {
			t.Errorf("per arm %d: relevant notes found = %v, want %v; reranked %v", perArm, found, wantFound, model.calls)
		}
		if wantFound && (len(model.calls) != 2 || len(model.calls[0]) != 20 || len(model.calls[1]) != 40) {
			t.Errorf("want a round of 20 and one of 40, got %v", model.calls)
		}
	}
}

// The default pool is unchanged; 50 per arm lets a limit of 50 return 50.
func TestIntegration_LimitFiftyReturnsFifty_1318(t *testing.T) {
	first := map[int]string{}
	for perArm, want := range map[int]int{0: 20, 20: 20, 50: 50, 200: 50} {
		s, project := setup1318(t, perArm, nil)
		for name, o := range map[string]memory.SearchOptions{
			"unscoped": {Limit: 50}, "scoped": {Limit: 50, RepoScope: "github.com/example/a"},
		} {
			obs := &memory.RetrievalObservation{}
			res, err := s.SearchWithOptions(memory.WithRetrievalObservation(context.Background(), obs), project, marker1318, o)
			if err != nil {
				t.Fatal(err)
			}
			if len(res) != want || !obs.Fused {
				t.Errorf("per arm %d, %s: %d results (fused %v), want %d", perArm, name, len(res), obs.Fused, want)
			}
			if len(res) > 0 {
				first[perArm] = strings.TrimPrefix(res[0].ChunkID, project)
			}
		}
	}
	if first[0] != "-000" || first[50] != first[0] {
		t.Errorf("the best note must stay first: %v", first)
	}
}

// Without embeddings the score is on the keyword scale; the hint before a
// delegation then keeps its old threshold.
func TestIntegration_AKeywordSearchIsNotFused_1318(t *testing.T) {
	db := openIngestRecallDB(t)
	f := seedScopedChunks(t, db, marker1318, nil)
	_, s := newIngestRecallStack(db)
	obs := &memory.RetrievalObservation{Fused: true}
	res, err := s.SearchWithOptions(memory.WithRetrievalObservation(context.Background(), obs), f.project, marker1318, memory.SearchOptions{Limit: 10})
	if err != nil || len(res) == 0 {
		t.Fatalf("got %d results, %v", len(res), err)
	}
	if obs.Fused || res[0].Score < 0.7 {
		t.Errorf("fused %v, score %v; want a keyword score of 0.7 or more", obs.Fused, res[0].Score)
	}
}
