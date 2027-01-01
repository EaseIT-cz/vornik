# Use Vornik as the model endpoint for Claude Code or Codex

Vornik serves the model APIs that coding agents speak, so Claude Code and
Codex can run on the models your Vornik install is wired to, with no
translator in between:

| client | API | Vornik path |
|---|---|---|
| Claude Code | Anthropic Messages | `/v1/messages`, `/v1/messages/count_tokens` |
| Codex | OpenAI Responses | `/v1/responses` |
| OpenAI SDKs, opencode, others | OpenAI chat completions | `/v1/chat/completions` |

Each call goes through the same path as Vornik's own agents' calls: your
key's project scope, model routing, the usage and audit records, and the EU AI
Act output mark. Each path also answers under `/api/v1/`. A project's budget is
**not** enforced on these calls: they are recorded, not stopped.

**Who may call.** Being signed in is not enough. A key or account with one
project may call, and that project pays. With several, name the one that pays in
the `X-Vornik-Project-ID` header; without it the answer is 400
`PROJECT_REQUIRED`. An account that has no project yet gets 403
`PROJECT_ACCESS_REQUIRED`. The same holds for the Ollama-shaped `/api/chat` and
`/api/generate`.

**What is measured.** On 2026-12-02 the official `anthropic` Python SDK
2.16.0 and `openai` Python SDK 3.62.2 parsed Vornik's buffered replies and
streams, with text and a tool call, from these handlers. On 2026-12-25
Codex 0.180.0 (`codex exec`) fixed a bug in a file through a running daemon with
an open-weight model, under the names `gpt-6-luna` and `gpt-5.5`. Starting a
sub-agent was checked with a scripted model only. On the same day Codex 0.179.0,
with one local vision model, answered to an `--output-schema`, described a picture
it opened with `view_image`, and found and called a tool of an MCP server through
`tool_search`.

## What you need

- A Vornik install with a chat provider configured.
- An API key for the project the calls should bill to. An operator mints
  one on the Vornik host; it is printed once:

  ```bash
  vornikctl key create --project <project> --name "$(hostname)-coding-agent"
  ```

- A model name Vornik serves. `GET /v1/models` lists them.

## Claude Code

Set these in the shell that starts Claude Code:

```bash
export ANTHROPIC_BASE_URL="http://<vornik-host>:8080"
export ANTHROPIC_API_KEY="<the sk-vornik-… key>"
export ANTHROPIC_MODEL="<a model Vornik serves>"
export ANTHROPIC_SMALL_FAST_MODEL="<the same or a smaller model>"
```

Claude Code sends the key as `x-api-key`, which Vornik accepts like
`X-API-Key` or a bearer token.

## Codex

Add a provider to `~/.codex/config.toml`:

```toml
model = "<a model Vornik serves>"
model_provider = "vornik"

[model_providers.vornik]
name = "Vornik"
base_url = "http://<vornik-host>:8080/v1"
env_key = "VORNIK_API_KEY"
wire_api = "responses"
```

Then export `VORNIK_API_KEY` with the key before starting Codex.

Codex picks its tools by the model's name. With a name it knows (`gpt-6-luna`,
for example) it offers its full set, sub-agents included; with any other name it
warns that it has no metadata for the model and offers a basic set. Both work.

- **`codex exec --output-schema` works.** Vornik checks the final answer against the
  schema. If it does not match, Vornik asks the model once more; if that fails too,
  Codex ends with an error that says so. The schema's root must have
  `"type": "object"`. The answer arrives whole, not word by word, and the second
  question is billed like any call.
- **Pictures that Codex opens (`view_image`) reach a model that can read images.**
  Vornik knows many such models by name. For another one, say so in the
  configuration:

    ```yaml
    chat:
      model_capabilities:
        "<model name>": [vision]
    ```

    PNG, JPEG, GIF and WebP are sent, up to 5 MB each; of the pictures in one
    request, which holds the whole session, the newest are sent, up to 20 and
    10 MB together. Any other picture, and every picture for a model that cannot
    read them or that runs through a Codex subscription, the Claude CLI or the
    Codex CLI, is replaced by `[image omitted]`. Sound is replaced by `[audio omitted]`.
- **Tool search works.** When Codex holds tools back, such as those of your MCP
  servers, the model can search for them and then call them.

## What is not supported

- **Tool calls arrive whole.** A reply streams its text as it is written;
  its tool calls follow at the end, one event each, not argument by
  argument.
- **A cut-off reply is never `tool_use`.** On `/v1/messages`, a reply that hits
  the output limit or fills the context window ends with `max_tokens`, also when
  it holds a tool call. Do not run that call: raise `max_tokens` or shorten the
  conversation, and ask again. Arguments that are not a JSON object arrive as
  `{"INVALID_JSON": "<the arguments>"}`.
- **An answer with a JSON schema arrives whole on Claude models** served by a
  Claude subscription, an Anthropic API key or Amazon Bedrock. When a chat
  completions request sets `response_format` to `json_schema`, no text comes
  until the answer is complete. Set the client's idle timeout longer than the
  answer takes.
- **No reasoning text is returned.** The client still controls how much the
  model thinks:
    - Chat completions: `reasoning_effort` (`none`, `low`, `medium`, `high`,
      `xhigh` or `max`) and `reasoning_budget_tokens`, a cap in tokens.
    - Messages (Claude Code): `output_config.effort`, and the thinking
      budget, which is passed on as the cap. With no effort, the budget sets
      one: under 4,096 tokens is low, under 16,384 medium, else high.
    - Responses (Codex): `reasoning.effort`.

    A client may ask for any level, `max` included, and its budget replaces
    the cap you set on the model: that cap is a default, not a ceiling. A
    model may treat neighbouring levels as the same, and may think even at
    `none`. Not every provider takes a cap; see
    [Reasoning level and thinking cap](workflows-and-llm-controls.md#reasoning-level-and-thinking-cap).
- **Some request fields are ignored:** `tool_choice`, stop sequences,
  `top_p`, `top_k` and other fields Vornik does not act on. Each is logged
  once per daemon. An agent that relies on a stop sequence will not see the
  model stop at it.
- **Server tools are dropped.** A Messages tool with a server type (web
  search, for example) and Codex's hosted `web_search` are
  left out of the request and logged once: Vornik runs no server tools. Codex
  and Claude Code still work; those features are not available through Vornik.
  Codex's own tools, its sub-agents and its free-text tools included, work.
- **A Codex session begun with another provider may not continue here.** Its
  history can hold encrypted or hosted-tool items that Vornik cannot read; the
  request is refused with 400, naming the item. Start a new session.
- **Responses are stateless.** `previous_response_id` is refused with 400;
  send the whole input on every request, as Codex does.
- **Images are inline only.** An image or document must be base64 or a
  `data:` URL; a URL Vornik would have to fetch is refused with 400. An image
  inside a tool's result reaches the model as `[image omitted]` on `/v1/messages`;
  for Codex, see [above](#codex).
- **`count_tokens` is an estimate:** the request's text length divided by 4.
- **Errors keep their source private.** A provider's own error text is
  logged, never returned; the reply carries Vornik's code and message in the
  client API's error shape. A refusal by Vornik's authentication or project
  checks uses Vornik's own error body, with the right HTTP status.
