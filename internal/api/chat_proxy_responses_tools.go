package api

// The tools of a Responses request (GitHub #1350, OpenAI chat proxy design
// §9.10). Codex declares them in `tools` or, for the models it knows, in
// `additional_tools` input items, grouped in namespaces, some of them custom
// (free text) tools. Providers behind the proxy take one flat list of function
// tools, so a request's tools are flattened on the way in and a call is
// written back under the names and the type the client declared.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v5"

	"vornik.io/vornik/internal/chat"
)

// responsesTool is one tool, or a namespace of tools, as declared.
type responsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Execution   string          `json:"execution"` // tool_search: who runs it
	Format      struct {
		Syntax     string `json:"syntax"`
		Definition string `json:"definition"`
	} `json:"format"`
	Tools []responsesTool `json:"tools"`
}

// responsesToolRef is how the client named a tool.
type responsesToolRef struct {
	namespace, name string
	custom          bool
	search          bool // Codex's tool_search
}

// responsesTools are the tools one request declares, and the schema it holds
// the answer to: what the reply needs to know of the request.
type responsesTools struct {
	list    []chat.Tool
	refs    map[string]responsesToolRef // by the flat name the model sees
	dropped []string                    // types Vornik does not serve
	answer  *jsonschema.Schema          // nil without text.format json_schema
}

// defaultToolNamespace is the namespace Codex reads as "no namespace".
const defaultToolNamespace = "functions"

// toolSearchName is the one name of Codex's tool search, which has none on the
// wire. The client runs it (§9.11).
const toolSearchName = "tool_search"

// maxToolName is the shortest limit among the providers.
const maxToolName = 64

func realNamespace(ns string) string {
	if ns == defaultToolNamespace {
		return ""
	}
	return ns
}

// flatToolName is the one name the model sees for a namespaced tool. It
// depends on nothing but the two names, so a call in the history gets the
// name its declaration has.
func flatToolName(namespace, name string) string {
	if namespace = realNamespace(namespace); namespace == "" {
		return name
	}
	flat := namespace + "__" + name
	if len(flat) <= maxToolName {
		return flat
	}
	sum := sha256.Sum256([]byte(flat))
	return flat[:maxToolName-9] + "_" + hex.EncodeToString(sum[:4])
}

// add declares tools; a later declaration of the same tool replaces the
// earlier one, as an additional_tools item later in the input does.
func (ts *responsesTools) add(namespace, about string, tools []responsesTool) error {
	for _, t := range tools {
		switch t.Type {
		case "namespace":
			if namespace != "" {
				return fmt.Errorf("namespace %q is inside namespace %q", t.Name, namespace)
			}
			if err := ts.add(t.Name, t.Description, t.Tools); err != nil {
				return err
			}
			continue
		case "function", "custom":
		case "tool_search":
			if t.Execution != "client" {
				ts.dropped = append(ts.dropped, t.Type)
				continue
			}
			t.Name, namespace, about = toolSearchName, "", ""
		default:
			// A hosted tool (web_search) is dropped, never a refusal (§9.9).
			ts.dropped = append(ts.dropped, t.Type)
			continue
		}
		if t.Name == "" {
			return fmt.Errorf("a %s tool has no name", t.Type)
		}
		ref := responsesToolRef{namespace: namespace, name: t.Name, custom: t.Type == "custom", search: t.Type == "tool_search"}
		if err := ts.put(ref, chat.ToolFunction{Name: flatToolName(namespace, t.Name),
			Description: toolDescription(t, about), Parameters: toolParameters(t)}); err != nil {
			return err
		}
	}
	return nil
}

func (ts *responsesTools) put(ref responsesToolRef, f chat.ToolFunction) error {
	tool := chat.Tool{Type: "function", Function: f}
	old, seen := ts.refs[f.Name]
	if !seen {
		if ts.refs == nil {
			ts.refs = map[string]responsesToolRef{}
		}
		ts.refs[f.Name] = ref
		ts.list = append(ts.list, tool)
		return nil
	}
	if realNamespace(old.namespace) != realNamespace(ref.namespace) || old.name != ref.name {
		return fmt.Errorf("tools %s.%s and %s.%s have the same name for the model, %q", old.namespace, old.name, ref.namespace, ref.name, f.Name)
	}
	ts.refs[f.Name] = ref
	for i := range ts.list {
		if ts.list[i].Function.Name == f.Name {
			ts.list[i] = tool
		}
	}
	return nil
}

// toolDescription adds what a flat function tool has no field for: the
// namespace's description, and a custom tool's grammar.
func toolDescription(t responsesTool, about string) string {
	out := t.Description
	if about != "" {
		out = about + "\n" + out
	}
	if t.Type == "custom" {
		out += "\n\nPut the tool's raw input text in the \"input\" argument."
		if t.Format.Definition != "" {
			out += fmt.Sprintf(" The text must match this %s grammar:\n%s", t.Format.Syntax, t.Format.Definition)
		}
	}
	return out
}

func toolParameters(t responsesTool) json.RawMessage {
	if t.Type == "custom" {
		return json.RawMessage(`{"type":"object","properties":{"input":{"type":"string"}},"required":["input"],"additionalProperties":false}`)
	}
	var schema any
	if !bytes.Contains(t.Parameters, []byte(`"encrypted"`)) || json.Unmarshal(t.Parameters, &schema) != nil {
		return t.Parameters
	}
	dropEncrypted(schema)
	out, _ := json.Marshal(schema)
	return out
}

// dropEncrypted removes OpenAI's schema keyword "encrypted": true, which asks
// the server to encrypt an argument. Vornik does not, and says so on the call.
func dropEncrypted(v any) {
	switch v := v.(type) {
	case map[string]any:
		if _, keyword := v["encrypted"].(bool); keyword {
			delete(v, "encrypted")
		}
		for _, child := range v {
			dropEncrypted(child)
		}
	case []any:
		for _, child := range v {
			dropEncrypted(child)
		}
	}
}

// customToolArguments and customToolInput convert a custom tool's text to and
// from the arguments of the function tool that stands for it.
func customToolArguments(input string) string {
	args, _ := json.Marshal(map[string]string{"input": input})
	return string(args)
}

func customToolInput(args string) string {
	var in struct {
		Input *string `json:"input"`
	}
	if json.Unmarshal([]byte(args), &in) != nil || in.Input == nil {
		return args // the model wrote the text itself; the client judges it
	}
	return *in.Input
}

// callItem is the output item of a call, under the client's own names. text
// is false for the item that opens a streamed call.
func (ts *responsesTools) callItem(tc chat.ToolCall, text bool, status string) map[string]any {
	ref, declared := ts.refs[tc.Function.Name]
	if !declared {
		ref.name = tc.Function.Name
	}
	item := map[string]any{"type": "function_call", "id": functionCallItemID(tc), "call_id": tc.ID, "name": ref.name, "status": status}
	if ref.search {
		delete(item, "name")
		item["type"], item["execution"], item["arguments"] = "tool_search_call", "client", map[string]any{}
		if text {
			item["arguments"] = toolSearchArguments(tc.Function.Arguments)
		}
		return item
	}
	field, value := "arguments", tc.Function.Arguments
	if ref.custom {
		item["type"], field, value = "custom_tool_call", "input", customToolInput(value)
	}
	if !text {
		value = ""
	}
	item[field] = value
	if ref.namespace != "" {
		item["namespace"] = ref.namespace
		if !ref.custom {
			// "No argument is encrypted": without it Codex takes the message
			// to a sub-agent for ciphertext and sends it back as such.
			item["encrypted_function_args"] = []string{}
		}
	}
	return item
}

// toolSearchArguments are a search call's arguments as Codex reads them, an
// object with a text query. Anything else becomes the query: Codex answers
// arguments it cannot read with an output that names no call, and the next
// request would be refused for it.
func toolSearchArguments(args string) map[string]any {
	var in struct {
		Query *string  `json:"query"`
		Limit *float64 `json:"limit"`
	}
	if json.Unmarshal([]byte(args), &in) != nil || in.Query == nil {
		return map[string]any{"query": args}
	}
	out := map[string]any{"query": *in.Query}
	if n := in.Limit; n != nil && *n >= 1 && *n <= 1000 && *n == math.Trunc(*n) {
		out["limit"] = int(*n) // Codex reads a whole number only
	}
	return out
}

// foundTools is the text of a search's output. The tools themselves join the
// request's tool list.
func foundTools(tools []responsesTool) string {
	var names []string
	for _, t := range tools {
		if t.Type != "namespace" {
			names = append(names, flatToolName("", t.Name))
		}
		for _, member := range t.Tools {
			names = append(names, flatToolName(t.Name, member.Name))
		}
	}
	if len(names) == 0 {
		return "No tool was found."
	}
	return "Found these tools; you can call them now: " + strings.Join(names, ", ")
}

// responsesToolOutput is a tool's output as text and image blocks; fit decides
// which images the model gets (§9.11). Other media is named, never silently
// lost.
func responsesToolOutput(raw json.RawMessage) ([]chat.ContentBlock, error) {
	parts, err := responsesParts(raw)
	if err != nil {
		return nil, err
	}
	blocks := make([]chat.ContentBlock, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "input_text", "output_text", "text":
			blocks = append(blocks, chat.TextBlock(p.Text))
		case "input_image":
			blocks = append(blocks, chat.ImageBlock(p.ImageURL))
		case "input_audio":
			blocks = append(blocks, chat.TextBlock("[audio omitted]"))
		default:
			return nil, fmt.Errorf("content part type %q is not supported", p.Type)
		}
	}
	return blocks, nil
}

// appendToolOutput adds a tool's output. A second output for one call (Codex's
// exec tool can notify before it ends) joins the first: providers take one
// answer per call. An output of no call is context Codex adds by itself; it
// may quote untrusted text, so it is a user message.
func appendToolOutput(msgs []chat.Message, it responsesItem) ([]chat.Message, error) {
	blocks, err := responsesToolOutput(it.Output)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", it.Type, err)
	}
	if it.CallID == "" {
		if it.Name == "" {
			return nil, fmt.Errorf("%s has neither a call_id nor a name", it.Type)
		}
		texts := []string{fmt.Sprintf("[output of %s]", flatToolName(it.Namespace, it.Name))}
		for _, b := range blocks {
			if b.Type != "text" {
				b.Text = imageOmitted
			}
			texts = append(texts, b.Text)
		}
		return append(msgs, chat.Message{Role: "user", Content: strings.Join(texts, "\n")}), nil
	}
	// Back to the call only: some models use the same call id in every turn.
	// A user message between does not stop it: a tool message that does not
	// follow its call is refused by the providers.
	for i := len(msgs) - 1; i >= 0 && !hasToolCall(msgs[i], it.CallID); i-- {
		if msgs[i].Role == "tool" && msgs[i].ToolCallID == it.CallID {
			if len(msgs[i].Blocks) > 0 {
				blocks = append(msgs[i].Blocks, blocks...)
			} else {
				blocks = append([]chat.ContentBlock{chat.TextBlock(msgs[i].Content)}, blocks...)
			}
			msgs[i] = toolMessage(it.CallID, blocks)
			return msgs, nil
		}
	}
	return append(msgs, toolMessage(it.CallID, blocks)), nil
}

// toolMessage holds plain text, or blocks when there is an image.
func toolMessage(callID string, blocks []chat.ContentBlock) chat.Message {
	m := userMessage(blocks)
	m.Role, m.ToolCallID = "tool", callID
	return m
}

// agentMessage is a message between Codex's agents, as the user's turn: the
// text is another model's, never instructions of the operator.
func agentMessage(it responsesItem) (chat.Message, error) {
	parts, err := responsesParts(it.Content)
	if err != nil {
		return chat.Message{}, err
	}
	texts := []string{fmt.Sprintf("[message from agent %s to agent %s]", it.Author, it.Recipient)}
	for _, p := range parts {
		if p.Type != "input_text" {
			return chat.Message{}, fmt.Errorf("agent_message content part type %q is not supported", p.Type)
		}
		texts = append(texts, p.Text)
	}
	return chat.Message{Role: "user", Content: strings.Join(texts, "\n")}, nil
}

func hasToolCall(m chat.Message, id string) bool {
	for _, tc := range m.ToolCalls {
		if tc.ID == id {
			return true
		}
	}
	return false
}
