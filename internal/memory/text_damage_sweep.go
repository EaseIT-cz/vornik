package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// textDamageMaxIDs caps the live chunk ids a sweep returns.
const textDamageMaxIDs = 20

// ErrChunksNotCounted says that the chunk table could not be read at all, for example
// because this installation has none.
var ErrChunksNotCounted = errors.New("cannot count memory chunks")

// TextDamageScan is what one complete sweep counted.
type TextDamageScan struct {
	Total    int // rows in project_memory_chunks when the sweep started
	Examined int // rows the sweep read
	Damaged  int // examined rows whose content is damaged text
	Live     int // damaged rows still recallable: not refuted and published
	FFFD     int // examined rows carrying U+FFFD (information, not damage)
	LiveIDs  []string
}

// postgresTextDamageFilter lets PostgreSQL pick the rows, so the text of the
// others is not sent (GitHub #1595). It is the predicate of ScanTextDamage:
// PostgreSQL stores neither NUL nor invalid UTF-8. chr(65533) is U+FFFD.
const postgresTextDamageFilter = `
 WHERE content ~ '[\x01-\x08\x0b\x0e-\x1f]' OR position(chr(65533) in content) > 0`

// SweepTextDamage looks at every stored chunk once and returns counts and ids,
// never text. ScanTextDamage, which the Indexer refuses with, decides for both
// drivers. An error means there is no result: a part of a sweep is not one.
func SweepTextDamage(ctx context.Context, db *sql.DB) (TextDamageScan, error) {
	var scan TextDamageScan
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_memory_chunks`).Scan(&scan.Total); err != nil {
		if ctx.Err() != nil {
			return scan, err
		}
		return scan, fmt.Errorf("%w: %w", ErrChunksNotCounted, err)
	}
	filter := postgresTextDamageFilter
	if strings.Contains(strings.ToLower(fmt.Sprintf("%T", db.Driver())), "sqlite") {
		filter = ""
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, project_id, validation_status, lifecycle_state, content
		  FROM project_memory_chunks`+filter)
	if err != nil {
		return scan, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, projectID, status, lifecycle, content string
		if err := rows.Scan(&id, &projectID, &status, &lifecycle, &content); err != nil {
			return scan, err
		}
		if strings.ContainsRune(content, '\uFFFD') { // the chunker's repair mark
			scan.FFFD++
		}
		if !ScanTextDamage(content).Damaged() {
			continue
		}
		scan.Damaged++
		if status == "refuted" || lifecycle != "published" {
			continue
		}
		scan.Live++
		if len(scan.LiveIDs) < textDamageMaxIDs {
			scan.LiveIDs = append(scan.LiveIDs, id+" ("+projectID+")")
		}
	}
	scan.Examined = scan.Total // the statement read every row, or it failed
	return scan, rows.Err()
}
