package persistence

import (
	"context"
	"fmt"
)

// KeyReference is a column that names an API key by id.
type KeyReference struct {
	Table, Column string
	// Only limits the rows ("" for all); a constant, never input.
	Only string
}

// RotationMoves lists what a rotated key takes along (GitHub #1193,
// per-project-api-keys-design.md, "Rotation"). A column that names a key and
// is not here is in RotationKeeps with its reason; a census test on the schema
// holds the two together.
var RotationMoves = []KeyReference{
	{Table: "companion_subscriptions", Column: "api_key_id"},
	// The schedules a person approved for the key (GitHub #1155).
	{Table: "broker_key_schedules", Column: "api_key_id"},
	{Table: "companion_key_oidc_trusts", Column: "key_id"},
	{Table: "companion_oauth_tokens", Column: "key_id"},
	// The key's owner. Without it the new key belongs to nobody, and a
	// disabled account's key would work again.
	{Table: "user_identities", Column: "external_id", Only: "channel = 'api_key'"},
	// The tasks it created: its spend against the budget cap is summed over
	// them, and only their creator may answer or continue them.
	{Table: "tasks", Column: "created_by_api_key_id"},
}

// RotationKeeps maps "table.column" to why a rotation leaves it.
var RotationKeeps = map[string]string{
	"task_llm_usage.api_key_id":           "history; the key's spend is read through its tasks",
	"key_claim_attempts.key_id":           "history",
	"broker_actions.api_key_id":           "history: which key proposed the action",
	"agent_admin_refusals.key_id":         "history",
	"project_memory_chunks.author_key_id": "history: which key wrote the note",
	"companion_hint_clients.key_id":       "a counter of one client's hint fetches; the new key starts its own",
	"companion_oauth_codes.key_id":        "one use, at most minutes; the app asks again",
	"companion_oauth_device_codes.key_id": "one use, at most minutes; the device asks again",
	"companion_call_tickets.key_id":       "one use, five minutes",
	// Columns that hold a key id under another name, which the census test
	// cannot find by name; found by searching a live ledger for key ids on
	// 2026-12-23.
	"tasks.created_by_actor":                     "history: who caused the task, as api_key:<id>",
	"admin_audit.principal":                      "history",
	"memory_policy_evaluations.request_operator": "history",
}

// MoveKeyReferences points every RotationMoves row of priorID at freshID,
// inside the rotation's transaction. placeholder renders the driver's n-th
// parameter.
//
// Tasks from before migration 148 have no created_by_api_key_id and name their
// key only in the payload. payloadKey is the driver's expression for that, the
// one its SumCostByAPIKey reads. Their column is written here, so their spend
// follows the key too (GitHub #1822); the payload stays as it was.
func MoveKeyReferences(ctx context.Context, q DBTX, freshID, priorID string, placeholder func(n int) string, payloadKey string) error {
	oldTasks := fmt.Sprintf("UPDATE tasks SET created_by_api_key_id = %s WHERE created_by_api_key_id IS NULL AND %s = %s", //nolint:gosec // constants only
		placeholder(1), payloadKey, placeholder(2))
	if _, err := q.ExecContext(ctx, oldTasks, freshID, priorID); err != nil {
		return fmt.Errorf("move the oldest tasks to the rotated key: %w", err)
	}
	for _, m := range RotationMoves {
		query := fmt.Sprintf("UPDATE %s SET %s = %s WHERE %s = %s", m.Table, m.Column, placeholder(1), m.Column, placeholder(2)) //nolint:gosec // constants only
		if m.Only != "" {
			query += " AND " + m.Only
		}
		if _, err := q.ExecContext(ctx, query, freshID, priorID); err != nil {
			return fmt.Errorf("move %s.%s to the rotated key: %w", m.Table, m.Column, err)
		}
	}
	return nil
}
