package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

// EmbeddingColumnWidth returns the vector width project_memory_chunks.embedding
// stores, read from the catalog because an operator may have changed it
// (https://docs.vornik.io, "Embedding Dimension"). It returns 0 when there is no
// fixed width: no pgvector column, or a column declared without one. An error
// means the width was not read, not that any width fits; SQLite always errors.
func EmbeddingColumnWidth(ctx context.Context, db *sql.DB) (int, error) {
	if db == nil {
		return 0, nil
	}
	var width int
	err := db.QueryRowContext(ctx, `SELECT atttypmod FROM pg_attribute
		WHERE attrelid = to_regclass('project_memory_chunks') AND attname = 'embedding' AND NOT attisdropped`).Scan(&width)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the memory column's width: %w", err)
	}
	return max(width, 0), nil
}

// ProjectsWithVectors lists the projects whose notes hold vectors. A change of
// embedding model leaves those vectors in place, and the new model's searches
// do not match them (GitHub #1191).
func ProjectsWithVectors(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT project_id FROM project_memory_chunks WHERE embedding IS NOT NULL ORDER BY project_id`)
	if err != nil {
		return nil, fmt.Errorf("list the projects with vectors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list the projects with vectors: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// WidthRefusal says why a model's vectors cannot be stored in a column of the
// given width, or "" when they can or when either width is unknown (0). A
// pgvector column stores exactly its width: a shorter vector is refused too.
func WidthRefusal(model string, width, column int) string {
	if width <= 0 || column <= 0 || width == column {
		return ""
	}
	return fmt.Sprintf("the %d-dimension vectors of embedding model %q do not fit: this install stores vectors of exactly %d dimensions", width, model, column)
}

// storedWidth is EmbeddingColumnWidth at start: a width that could not be read
// is logged and counts as unknown, so memory starts as it did before.
func storedWidth(db *sql.DB, logger zerolog.Logger) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	width, err := EmbeddingColumnWidth(ctx, db)
	if err != nil {
		logger.Warn().Err(err).Msg("memory: the embedding width was not checked against the database")
	}
	return width
}

// refuseWidth turns the embedder off when the column cannot store the
// configured width (GitHub #1191). Memory then works as with no embedder:
// recall by keyword, and notes wait in the queue instead of being sent, paid
// for and refused by the database.
func (e *Embedder) refuseWidth(column int, logger zerolog.Logger) {
	if !e.configured() {
		return
	}
	msg := WidthRefusal(e.cfg.EmbeddingModel, e.cfg.EmbeddingDimension, column)
	if msg == "" {
		return
	}
	e.refused = &EmbedError{Reason: EmbedReasonDimensionMismatch, Got: e.cfg.EmbeddingDimension, Want: column, Detail: msg}
	advice := ""
	if !e.usesBedrock() {
		advice = ShorteningAdvice(e.cfg.EmbeddingModel, column)
	}
	logger.Error().Str("model", e.cfg.EmbeddingModel).Int("dimension", e.cfg.EmbeddingDimension).Int("stored_dimension", column).
		Msgf("memory: %s. Recall uses keywords only and new notes wait unembedded. %sUse a model that returns %d dimensions, set memory.embedding_dimension to %d, and restart", msg, advice, column, column)
}

// unavailable is why there is no embedder to call: refused at start, or never
// configured.
func (e *Embedder) unavailable() *EmbedError {
	if e.refused != nil {
		return e.refused
	}
	return embedFail(EmbedReasonNotConfigured, nil)
}

// ShorteningAdvice says how to keep a model that is documented to shorten, or
// "" for any other. It ends in "Or: ", before the advice every model gets.
func ShorteningAdvice(model string, column int) string {
	if column <= 0 || !DocumentedShortening(model) {
		return ""
	}
	return fmt.Sprintf("This model can return shorter vectors: test and save it again under Long-term memory on the setup page, "+
		"or set memory.embedding_dimension to %d and memory.embedding_shorten to true, and restart. Or: ", column)
}

// DocumentedShortening reports whether the model's maker documents that its
// vectors may be cut to a smaller width. The provider's answer cannot settle
// it: Ollama cuts any model's vectors when asked, also those of a model that
// loses its meaning by it (measured 2026-12-23, GitHub #1191). The name is
// compared without a provider prefix ("openai/", "Qwen/").
func DocumentedShortening(model string) bool {
	name := strings.ToLower(strings.TrimSpace(model))
	name = name[strings.LastIndex(name, "/")+1:]
	return strings.HasPrefix(name, "qwen3-embedding") || strings.HasPrefix(name, "text-embedding-3-")
}
