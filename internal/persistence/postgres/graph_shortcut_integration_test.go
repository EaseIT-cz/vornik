//go:build integration

package postgres

import (
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #1466 (found in production): two dates, prices or versions became one
// entity. Here the similarity comes from the real vector column and the real
// ranking. Same suite as the SQLite file.
func TestGraphResolverShortCut_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunGraphResolverShortCutSuite(t, repotest.GraphPipelineRepos{
		Entities: NewKnowledgeEntityRepository(db.DB),
		Edges:    NewKnowledgeEdgeRepository(db.DB),
		Mentions: NewEntityMentionRepository(db.DB),
	}, seedChunkForSuite(db))
}
