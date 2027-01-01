package dispatcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/outputguard"
	"vornik.io/vornik/internal/untrusted"
)

// MemoryCorrector is the narrow surface the dispatcher's
// memory_correct tool needs. Decoupled from memory.Corrector so
// tests can supply a stub and the dispatcher doesn't take a
// hard build-time dep on the full memory subsystem.
type MemoryCorrector interface {
	RefuteByClaim(ctx context.Context, projectID, wrongClaim string, maxRefutes int) ([]memory.RefutedChunk, error)
	// ForgetByID deterministically soft-evicts one chunk by id,
	// project-scoped. Returns the evicted chunk's preview, or nil when
	// the id resolves to no chunk in the project. Backs memory_forget.
	ForgetByID(ctx context.Context, projectID, chunkID string) (*memory.RefutedChunk, error)
}

// memoryCorrectName is the LLM-visible tool name.
const memoryCorrectName = "memory_correct"

// memoryCorrectDescriptor is the chat.Tool definition the
// dispatcher registers in DispatcherTools(). The description is
// the LLM's only signal for when to fire — it must be
// unambiguous about the trigger condition ("user just told you
// a stored fact is wrong") so the model doesn't fire it on
// every disagreement.
func memoryCorrectDescriptor() chat.Tool {
	return chat.Tool{
		Type: "function",
		Function: chat.ToolFunction{
			Name: memoryCorrectName,
			Description: "Refute a wrong fact in project memory and store the correction. " +
				"Call this WHEN: the user has just told you a stored fact is wrong AND given the correct version. " +
				"DO NOT call this for: opinions, preferences, or general feedback — only when a verifiable factual claim " +
				"in memory needs to be replaced. The tool stores the correction as a chat note, then runs hybrid search " +
				"for the wrong claim and marks the top matches as refuted (the retrieval layer auto-excludes them from " +
				"subsequent memory_search calls). It works only where the operator lets this conversation write memory. " +
				"Returns the count of refuted chunks plus the new correction chunk's ID.",
			Parameters: json.RawMessage(`{
				"type":"object",
				"properties":{
					"wrong_claim":{"type":"string","description":"The factual claim that is wrong, phrased the way it currently appears in memory (e.g. 'Alice was born in 1985')."},
					"correction":{"type":"string","description":"The correct fact, phrased as it should appear going forward (e.g. 'Alice was born in 1990'). One to three sentences; include context that distinguishes this claim from similar ones."},
					"project_id":{"type":"string","description":"Project ID (uses active project if omitted)."},
					"max_refutes":{"type":"integer","description":"Cap on chunks to refute in one call. Default 3, max 20. Use 1 when correcting a specific stored claim; raise when the wrong fact is repeated across many sources."}
				},
				"required":["wrong_claim","correction"]
			}`),
		},
	}
}

// memoryCorrect is the handler of memory_correct. A chat turn is untrusted
// input, so it needs the same channel grant as remember, and the correction is
// stored as remember stores a note: scanned for secrets, gated, not verified,
// expiring, linked to the person who gave it (GitHub #1703: it was stored as a
// verified operator correction with none of that).
//
// The correction is stored BEFORE the refute, and one that was not kept holds
// the refute: a call never demotes the old fact and loses the new one. The
// stored correction is a protected correction, so the claim search that
// follows cannot refute it.
func (te *ToolExecutor) memoryCorrect(ctx context.Context, argsJSON, activeProject string, allowedProjects []string) ToolResult {
	var args struct {
		WrongClaim string `json:"wrong_claim"`
		Correction string `json:"correction"`
		ProjectID  string `json:"project_id"`
		MaxRefutes int    `json:"max_refutes"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ToolResult{Content: fmt.Sprintf("Invalid arguments: %v", err)}
	}
	args.WrongClaim = strings.TrimSpace(args.WrongClaim)
	args.Correction = strings.TrimSpace(args.Correction)
	if args.WrongClaim == "" {
		return ToolResult{Content: "wrong_claim is required."}
	}
	if args.Correction == "" {
		return ToolResult{Content: "correction is required."}
	}
	if te.memoryCorrector == nil || te.chatMemory == nil {
		return ToolResult{Content: "Memory correction is not enabled on this daemon (memory subsystem disabled?)."}
	}
	if !te.mayWriteMemory(ctx) {
		return ToolResult{Content: rememberUnavailable}
	}
	operatorID, _ := operatorIDFromContext(ctx)
	if operatorID == "" {
		return ToolResult{Content: "I can't correct memory here: I can't tell who is speaking, and a correction " +
			"has to belong to someone. Nothing was changed."}
	}
	project, err := resolveProjectAllowed(args.ProjectID, activeProject, allowedProjects)
	if err != nil {
		return ToolResult{Content: err.Error()}
	}
	maxRefutes := args.MaxRefutes
	if maxRefutes <= 0 {
		maxRefutes = 3
	}

	channel, sessionID := originatingChannelFromContext(ctx)
	chunkIDs, refusal := te.storeChatNote(ctx, te.chatMemory.IngestChatCorrection, operatorID, channel, sessionID, project, args.Correction)
	if refusal != nil {
		refusal.Content += " The old fact was not changed either."
		return *refusal
	}
	refuted, err := te.memoryCorrector.RefuteByClaim(ctx, project, args.WrongClaim, maxRefutes)
	if err != nil {
		return ToolResult{Content: fmt.Sprintf(
			"The correction was stored (%s), but the wrong fact could not be marked as wrong: %v. Both can still surface; ask the user to try again in a moment.",
			strings.Join(chunkIDs, ", "), err)}
	}

	var b strings.Builder
	if len(refuted) == 0 {
		// Zero refutes covers two cases the operator can't tell apart and
		// shouldn't have to: no chunk matched at all, OR chunks matched
		// but none confidently enough to clear the refute floor. Either
		// way nothing was down-weighted — say so plainly and do NOT imply
		// an eviction. The correction is still stored below.
		fmt.Fprintf(&b, "No existing memory chunk matched the wrong claim %q confidently enough to refute in project %s — nothing was down-weighted. (If you know the exact stale chunk, use memory_search then memory_forget on its id.)\n", args.WrongClaim, project)
	} else {
		fmt.Fprintf(&b, "Refuted %d memory chunk(s) for %q in project %s:\n", len(refuted), args.WrongClaim, project)
		for i, r := range refuted {
			// source_name is caller-controlled (#456): inside the wrapper.
			fmt.Fprintf(&b, "  [%d] %s  (score=%.2f)\n", i+1, r.ID, r.Score)
			if body := memoryChunkBody(r.SourceName, "", "", r.Preview); body != "" {
				b.WriteString("       ")
				b.WriteString(untrusted.WrapLabeled("refuted_preview", body))
				b.WriteString("\n")
			}
		}
	}
	fmt.Fprintf(&b, "\nStored correction as chunk %s, a chat note: not verified, kept for about 90 days. Future memory_search calls can return it.\n", strings.Join(chunkIDs, ", "))
	return ToolResult{Content: b.String(), Provenance: outputguard.ProvenanceFirstParty}
}
