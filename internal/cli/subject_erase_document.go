package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/erasure"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
)

// documentRows is the database side of the erasure of an extracted document
// (GitHub #1435). PostgreSQL, as `subject erase` is.
type documentRows struct {
	db   *sql.DB
	repo *postgres.DataSubjectRepository
}

func (r documentRows) ExtractedDocumentRecord(ctx context.Context, id string) (erasure.DocumentRecord, error) {
	rec := erasure.DocumentRecord{ID: id}
	err := r.db.QueryRowContext(ctx, `
		SELECT d.project_id, d.source_artifact_id, d.storage_path,
		       EXISTS (SELECT 1 FROM artifacts a WHERE a.id = d.source_artifact_id),
		       EXISTS (SELECT 1 FROM extracted_documents o WHERE o.storage_path = d.storage_path AND o.id <> d.id)
		  FROM extracted_documents d WHERE d.id = $1`, id).
		Scan(&rec.ProjectID, &rec.SourceArtifactID, &rec.StoragePath, &rec.SourceExists, &rec.FolderShared)
	if errors.Is(err, sql.ErrNoRows) {
		return rec, persistence.ErrNotFound
	}
	return rec, err
}

func (r documentRows) ChunkIDsOfDocument(ctx context.Context, id string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM project_memory_chunks WHERE derived_from_extracted_document_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r documentRows) EraseChunk(ctx context.Context, id string) (erasure.DerivedCounts, error) {
	c, err := r.repo.DeleteRowDerived(ctx, datasubject.TableProjectMemoryChunks, id)
	return erasure.DerivedCounts{Entities: c.GraphEntitiesDeleted, Edges: c.GraphEdgesDeleted, Quarantined: c.QuarantinedCopiesDeleted}, err
}

func (r documentRows) DeleteDocumentRow(ctx context.Context, id string) error {
	return r.repo.DeleteExtractedDocument(ctx, id)
}

// cascadePreview is what the uploads and extracted documents of a plan take
// along. Graph data is not in it: which entities go is decided in the run.
type cascadePreview struct {
	Artifacts, Documents, Chunks int
	Notes                        []string
}

func previewCascades(ctx context.Context, svc *erasure.Service, plan *datasubject.ErasurePlan) cascadePreview {
	var p cascadePreview
	inArtifact := map[string]bool{} // documents that go with an upload of this plan
	artifact := map[string]bool{}
	for _, a := range plan.Actions {
		if a.Table != datasubject.TableArtifacts || a.Disposition != datasubject.DispositionDelete {
			continue
		}
		c, err := svc.Plan(ctx, a.RowID)
		if err != nil {
			p.Notes = append(p.Notes, fmt.Sprintf("artifact %s: %v", a.RowID, err))
			continue
		}
		p.Artifacts++
		p.Chunks += c.TotalChunks()
		artifact[a.RowID] = true
		for _, d := range c.Documents {
			inArtifact[d.ID] = true
		}
	}
	for _, a := range plan.Actions {
		if a.Table != datasubject.TableExtractedDocuments || a.Disposition != datasubject.DispositionDelete {
			continue
		}
		c, err := svc.PlanDocument(ctx, a.RowID)
		if err != nil {
			p.Notes = append(p.Notes, fmt.Sprintf("document %s: %v", a.RowID, err))
			continue
		}
		p.Documents++
		if inArtifact[a.RowID] {
			continue
		}
		p.Chunks += c.ChunksDeleted
		if c.SourceKept != "" && !artifact[c.SourceKept] {
			p.Notes = append(p.Notes, fmt.Sprintf("document %s: the file it was taken from (artifact %s) is not linked to this subject and STAYS", a.RowID, c.SourceKept))
		}
	}
	return p
}

func printCascadePreview(p cascadePreview) {
	if p.Artifacts+p.Documents+len(p.Notes) == 0 {
		return
	}
	fmt.Printf("\nWith their files and folders: %d artifact(s), %d extracted document(s), and %d memory chunk(s) made from them.\n", p.Artifacts, p.Documents, p.Chunks)
	for _, n := range p.Notes {
		fmt.Printf("  %s\n", n)
	}
}
