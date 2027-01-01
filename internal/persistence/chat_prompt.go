package persistence

import (
	"crypto/sha256"
	"encoding/hex"
)

// ChatPromptUnnamed is the condition for a chat_system_prompts row that no turn
// names. The turns are read once for all prompts: their hash column has no index,
// and one look per prompt took SQLite 7 seconds for 500 prompts beside 40,000 turns.
const ChatPromptUnnamed = "hash IN (SELECT hash FROM chat_system_prompts EXCEPT SELECT system_prompt_hash FROM chat_audit_log)"

// projectChatPromptsDelete deletes the prompts that only turns of project $1 name;
// project_id is never NULL, and empty for a turn without a project.
const projectChatPromptsDelete = "DELETE FROM chat_system_prompts WHERE hash IN " +
	"(SELECT system_prompt_hash FROM chat_audit_log WHERE project_id = $1 " +
	"EXCEPT SELECT system_prompt_hash FROM chat_audit_log WHERE project_id <> $1)"

// HashChatSystemPrompt is the identity of a row in chat_system_prompts: the
// sha256 hex digest of the body as STORED.
//
// It lives here, beside the interface, rather than at each writer, because
// two writers used to compute it independently (the dispatcher's turn audit
// and the chat proxy's) — and a hash computed by the caller is a hash taken
// before the repository's redaction seam can act, which makes the stored hash
// name bytes the store does not hold. SavePrompt hashes what it is about to
// write; nobody else should be hashing at all.
//
// Mirrors HashStepPrompt for the step-prompt store.
func HashChatSystemPrompt(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}
