package chat

import "strings"

// RequestFeatures is what the requests of a provider can hold beyond text and
// tools. A provider drops what it cannot hold, some without a word, so a caller
// that must not lose it asks first (GitHub #1351, OpenAI chat proxy design
// §9.11). It says what is sent, not that the server behind obeys it.
type RequestFeatures struct {
	JSONSchema          bool // response_format json_schema, in a request without tools
	JSONSchemaWithTools bool // the same beside the caller's tools, which stay usable
	Images              bool // image blocks in a user message
}

type requestFeaturer interface {
	RequestFeatures(model string) RequestFeatures
}

// RequestFeaturesFor is what a call to p for model can hold: that of the leaf
// provider the call reaches. A leaf that does not say holds nothing.
func RequestFeaturesFor(p Provider, model string) RequestFeatures {
	if f, ok := leafFor(p, model).(requestFeaturer); ok {
		return f.RequestFeatures(model)
	}
	return RequestFeatures{}
}

// RequestFeatures takes the schema only without tools. What an OpenAI-compatible
// server does with both differs: one tried on 2026-12-25 then called a tool in
// every turn, without end; another may refuse both, or never call.
func (c *Client) RequestFeatures(string) RequestFeatures {
	return RequestFeatures{JSONSchema: true, Images: true}
}

// RequestFeatures takes both: the schema travels as the answer tool.
func (c *ClaudeSubscriptionClient) RequestFeatures(string) RequestFeatures {
	return RequestFeatures{JSONSchema: true, JSONSchemaWithTools: true, Images: true}
}

// RequestFeatures is as the Claude subscription's.
func (c *AnthropicClient) RequestFeatures(string) RequestFeatures {
	return RequestFeatures{JSONSchema: true, JSONSchemaWithTools: true, Images: true}
}

// RequestFeatures depends on the model: one that is not a known Claude streams without the
// schema, and a buffered call forces the answer tool on it, so it could never
// call the caller's own tools (buildConverseInput).
func (p *BedrockProvider) RequestFeatures(model string) RequestFeatures {
	if strings.TrimSpace(model) == "" {
		model = p.model
	}
	claude := bedrockClaudeModel(model) != ""
	return RequestFeatures{JSONSchema: claude, JSONSchemaWithTools: claude, Images: true}
}
