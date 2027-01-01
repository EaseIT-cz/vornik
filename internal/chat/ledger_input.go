package chat

import "vornik.io/vornik/internal/llmspend"

// LedgerInput is what a reply says about its cost, for an llmspend.Recorder;
// the caller adds the project and what else it knows. model names the call when
// the reply does not. A nil reply gives an input that records nothing.
func LedgerInput(resp *ChatResponse, model string) llmspend.Input {
	if resp == nil {
		return llmspend.Input{}
	}
	if resp.Model != "" {
		model = resp.Model
	}
	return llmspend.Input{
		Model:               model,
		PromptTokens:        resp.Usage.PromptTokens,
		CompletionTokens:    resp.Usage.CompletionTokens,
		CacheCreationTokens: resp.Usage.CacheCreationTokens,
		CacheReadTokens:     resp.Usage.CacheReadTokens,
		ProviderCostUSD:     resp.Usage.ProviderCostUSD,
		Recipient:           resp.Recipient,
	}
}
