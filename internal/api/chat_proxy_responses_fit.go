package api

// What a Responses request asks of the provider that will serve it (GitHub
// #1351, OpenAI chat proxy design §9.11): the answer schema, sent in the way the
// provider can keep it and checked at the end, and the images in a tool's
// output, which reach only a model that can see them.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v5"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/dispatcher"
)

// responsesText is the request's `text` field; its verbosity is not read.
type responsesText struct {
	Format struct {
		Type string `json:"type"`
		chat.ResponseJSONSchema
	} `json:"format"`
}

// responseFormat is `text.format` as the chat request carries it, and the
// compiled schema the finished answer is checked against (nil without one).
func (t responsesText) responseFormat() (*chat.ResponseFormat, *jsonschema.Schema, error) {
	switch t.Format.Type {
	case "", "text":
		return nil, nil, nil
	case "json_object":
		t.Format.ResponseJSONSchema = chat.ResponseJSONSchema{Schema: json.RawMessage(`{"type":"object"}`)}
	case "json_schema":
	default:
		return nil, nil, refuse("INVALID_ANSWER_FORMAT", "text.format type %q is not supported", t.Format.Type)
	}
	var root struct {
		Type any `json:"type"`
	}
	if json.Unmarshal(t.Format.Schema, &root) != nil || root.Type != "object" {
		return nil, nil, refuse("INVALID_ANSWER_FORMAT", `text.format needs a schema whose root has "type": "object"`)
	}
	compiled, err := compileAnswerSchema(t.Format.Schema)
	if err != nil {
		return nil, nil, refuse("INVALID_ANSWER_FORMAT", "the schema in text.format cannot be used: %v", err)
	}
	spec := t.Format.ResponseJSONSchema
	return &chat.ResponseFormat{Type: t.Format.Type, JSONSchema: &spec}, compiled, nil
}

// compileAnswerSchema compiles a client's schema. A reference out of it is
// refused: the library would read a local file for one.
func compileAnswerSchema(schema json.RawMessage) (*jsonschema.Schema, error) {
	const url = "vornik://answer-schema.json"
	c := jsonschema.NewCompiler()
	c.LoadURL = func(string) (io.ReadCloser, error) {
		return nil, errors.New("a $ref must stay inside the schema")
	}
	if err := c.AddResource(url, bytes.NewReader(schema)); err != nil {
		return nil, err
	}
	return c.Compile(url)
}

// schemaMissedCode is the error code of an answer that misses the schema.
// Codex reports it at once; a code it does not know it retries, each time paid.
const schemaMissedCode = "invalid_prompt"

// missesSchema says why a finished answer does not have the form the client
// asked for, or "". A model may only have been asked for it, and a server may
// ignore it. A reply with a tool call or one cut off is not the answer yet.
func missesSchema(schema *jsonschema.Schema, resp *chat.ChatResponse, text, finish string) string {
	if schema == nil || finish == "length" || len(respMessage(resp).ToolCalls) > 0 {
		return ""
	}
	var answer any
	if json.Unmarshal([]byte(text), &answer) != nil {
		return "the model's answer is not JSON, so it does not match the JSON schema in text.format"
	}
	if schema.Validate(answer) != nil {
		return "the model's answer does not match the JSON schema in text.format"
	}
	return ""
}

// askForSchema puts the schema in the system prompt, for a provider that has no
// other place for it. In the first message: some models take no later one of
// role system, and there it stays the same for every request of a run.
func askForSchema(msgs []chat.Message, schema json.RawMessage) []chat.Message {
	ask := "When you have finished and call no more tools, your final answer must be a single JSON value that matches this JSON schema, with no other text and no code fence:\n" + string(schema)
	if len(msgs) > 0 && msgs[0].Role == "system" && len(msgs[0].Blocks) == 0 {
		msgs[0].Content += "\n\n" + ask
		return msgs
	}
	return append([]chat.Message{{Role: "system", Content: ask}}, msgs...)
}

// fit adapts the decoded request to the provider and model that will serve it.
func (d *responsesDialect) fit(p chat.Provider, req *chat.ChatRequest) chat.Provider {
	model := req.Model
	if model == "" {
		model = p.Model()
	}
	can := chat.RequestFeaturesFor(p, model)
	req.Messages = placeToolImages(req.Messages, can.Images && d.s.isVisionModel(p.Model()))
	f := req.ResponseFormat
	if f == nil {
		return p
	}
	keeper := &schemaKeeper{Provider: p, schema: d.tools.answer}
	if f.Type == "json_schema" && can.JSONSchema {
		keeper.format = f
	}
	if keeper.format == nil || len(req.Tools) > 0 && !can.JSONSchemaWithTools {
		req.Messages = askForSchema(req.Messages, f.JSONSchema.Schema)
		req.ResponseFormat = nil
	}
	return keeper
}

// schemaKeeper asks once more when a finished answer misses the schema, without
// tools, so the provider can hold the model to it. Text is held back until the
// answer is known: what is streamed cannot be taken back.
type schemaKeeper struct {
	chat.Provider
	schema *jsonschema.Schema
	format *chat.ResponseFormat // nil when the provider has no field for it
}

func (k *schemaKeeper) CompleteWithTools(ctx context.Context, msgs []chat.Message, tools []chat.Tool) (*chat.ChatResponse, error) {
	return k.keep(ctx, msgs, tools, nil)
}

func (k *schemaKeeper) CompleteWithToolsStream(ctx context.Context, msgs []chat.Message, tools []chat.Tool, onText chat.StreamCallback) (*chat.ChatResponse, error) {
	return k.keep(ctx, msgs, tools, onText)
}

func (k *schemaKeeper) keep(ctx context.Context, msgs []chat.Message, tools []chat.Tool, onText chat.StreamCallback) (*chat.ChatResponse, error) {
	call := k.Provider.CompleteWithTools
	if onText != nil { // some providers serve a model only as a stream
		call = func(ctx context.Context, msgs []chat.Message, tools []chat.Tool) (*chat.ChatResponse, error) {
			return k.Provider.CompleteWithToolsStream(ctx, msgs, tools, func(string) {})
		}
	}
	resp, err := call(ctx, msgs, tools)
	if err != nil || resp == nil {
		return resp, err
	}
	if why := missesSchema(k.schema, resp, respMessage(resp).Content, respFinish(resp)); why != "" {
		again := append(slices.Clone(msgs), chat.Message{Role: "assistant", Content: respMessage(resp).Content},
			chat.Message{Role: "user", Content: "Give that answer again as the JSON value only, with no other text."})
		second, err := call(chat.WithRequestResponseFormatStruct(ctx, k.format), again, nil)
		if err == nil && second != nil {
			finish := respFinish(second)
			if finish != "length" && missesSchema(k.schema, second, respMessage(second).Content, finish) == "" {
				resp, second = second, resp
			}
			addUsage(resp, second)
		}
	}
	if text := respMessage(resp).Content; onText != nil && text != "" {
		onText(text)
	}
	return resp, nil
}

// addUsage adds the other call's tokens and charge: both were paid.
func addUsage(resp, from *chat.ChatResponse) {
	u, other := &resp.Usage, from.Usage
	u.PromptTokens += other.PromptTokens
	u.CompletionTokens += other.CompletionTokens
	u.TotalTokens += other.TotalTokens
	u.CacheCreationTokens += other.CacheCreationTokens
	u.CacheReadTokens += other.CacheReadTokens
	if other.ProviderCostUSD != nil {
		sum := *other.ProviderCostUSD
		if u.ProviderCostUSD != nil {
			sum += *u.ProviderCostUSD
		}
		u.ProviderCostUSD = &sum
	}
}

const (
	imageOmitted = "[image omitted]"
	// maxToolImages is the most images of tool outputs one request sends.
	maxToolImages = 20
)

// placeToolImages takes the images out of the tool messages, which carry text
// only at most providers. A model that sees gets them in a user message after
// the run of tool messages; what is not sent leaves a marker.
func placeToolImages(msgs []chat.Message, sees bool) []chat.Message {
	keepToolImages(msgs, sees)
	out := make([]chat.Message, 0, len(msgs))
	var images []chat.ContentBlock
	flush := func() {
		if len(images) > 0 {
			out = append(out, chat.Message{Role: "user", Blocks: images})
			images = nil
		}
	}
	for _, m := range msgs {
		if m.Role != "tool" {
			flush()
			out = append(out, m)
			continue
		}
		if len(m.Blocks) > 0 {
			texts := make([]string, 0, len(m.Blocks))
			for _, b := range m.Blocks {
				if b.Type == "text" {
					texts = append(texts, b.Text)
					continue
				}
				texts = append(texts, "[image: in the next user message]")
				images = append(images, chat.TextBlock(fmt.Sprintf("[image from the output of tool call %s]", m.ToolCallID)), b)
			}
			m.Content, m.Blocks = strings.Join(texts, "\n"), nil
		}
		out = append(out, m)
	}
	flush()
	return out
}

// keepToolImages replaces each image that is not sent with the marker. The
// newest are kept: a client sends its whole history every time.
func keepToolImages(msgs []chat.Message, sees bool) {
	count, total := 0, int64(0)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "tool" {
			continue
		}
		for j := len(msgs[i].Blocks) - 1; j >= 0; j-- {
			b := &msgs[i].Blocks[j]
			if b.Type != "image_url" {
				continue
			}
			url, size := "", int64(0)
			if sees && count < maxToolImages {
				url, size = inlineImage(b.ImageURL.URL)
			}
			if url == "" || total+size > config.DefaultMediaInlineMaxBytesTotal {
				*b = chat.TextBlock(imageOmitted)
				continue
			}
			count, total = count+1, total+size
			*b = chat.ImageBlock(url)
		}
	}
}

// inlineImage is a data: URL of an image providers take, with the type its
// bytes have, and its size; "" for anything else.
func inlineImage(url string) (string, int64) {
	head, payload, ok := strings.Cut(url, ",")
	if !ok || !strings.HasPrefix(head, "data:") || !strings.HasSuffix(head, ";base64") ||
		int64(base64.StdEncoding.DecodedLen(len(payload))) > config.DefaultMediaInlineMaxBytes+2 {
		return "", 0
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || int64(len(data)) > config.DefaultMediaInlineMaxBytes {
		return "", 0
	}
	mime, ok := dispatcher.DetectInlineMIME(data)
	if !ok {
		return "", 0
	}
	return chat.BuildDataURL(mime, data), int64(len(data))
}
