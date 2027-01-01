package graph

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1459: a graph run was billed only at its successful end, so a run
// that failed or found nothing cost money that no usage row showed.

const (
	twoEntities1459 = `[
	  {"type":"PERSON","name":"Vadim","char_start":0,"char_end":5,"surface":"Vadim"},
	  {"type":"TECHNOLOGY","name":"PostgreSQL 16","char_start":12,"char_end":25,"surface":"PostgreSQL 16"}]`
	oneEntity1459 = `[{"type":"PERSON","name":"Vadim","char_start":0,"char_end":5,"surface":"Vadim"}]`
	bothNew1459   = `[{"candidate_id":"cand-0","decision":"new"},{"candidate_id":"cand-1","decision":"new"}]`
	oneEdge1459   = `[{"from":"kent-new-person-1","to":"kent-new-technology-2","predicate":"DEPENDS_ON","evidence":"Vadim chose PostgreSQL 16"}]`
	valid1459     = `[{"id":"prop-0","score":0.9,"reason":"explicit"}]`
)

var chunk1459 = ChunkInput{ID: "chunk-1459", ProjectID: "proj-1459", Content: "Vadim chose PostgreSQL 16."}

// pipeline1459 is a pipeline whose stages answer as scripted.
func pipeline1459(t *testing.T, rec llmspend.UsageRepo, extract, resolve, relate, validate chat.Provider) *Pipeline {
	t.Helper()
	p, entities, _, _ := newPipeline(t, "", "", "", "")
	p.Extractor = NewExtractor(extract, "extract-fake")
	p.Resolver = NewResolver(resolve, "resolve-fake", entities, fakeEmbedder)
	p.Relations = NewRelationshipExtractor(relate, "rel-fake")
	p.Validator = NewValidator(validate, "val-fake")
	p.SetSpend(llmspend.New(rec, &fakePricing{perTok: 0.001}, persistence.TaskLLMUsageSourceKGExtraction, RoleExtractor))
	return p
}

func says1459(replies ...reply) *fakeProvider { return &fakeProvider{replies: replies} }

func TestRunChunk_1459_EveryBilledCallLeavesARow(t *testing.T) {
	ok := func(s string) *fakeProvider { return says1459(reply{content: s}) }
	cutOff := func() *fakeProvider { return says1459(reply{finishReason: "length"}) }
	cases := []struct {
		name                               string
		extract, resolve, relate, validate *fakeProvider
		wantErr                            bool
		roles                              []string
	}{
		{"the extractor is cut off", cutOff(), ok(""), ok(""), ok(""), true, []string{RoleExtractor}},
		{"the resolver is cut off", ok(twoEntities1459), cutOff(), ok(""), ok(""), true, []string{RoleExtractor, RoleResolver}},
		{"the relationship stage is cut off", ok(twoEntities1459), ok(bothNew1459), cutOff(), ok(""), true,
			[]string{RoleExtractor, RoleResolver, RoleRelationship}},
		{"the validator is cut off", ok(twoEntities1459), ok(bothNew1459), ok(oneEdge1459), cutOff(), true,
			[]string{RoleExtractor, RoleResolver, RoleRelationship, RoleValidator}},
		{"the extractor's answer cannot be read", ok("not json"), ok(""), ok(""), ok(""), true, []string{RoleExtractor}},
		{"no entity", ok(`[]`), ok(""), ok(""), ok(""), false, []string{RoleExtractor}},
		{"one entity, nothing to relate", ok(oneEntity1459), ok(`[{"candidate_id":"cand-0","decision":"new"}]`), ok(""), ok(""), false,
			[]string{RoleExtractor, RoleResolver}},
		{"no relationship", ok(twoEntities1459), ok(bothNew1459), ok(`[]`), ok(""), false,
			[]string{RoleExtractor, RoleResolver, RoleRelationship}},
		{"a whole run, each stage once", ok(twoEntities1459), ok(bothNew1459), ok(oneEdge1459), ok(valid1459), false,
			[]string{RoleExtractor, RoleResolver, RoleRelationship, RoleValidator}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &fakeUsageRecorder{}
			p := pipeline1459(t, rec, c.extract, c.resolve, c.relate, c.validate)
			if _, err := p.RunChunk(context.Background(), chunk1459); (err != nil) != c.wantErr {
				t.Fatalf("RunChunk: err = %v, want an error: %v", err, c.wantErr)
			}
			if len(rec.rows) != len(c.roles) {
				t.Fatalf("usage rows = %d (%+v), want one for each of %v", len(rec.rows), rec.rows, c.roles)
			}
			for i, row := range rec.rows {
				if row.Role != c.roles[i] || row.PromptTokens != 100 || row.CompletionTokens != 50 || row.CostUSD <= 0 {
					t.Errorf("row %d = %s %d/%d $%v, want %s 100/50 and a cost",
						i, row.Role, row.PromptTokens, row.CompletionTokens, row.CostUSD, c.roles[i])
				}
				if row.ProjectID != chunk1459.ProjectID || row.StepID != chunk1459.ID {
					t.Errorf("row %d is for %s/%s", i, row.ProjectID, row.StepID)
				}
			}
		})
	}
}

// Each run of a chunk is paid again. A call the provider refused is not paid.
func TestRunChunk_1459_RetriesAreRecordedOncePerBilledCall(t *testing.T) {
	rec := &fakeUsageRecorder{}
	extract := says1459(
		reply{err: errors.New("connection refused")}, reply{finishReason: "length"}, // run 1: refused, then cut off
		reply{finishReason: "length"}, // run 2
	)
	p := pipeline1459(t, rec, extract, says1459(), says1459(), says1459())
	for range 2 {
		if _, err := p.RunChunk(context.Background(), chunk1459); !errors.Is(err, ErrTruncatedCompletion) {
			t.Fatalf("RunChunk: %v, want the cut-off answer", err)
		}
	}
	if calls := extract.calls.Load(); calls != 3 || len(rec.rows) != 2 {
		t.Errorf("%d calls left %d rows, want 3 calls and 2 rows", calls, len(rec.rows))
	}
}

// An answer without usage is not guessed.
func TestRunChunk_1459_AnAnswerWithoutUsageIsNotRecorded(t *testing.T) {
	rec := &fakeUsageRecorder{}
	p := pipeline1459(t, rec, says1459(), says1459(), says1459(), says1459()) // no reply scripted: an empty answer
	if _, err := p.RunChunk(context.Background(), chunk1459); err == nil {
		t.Fatal("an answer without choices was accepted")
	}
	if len(rec.rows) != 0 {
		t.Errorf("recorded %+v for an answer that carried no usage", rec.rows)
	}
}

// ctxRecorder refuses a finished context, as a database driver does.
type ctxRecorder struct{ fakeUsageRecorder }

func (r *ctxRecorder) Record(ctx context.Context, u *persistence.TaskLLMUsage) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.fakeUsageRecorder.Record(ctx, u)
}

// The worker gives each chunk a time limit. What was paid before the limit is
// recorded after it.
func TestRunChunk_1459_ARunOutOfTimeIsRecorded(t *testing.T) {
	rec := &ctxRecorder{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	resolve := &cancelProvider1459{cancel: cancel}
	p := pipeline1459(t, rec, says1459(reply{content: twoEntities1459}), resolve, says1459(), says1459())
	if _, err := p.RunChunk(ctx, chunk1459); err == nil {
		t.Fatal("the run ended well although its context was finished")
	}
	if len(rec.rows) != 1 || rec.rows[0].Role != RoleExtractor {
		t.Errorf("rows = %+v, want the extractor's call", rec.rows)
	}
}

// cancelProvider1459 ends the run's context during its call.
type cancelProvider1459 struct {
	fakeProvider
	cancel context.CancelFunc
}

func (p *cancelProvider1459) Complete(ctx context.Context, _ []chat.Message) (*chat.ChatResponse, error) {
	p.cancel()
	return nil, ctx.Err()
}
