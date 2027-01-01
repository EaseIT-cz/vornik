package sqlite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// keyActorKept matches the "api_key:" values that name a key and do not hold
// it: a key's id, and the word for a key of the configuration file.
var keyActorKept = regexp.MustCompile(`^api_key:(static|akey_[0-9]{14}_[0-9a-f]{16})?$`)

// dropKeyCharacters removes the parts of a key that records of MCP sign-ins
// and CI trusts kept. In GLOB, unlike LIKE, "_" is an ordinary character.
var dropKeyCharacters = []string{
	`UPDATE admin_audit SET principal = 'api-key:…' WHERE principal GLOB 'api-key:…?*'`,
	`UPDATE admin_audit SET after_state = json_set(after_state, '$.actor', 'api-key:…')
	  WHERE action GLOB 'mcp.oauth.*' AND json_valid(after_state)
	    AND CASE WHEN json_valid(after_state) THEN json_extract(after_state, '$.actor') END GLOB 'api-key:…?*'`,
	`UPDATE mcp_oauth_tokens SET connected_by = 'api-key:…' WHERE connected_by GLOB 'api-key:…?*'`,
	`UPDATE companion_key_oidc_trusts SET created_by = 'static:…'
	  WHERE created_by GLOB 'static:*' AND created_by <> 'static:…'
	    AND NOT (length(created_by) = 23 AND substr(created_by, 8) NOT GLOB '*[^0-9a-f]*')`,
}

// removeKeysFromRecords is Postgres migration 301 on SQLite (GitHub #1431).
// Until 2026.5.8 the REST API wrote "api_key:<the key>" as the name of who
// acted; each becomes api_key_sha256:<first 16 hex of its SHA-256>. SQLite has
// no SHA-256, so the values are read and hashed here. New rows never match, so
// a later run changes nothing.
func (d *DB) removeKeysFromRecords(ctx context.Context) error {
	for _, c := range []struct{ table, column string }{
		{"admin_audit", "principal"},
		{"project_wizard_sessions", "operator_id"},
		{"execution_hints", "created_by"},
	} {
		values, err := d.keyActors(ctx, c.table, c.column)
		if err != nil {
			return fmt.Errorf("sqlite: read %s.%s: %w", c.table, c.column, err)
		}
		for _, v := range values {
			sum := sha256.Sum256([]byte(strings.TrimPrefix(v, "api_key:")))
			if _, err := d.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s = ? WHERE %s = ?`, c.table, c.column, c.column),
				"api_key_sha256:"+hex.EncodeToString(sum[:])[:16], v); err != nil {
				return fmt.Errorf("sqlite: remove keys from %s.%s: %w", c.table, c.column, err)
			}
		}
	}
	for _, stmt := range dropKeyCharacters {
		if _, err := d.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("sqlite: drop key characters: %w", err)
		}
	}
	return nil
}

// keyActors lists the distinct values of a column that hold a key.
func (d *DB) keyActors(ctx context.Context, table, column string) ([]string, error) {
	rows, err := d.QueryContext(ctx, fmt.Sprintf(`SELECT DISTINCT %s FROM %s WHERE %s GLOB 'api_key:*'`, column, table, column))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		if !keyActorKept.MatchString(v) {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}
