package persistence

import (
	"fmt"
	"strings"
	"time"

	"context"
	"crypto/sha256"
	"encoding/hex"
)

// StepPromptPart names one of the five stored parts of a step: the three of its
// initial model input, and the two files at its boundary (input and result).
type StepPromptPart string

const (
	// StepPromptSystem is the system prompt as sent: role prompt plus every
	// daemon-injected block plus the entrypoint's own additions.
	StepPromptSystem StepPromptPart = "system"
	// StepPromptUser is the user message as sent: task context, prior-step outputs.
	StepPromptUser StepPromptPart = "user"
	// StepPromptTools is the tools array as sent, after the fail-closed filter
	// and MCP expansion.
	StepPromptTools StepPromptPart = "tools"
	// StepPromptInput is the bytes the executor handed the container as
	// task.json (step-I/O persistence design §3) — the step's boundary on the
	// way in. Redacted at the seam like every part, so a credential the
	// project config passed inline is a marker here.
	StepPromptInput StepPromptPart = "input"
	// StepPromptResult is the bytes the daemon read back as result.json,
	// after the result_json secrets checkpoint — the boundary on the way out,
	// kept whole so a file the daemon could not parse is still evidence.
	StepPromptResult StepPromptPart = "result"
)

// StepPrompt is one content-addressed part.
type StepPrompt struct {
	Hash string         `json:"hash"`
	Part StepPromptPart `json:"part"`
	Body string         `json:"body"`
}

// HashStepPrompt is the content address: sha256 hex over the UTF-8 bytes.
func HashStepPrompt(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// StepPromptHashes are the five hashes an ExecutionStepOutcome row carries:
// the three prompt parts (migration 175) and the two boundary files
// (migration 178). Empty = not recorded (a container image that predates the
// contract, a step that never reached its first request, a daemon predating
// step-I/O persistence, or a part over the executor's ceiling).
type StepPromptHashes struct {
	System string `json:"system,omitempty"`
	User   string `json:"user,omitempty"`
	Tools  string `json:"tools,omitempty"`
	Input  string `json:"input,omitempty"`
	Result string `json:"result,omitempty"`
}

// StepPromptRepository is the content-addressed store of what a workflow step
// was TOLD at its first model request (step-prompt persistence design §4).
//
// Model-visible means persisted: anything reaching a model request must be
// reconstructable from what the daemon stored. Until 2026-09 the workflow path
// kept a token count; only the chat path kept prompts. This store holds the
// step's initial input in three parts so the near-identical ones (system,
// tools) dedup to one row per version and the unique one (user) is one row per
// step. Bodies arrive REDACTED (the repository the executor holds is
// auditredact's decorator) and the hash names the stored bytes.
type StepPromptRepository interface {
	// Save stores a part and returns the sha256 hex of the STORED bytes. The
	// repository computes the hash rather than trusting one: the decorated
	// repository redacts first, so the hash names what is in the table and a
	// Get can verify what it returns. Idempotent: a second Save of the same
	// bytes returns the same hash, and renews created_at when the row is older
	// than StepPromptRenewAfter, so the sweep leaves it for the step to name.
	Save(ctx context.Context, part StepPromptPart, body string) (hash string, err error)
	// Get fetches one part by hash. ErrNotFound when absent.
	Get(ctx context.Context, hash string) (*StepPrompt, error)
}

// A step's texts are saved before the outcome row that names them. So a text that
// nothing names stays for StepPromptGrace after its created_at, and Save renews
// that time only past StepPromptRenewAfter: a prompt that every step repeats is
// written at most twice an hour and only read otherwise. At least 30 minutes
// remain to write the outcome row (GitHub #1475, 2026-12-26). The system prompt of
// a chat is saved before its turn's row in the same way, so the two times are
// chat_system_prompts' too.
//
// see LLD § https://docs.vornik.io "Amendment 2026-12-26"
const (
	StepPromptGrace      = time.Hour
	StepPromptRenewAfter = StepPromptGrace / 2
)

// SaveTextSQL is the statement that saves a row of step_prompts or
// chat_system_prompts, or renews its created_at. Its parameters are the hash, the
// extra columns, created_at, and the time before which a row is renewed. The names
// are constants of this program, never input.
func SaveTextSQL(table string, extra ...string) string {
	columns := append(append([]string{"hash"}, extra...), "created_at")
	marks := make([]string, len(columns))
	for i := range columns {
		marks[i] = fmt.Sprintf("$%d", i+1)
	}
	return fmt.Sprintf(`INSERT INTO %[1]s (%[2]s)
		SELECT %[3]s WHERE NOT EXISTS (SELECT 1 FROM %[1]s WHERE hash = $1 AND created_at >= $%[4]d)
		ON CONFLICT (hash) DO UPDATE SET created_at = excluded.created_at`,
		table, strings.Join(columns, ", "), strings.Join(marks, ", "), len(columns)+1)
}

// StepPromptHashColumns are the columns of execution_step_outcomes that name a
// step_prompts row.
var StepPromptHashColumns = []string{"prompt_system_hash", "prompt_user_hash", "prompt_tools_hash", "input_hash", "result_hash"}

// StepPromptUnnamed is the condition for a step_prompts row that no outcome row
// names; and limits which outcome rows count (alias o). PostgreSQL uses the
// partial index of a column only when the probe repeats its condition (<> ”).
func StepPromptUnnamed(and string) string {
	var probes []string
	for _, c := range StepPromptHashColumns {
		probes = append(probes, "NOT EXISTS (SELECT 1 FROM execution_step_outcomes o WHERE o."+c+" = step_prompts.hash AND o."+c+" <> ''"+and+")")
	}
	return strings.Join(probes, " AND ")
}
