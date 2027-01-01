// UI → re-extract adapter. Bridges the documents-detail page's
// POST /re-extract button to the existing extraction pipeline.
// Forces a fresh extraction past the cached row. The row is never
// deleted: the runner replaces it once the new text is stored.
package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/email"
	"vornik.io/vornik/internal/extractor"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/ui"
)

// uiDocumentReExtractor satisfies ui.DocumentReExtractor by
// reusing the emailAutoExtractor logic with its cache check
// skipped. Pure wrapper.
type uiDocumentReExtractor struct {
	repo    persistence.ExtractedDocumentRepository
	inner   *emailAutoExtractor
	logger  zerolog.Logger
	artRepo persistence.ArtifactRepository
}

func newUIDocumentReExtractor(
	reg *extractor.Registry,
	runner *extractor.Runner,
	repo persistence.ExtractedDocumentRepository,
	artRepo persistence.ArtifactRepository,
	indexer *memory.Indexer,
	opener extractionArtifactOpener,
	logger zerolog.Logger,
) *uiDocumentReExtractor {
	return &uiDocumentReExtractor{
		repo:    repo,
		inner:   newEmailAutoExtractor(reg, runner, repo, indexer, opener, logger),
		logger:  logger,
		artRepo: artRepo,
	}
}

// ReExtract runs the extractor again over the original file. The caller
// (UI handler) shows the returned error to the person.
//
// The stored document stays until the new text replaces it. Until GitHub #1793
// its row was deleted first: when the original file was gone, broken or of a
// type nothing reads, the document left the library, and its text folder stayed
// without a record, where an erasure cannot find it.
func (u *uiDocumentReExtractor) ReExtract(ctx context.Context, projectID, sourceArtifactID string) error {
	if u == nil || u.repo == nil || u.inner == nil || u.artRepo == nil {
		return errors.New("re-extract: pipeline not configured")
	}

	art, err := u.artRepo.Get(ctx, sourceArtifactID)
	if errors.Is(err, persistence.ErrNotFound) {
		return errors.New("the original file is no longer stored, so its text cannot be extracted again; the document is unchanged")
	}
	if err != nil {
		return fmt.Errorf("lookup artifact: %w", err)
	}
	if art == nil || art.ProjectID != projectID {
		return fmt.Errorf("artifact %q not found in project %q", sourceArtifactID, projectID)
	}
	mime := ""
	if art.MimeType != nil {
		mime = *art.MimeType
	}
	done, err := u.inner.extract(ctx, email.AutoExtractRequest{
		ProjectID:   projectID,
		ArtifactID:  art.ID,
		Name:        art.Name,
		MimeType:    mime,
		StoragePath: art.StoragePath,
	}, true)
	if err != nil {
		return fmt.Errorf("re-extract: %w", err)
	}
	if done == nil {
		return fmt.Errorf("no extractor reads this type of file (%q); the document is unchanged", mime)
	}
	return nil
}

// Compile-time assertion that uiDocumentReExtractor satisfies the
// ui.DocumentReExtractor interface — catches drift at build time
// rather than at runtime when an operator clicks the button.
var _ ui.DocumentReExtractor = (*uiDocumentReExtractor)(nil)
