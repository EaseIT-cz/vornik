package sqlite_test

import (
	"context"
	"math"
	"sort"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// rankedEntities1466 is the SQLite repository with the vector search that
// SQLite does not have: it ranks the stored vectors as Postgres does.
type rankedEntities1466 struct {
	*sqlite.KnowledgeEntityRepository
}

func (r rankedEntities1466) SimilarByEmbedding(ctx context.Context, projectID, entityType string, vec []float32, limit int) ([]*persistence.KnowledgeEntity, error) {
	all, err := r.List(ctx, persistence.KnowledgeEntityFilter{ProjectID: projectID, Types: []string{entityType}, Limit: 1000})
	if err != nil {
		return nil, err
	}
	var hits []*persistence.KnowledgeEntity
	for _, e := range all {
		if len(e.Embedding) > 0 {
			hits = append(hits, e)
		}
	}
	sim := func(e *persistence.KnowledgeEntity) float64 {
		var dot, a, b float64
		for i, x := range e.Embedding {
			dot += float64(x) * float64(vec[i])
			a += float64(x) * float64(x)
			b += float64(vec[i]) * float64(vec[i])
		}
		return dot / math.Sqrt(a*b)
	}
	sort.Slice(hits, func(i, j int) bool { return sim(hits[i]) > sim(hits[j]) })
	return hits[:min(limit, len(hits))], nil
}

// GitHub #1466: two dates, prices or versions became one entity. Same suite as
// the Postgres lane.
func TestGraphResolverShortCut_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunGraphResolverShortCutSuite(t, repotest.GraphPipelineRepos{
		Entities: rankedEntities1466{sqlite.NewKnowledgeEntityRepository(db.DB)},
		Edges:    sqlite.NewKnowledgeEdgeRepository(db.DB),
		Mentions: sqlite.NewEntityMentionRepository(db.DB),
	}, seedChunkForSuite(db))
}
