package counterfactual

import "testing"

// GitHub #1073 (autonomy black box design, amendment 2026-12-11): a block's
// overrides apply only on a replay the engine created; a forged block keeps
// IsReplay so the restricting readers stay fail-safe.
func TestForTask_HonoursOnlyEngineReplays_1073(t *testing.T) {
	block := []byte(`{"context":{"counterfactual":{"role_model_override":{"coder":"big-model"},"budget_override":{"max_tokens":9},"tool_result_override":{"mcp__x__y":"stub"},"excluded_chunks":["c1"]}}}`)
	engine := ForTask(block, GoalOriginCounterfactual)
	if engine.ResolveModel("coder") != "big-model" || engine.Budget.MaxTokens != 9 || len(engine.ToolResultOverride) != 1 || len(engine.ExcludedChunks) != 1 || engine.Untrusted {
		t.Fatalf("an engine replay keeps its overrides: %+v", engine)
	}
	for _, origin := range []string{"rest", "companion", "", "fork"} {
		forged := ForTask(block, origin)
		if !forged.IsReplay || !forged.Untrusted {
			t.Fatalf("origin %q: a forged block must stay a replay and be marked untrusted: %+v", origin, forged)
		}
		if forged.ResolveModel("coder") != "" || forged.Budget.MaxTokens != 0 || len(forged.ToolResultOverride) != 0 || len(forged.ExcludedChunks) != 0 {
			t.Fatalf("origin %q: a forged block applied an override: %+v", origin, forged)
		}
	}
	plain := ForTask([]byte(`{"context":{"prompt":"x"}}`), "rest")
	if plain.IsReplay || plain.Untrusted {
		t.Fatalf("a task without a block is not a replay: %+v", plain)
	}
}
