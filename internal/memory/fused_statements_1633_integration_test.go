//go:build integration

package memory_test

// GitHub #1633 (found at: production, 2026-12-29: 5 of 14 memory searches
// reached the agent's 10 s limit). Every hybrid statement read the chunks of
// all projects to join its at most 40 candidates: 494,085 rows for a project of
// 10,317. Lower because: a test cannot reach production; this one runs the same
// statements against a real pgvector database and counts the rows they read.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence"
)

type planNode1633 struct {
	Alias   string         `json:"Alias"`
	Rows    float64        `json:"Actual Rows"`
	Loops   float64        `json:"Actual Loops"`
	Removed float64        `json:"Rows Removed by Filter"`
	Plans   []planNode1633 `json:"Plans"`
}

// rowsReadAs sums the rows read through one alias anywhere in the plan.
func (n planNode1633) rowsReadAs(alias string) float64 {
	var total float64
	if n.Alias == alias {
		total = (n.Rows + n.Removed) * n.Loops
	}
	for _, p := range n.Plans {
		total += p.rowsReadAs(alias)
	}
	return total
}

func TestIntegration_AHybridSearchReadsItsCandidatesOnly_1633(t *testing.T) {
	db := openIngestRecallDB(t)
	ctx := context.Background()
	project, other := persistence.GenerateID("itest-gh1633"), persistence.GenerateID("itest-gh1633-other")
	t.Cleanup(func() { cleanupProjects(t, db, project, other) })
	seed1318(t, db, project)
	const others = 3000
	if _, err := db.Exec(`INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash)
		SELECT $1::text || '-' || g, $1::text, 'other.md', 'A note of another project.', $1::text || '-' || g
		FROM generate_series(1, $2::int) g`, other, others); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ANALYZE project_memory_chunks`); err != nil {
		t.Fatal(err)
	}

	vec := strings.ReplaceAll(fmt.Sprint(vector1318(0)), " ", ",")
	args := map[int][]any{
		5: {project, marker1318, 20, vec, marker1318},
		8: {project, marker1318, 20, vec, nil, nil, nil, marker1318},
		9: {project, marker1318, 20, vec, "{}", nil, nil, nil, marker1318},
	}
	for params, statement := range memory.NewRepository(db).HybridStatements1633(project) {
		var raw []byte
		if err := db.QueryRowContext(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+statement, args[params]...).Scan(&raw); err != nil {
			t.Fatalf("statement with %d parameters: %v", params, err)
		}
		var plan []struct{ Plan planNode1633 }
		if err := json.Unmarshal(raw, &plan); err != nil {
			t.Fatal(err)
		}
		read := plan[0].Plan.rowsReadAs("c")
		if read < 20 || read > 40 {
			t.Errorf("statement with %d parameters read %.0f chunks to join its candidates, want 20 to 40 (another project holds %d)",
				params, read, others)
		}
	}
}
