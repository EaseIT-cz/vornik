package erasure

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"vornik.io/vornik/internal/persistence"
)

// Erasure of one extracted document (GitHub #1435, GDPR design §4.32): the text
// taken from an upload, whose source file may be long gone or belong to somebody
// else. An artifact's own cascade is EraseIncludingArtifact.

// DocumentRecord is an extracted document as its erasure needs it.
type DocumentRecord struct {
	ID, ProjectID, SourceArtifactID, StoragePath string
	// SourceExists: the artifact the text was taken from is still there.
	SourceExists bool
	// FolderShared: another extracted document names the same folder.
	FolderShared bool
}

// DocumentRows is the database side of the erasure of an extracted document.
type DocumentRows interface {
	// ExtractedDocumentRecord returns persistence.ErrNotFound without a row.
	ExtractedDocumentRecord(ctx context.Context, id string) (DocumentRecord, error)
	ChunkIDsOfDocument(ctx context.Context, id string) ([]string, error)
	// EraseChunk removes a memory chunk with its search vectors, its graph data
	// and its quarantined copies, in one transaction.
	EraseChunk(ctx context.Context, chunkID string) (DerivedCounts, error)
	// DeleteDocumentRow removes the row and every link to it.
	DeleteDocumentRow(ctx context.Context, id string) error
}

// DocumentResult is what the erasure of an extracted document did, or, from
// PlanDocument, will do.
type DocumentResult struct {
	ChunksDeleted int
	Derived       DerivedCounts
	// SourceKept is the id of the source artifact when it still exists.
	SourceKept string
}

// PlanDocument says what EraseDocument will remove, and refuses what it will
// refuse. A document that is gone gives an empty result.
func (s *Service) PlanDocument(ctx context.Context, id string) (DocumentResult, error) {
	rec, _, err := s.documentFolder(ctx, id)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			return DocumentResult{}, nil
		}
		return DocumentResult{}, err
	}
	chunks, err := s.Documents.ChunkIDsOfDocument(ctx, id)
	if err != nil {
		return DocumentResult{}, fmt.Errorf("erasure: list the chunks of document %s: %w", id, err)
	}
	return DocumentResult{ChunksDeleted: len(chunks), SourceKept: sourceKept(rec)}, nil
}

// EraseDocument removes the folder, the memory chunks with what was derived from
// them, the quarantined copies, and the row last. Each step can be repeated: a
// failure keeps the row, and the next run finishes. The source file is another
// record and stays.
func (s *Service) EraseDocument(ctx context.Context, id string) (DocumentResult, error) {
	var res DocumentResult
	if s == nil || s.Derived == nil || strings.TrimSpace(s.RequestID) == "" {
		return res, fmt.Errorf("erasure: the erasure of a document needs the derived-data store and the request that authorises it")
	}
	rec, folder, err := s.documentFolder(ctx, id)
	if errors.Is(err, persistence.ErrNotFound) {
		return res, nil // gone with its artifact, or in an earlier run
	}
	if err != nil {
		return res, err
	}
	remove := s.removeAll
	if remove == nil {
		remove = os.RemoveAll
	}
	if err := remove(folder); err != nil {
		return res, fmt.Errorf("erasure: remove the folder of document %s: %w; its records stay, run again to finish", id, err)
	}
	if err := s.eraseDocumentChunks(ctx, id, &res); err != nil {
		return res, err
	}
	n, err := s.Derived.DeleteQuarantinedForArtifact(ctx, s.RequestID, rec.SourceArtifactID)
	if err != nil {
		return res, fmt.Errorf("erasure: delete the quarantined copies of document %s: %w; run again to finish", id, err)
	}
	res.Derived.Quarantined += n
	if err := s.Documents.DeleteDocumentRow(ctx, id); err != nil {
		return res, fmt.Errorf("erasure: delete the row of document %s: %w; run again to finish", id, err)
	}
	res.SourceKept = sourceKept(rec)
	return res, nil
}

// eraseDocumentChunks reads the list again until it is empty: an ingest that
// runs at the same time can add chunks.
func (s *Service) eraseDocumentChunks(ctx context.Context, id string, res *DocumentResult) error {
	const rounds = 3
	for range rounds {
		chunks, err := s.Documents.ChunkIDsOfDocument(ctx, id)
		if err != nil {
			return fmt.Errorf("erasure: list the chunks of document %s: %w; run again to finish", id, err)
		}
		if len(chunks) == 0 {
			return nil
		}
		for _, c := range chunks {
			d, err := s.Documents.EraseChunk(ctx, c)
			if err != nil {
				return fmt.Errorf("erasure: delete chunk %s of document %s: %w; run again to finish", c, id, err)
			}
			res.ChunksDeleted++
			res.Derived.Entities += d.Entities
			res.Derived.Edges += d.Edges
			res.Derived.Quarantined += d.Quarantined
		}
	}
	return fmt.Errorf("erasure: document %s is still being read into memory; its row stays, run again when that has ended", id)
}

func sourceKept(rec DocumentRecord) string {
	if rec.SourceExists {
		return rec.SourceArtifactID
	}
	return ""
}

// documentFolder reads the document and confines its folder. Only
// <root>/<its project>/extracted/<one name> passes, links resolved, and only
// when no other document names it: the path comes from the database and goes to
// a recursive delete.
func (s *Service) documentFolder(ctx context.Context, id string) (DocumentRecord, string, error) {
	if err := s.check(id); err != nil {
		return DocumentRecord{}, "", err
	}
	if s.Documents == nil {
		return DocumentRecord{}, "", fmt.Errorf("erasure: no store for extracted documents is wired")
	}
	rec, err := s.Documents.ExtractedDocumentRecord(ctx, id)
	if err != nil {
		return rec, "", fmt.Errorf("erasure: read document %s: %w", id, err)
	}
	refuse := func(why string) (DocumentRecord, string, error) {
		return rec, "", fmt.Errorf("erasure: refusing to erase document %s: %s; nothing was deleted", id, why)
	}
	if rec.FolderShared {
		return refuse("another extracted document names the same folder")
	}
	folder, err := s.safeTarget(rec.StoragePath)
	if err != nil {
		return refuse(err.Error())
	}
	root, err := filepath.Abs(s.ArtifactRoot)
	if err != nil {
		return refuse(err.Error())
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	rel, err := filepath.Rel(filepath.Join(root, rec.ProjectID, "extracted"), folder)
	if err != nil || rel == "." || rel == ".." || strings.ContainsRune(rel, filepath.Separator) || filepath.Base(rec.StoragePath) != rel {
		return refuse("its path is not a folder of extracted text of its own project")
	}
	return rec, folder, nil
}
