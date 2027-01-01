package repotest

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/memory/graph"
	"vornik.io/vornik/internal/memory/ned"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1466 (knowledge-graph LLD §4.2a), measured in production on
// 2026-12-26: 1,552 calendar dates were stored as another name of another date.
// The resolver took the nearest entity for the same thing at 3 edits, and its
// similarity limit was never compared.
//
// The suite runs the real resolver, pipeline and remember check over the
// driver's real repositories. The embedder is a stand-in: the name under test
// always gets vector1466(1, 0), and a stored entity gets a vector with a chosen
// similarity to it.

// vector1466 has the similarity sim to vector1466(1, 0), whatever the axis.
func vector1466(sim float64, axis int) []float32 {
	v := make([]float32, 1024) // the width of the Postgres column
	v[0] = float32(sim)
	v[axis+1] = float32(math.Sqrt(1 - sim*sim))
	return v
}

func embed1466(_ context.Context, _ string, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = vector1466(1, 0)
	}
	return out, nil
}

type stored1466 struct {
	name string
	sim  float64 // 0: stored without a vector
}

func seed1466(t *testing.T, entities persistence.KnowledgeEntityRepository, project, typ string, stored []stored1466) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for i, s := range stored {
		e := &persistence.KnowledgeEntity{ProjectID: project, Type: typ, CanonicalName: s.name}
		if s.sim > 0 {
			e.Embedding = vector1466(s.sim, i)
		}
		if err := entities.Insert(context.Background(), e); err != nil {
			t.Fatalf("seed %q: %v", s.name, err)
		}
		ids[s.name] = e.ID
	}
	return ids
}

// RunGraphResolverShortCutSuite pins GitHub #1466 on one driver.
// repos.Entities must answer SimilarByEmbedding.
func RunGraphResolverShortCutSuite(t *testing.T, repos GraphPipelineRepos, seed SeedChunk) {
	t.Helper()
	t.Run("what matches without the model", func(t *testing.T) { runShortCutCases(t, repos) })
	t.Run("two dates are two entities", func(t *testing.T) { runTwoDatesCase(t, repos, seed) })
	t.Run("remember does not take a near name for a known person", func(t *testing.T) { runRememberCase(t, repos) })
}

func runShortCutCases(t *testing.T, repos GraphPipelineRepos) {
	const model = "" // the model decides
	cases := []struct {
		name, typ, candidate string
		stored               []stored1466
		noVectors            bool
		want                 string
	}{
		{name: "the next day", typ: persistence.EntityTypeDate, candidate: "2026-01-03", stored: []stored1466{{"2026-01-02", 0.99}}, want: model},
		{name: "another month in words", typ: persistence.EntityTypeDate, candidate: "July 2026", stored: []stored1466{{"June 2026", 0.99}}, want: model},
		{name: "another price", typ: persistence.EntityTypePrice, candidate: "1350 EUR", stored: []stored1466{{"1250 EUR", 0.99}}, want: model},
		{name: "another currency", typ: persistence.EntityTypePrice, candidate: "1250 USD", stored: []stored1466{{"1250 EUR", 0.99}}, want: model},
		{name: "another version", typ: persistence.EntityTypeTechnology, candidate: "PostgreSQL 16", stored: []stored1466{{"PostgreSQL 15", 0.99}}, want: model},
		{name: "a version and none", typ: persistence.EntityTypeTechnology, candidate: "PostgreSQL 9", stored: []stored1466{{"PostgreSQL", 0.99}}, want: model},
		{name: "another short name", typ: persistence.EntityTypeTechnology, candidate: "GCP", stored: []stored1466{{"AWS", 0.99}}, want: model},
		{name: "six letters are short", typ: persistence.EntityTypeVendor, candidate: "OpenAPI", stored: []stored1466{{"OpenAI", 0.99}}, want: model},
		{name: "six letters with accents are short", typ: persistence.EntityTypeLocation, candidate: "Děčínek", stored: []stored1466{{"Děčíně", 0.99}}, want: model},
		{name: "similarity under the limit", typ: persistence.EntityTypeTechnology, candidate: "Kubernetes", stored: []stored1466{{"Kubernetis", 0.94}}, want: model},
		{name: "four edits", typ: persistence.EntityTypeTechnology, candidate: "Kubernetes", stored: []stored1466{{"Kubernetes API", 0.99}}, want: model},
		{name: "another spelling", typ: persistence.EntityTypeTechnology, candidate: "Kubernetes", stored: []stored1466{{"Kubernetis", 0.96}}, want: "Kubernetis"},
		{name: "a short name in other case, whatever the similarity", typ: persistence.EntityTypeTechnology, candidate: "aws", stored: []stored1466{{"AWS", 0.5}}, want: "AWS"},
		{name: "an equal name at rank 2", typ: persistence.EntityTypeTechnology, candidate: "PostgreSQL 16", stored: []stored1466{{"PostgreSQL 15", 0.99}, {"postgresql 16", 0.97}}, want: "postgresql 16"},
		{name: "an equal name before a near one", typ: persistence.EntityTypeTechnology, candidate: "Kubernetes", stored: []stored1466{{"Kubernetis", 0.99}, {"kubernetes", 0.97}}, want: "kubernetes"},
		{name: "no vectors, an equal name", typ: persistence.EntityTypeTechnology, candidate: "kubernetes", stored: []stored1466{{"Kubernetes", 0}}, noVectors: true, want: "Kubernetes"},
		{name: "no vectors, a near name", typ: persistence.EntityTypeTechnology, candidate: "Kubernete", stored: []stored1466{{"Kubernetes", 0}}, noVectors: true, want: model},
		{name: "a stored name without a vector", typ: persistence.EntityTypeTechnology, candidate: "Kubernete", stored: []stored1466{{"Kubernetes", 0}}, want: model},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			project := uniqueID("proj")
			ids := seed1466(t, repos.Entities, project, tc.typ, tc.stored)
			embed := graph.EmbedFn(embed1466)
			if tc.noVectors {
				embed = nil
			}
			prompt := ""
			llm := &scriptedChat{reply: func(msgs []chat.Message) string {
				prompt = msgs[len(msgs)-1].Content
				return `[{"candidate_id":"cand-0","decision":"new"}]`
			}}
			res, m, err := graph.NewResolver(llm, "", repos.Entities, embed).
				Resolve(context.Background(), project, []graph.Candidate{{Type: tc.typ, Name: tc.candidate}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == model {
				if res[0].Decision != "new" || m.ShortCircuited != 0 || m.LLMResolved != 1 {
					t.Fatalf("%q was decided without the model: %+v", tc.candidate, res[0])
				}
				if !strings.Contains(prompt, tc.stored[0].name) {
					t.Errorf("the model was not shown %q", tc.stored[0].name)
				}
				return
			}
			if res[0].MatchID != ids[tc.want] || !res[0].ShortCircuit || prompt != "" {
				t.Fatalf("%q: got %+v (model asked: %v), want a match with %q without the model",
					tc.candidate, res[0], prompt != "", tc.want)
			}
		})
	}
}

// What the customer sees: the second date has its own entry.
func runTwoDatesCase(t *testing.T, repos GraphPipelineRepos, seed SeedChunk) {
	ctx := context.Background()
	project, chunkID := uniqueID("proj"), uniqueID("chunk")
	first := seed1466(t, repos.Entities, project, persistence.EntityTypeDate, []stored1466{{"2026-01-02", 0.99}})["2026-01-02"]
	content := "The delivery moved to 2026-01-03."
	if err := seed(ctx, chunkID, project, content, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	p := &graph.Pipeline{
		Extractor: graph.NewExtractor(fixedReply(`[{"type":"DATE","name":"2026-01-03"}]`), ""),
		Resolver:  graph.NewResolver(fixedReply(`[{"candidate_id":"cand-0","decision":"new"}]`), "", repos.Entities, embed1466),
		Relations: graph.NewRelationshipExtractor(fixedReply(`[]`), ""),
		Validator: graph.NewValidator(fixedReply(`[]`), ""),
		Entities:  repos.Entities, Edges: repos.Edges, Mentions: repos.Mentions,
		Embedder: embed1466,
	}
	if _, err := p.RunChunk(ctx, graph.ChunkInput{ID: chunkID, ProjectID: project, Content: content}); err != nil {
		t.Fatal(err)
	}
	linked := assertLinksReal(ctx, t, repos, project, chunkID)
	if len(linked) != 1 || linked[first] != nil {
		t.Fatalf("the chunk is linked to %v, want one entity that is not 2026-01-02", linked)
	}
	for _, e := range linked {
		if e.CanonicalName != "2026-01-03" {
			t.Errorf("the chunk is linked to %q, want 2026-01-03", e.CanonicalName)
		}
	}
}

// The shared-scope check of remember uses the same resolver: a person it cannot
// identify blocks the note. "Eva" is not the known "Iva".
func runRememberCase(t *testing.T, repos GraphPipelineRepos) {
	project := uniqueID("proj")
	known := seed1466(t, repos.Entities, project, persistence.EntityTypePerson, []stored1466{{"Iva", 0.99}})["Iva"]
	for _, tc := range []struct {
		person string
		want   ned.Verdict
	}{{"Eva", ned.VerdictBlock}, {"IVA", ned.VerdictProceed}} {
		gate := &ned.Gate{
			Extractor: graph.NewExtractor(fixedReply(`[{"type":"PERSON","name":"`+tc.person+`"}]`), ""),
			Resolver:  graph.NewResolver(fixedReply(`[{"candidate_id":"cand-0","decision":"new"}]`), "", repos.Entities, embed1466),
		}
		d := gate.Screen(context.Background(), project, tc.person+" likes tea.")
		if d.Verdict != tc.want {
			t.Errorf("%s: verdict %v (matched %v, err %v), want %v; the known person is Iva (%s)",
				tc.person, d.Verdict, d.MatchedEntityIDs, d.Err, tc.want, known)
		}
	}
}
