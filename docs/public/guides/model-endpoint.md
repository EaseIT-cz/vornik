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
key's project scope, model routing, the budget, the usage and audit records,
and the EU AI Act output mark. Each path also answers under `/api/v1/`.

**What is measured.** On 2026-12-02 the official `anthropic` Python SDK
2.16.0 and `openai` Python SDK 3.62.2 parsed Vornik's buffered replies and
streams, with text and a tool call, from these handlers. A full Claude Code
or Codex session against a running daemon has not been measured yet.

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

## What is not supported

- **Tool calls arrive whole.** A reply streams its text as it is written;
  its tool calls follow at the end, one event each, not argument by
  argument.
- **No reasoning text is returned.** Claude Code's thinking budget and
  Codex's reasoning effort set the model's reasoning effort (a budget under
  4,096 tokens is low, under 16,384 medium, else high), but the reasoning
  itself is not sent back.
- **Some request fields are ignored:** `tool_choice`, stop sequences,
  `top_p`, `top_k` and other fields Vornik does not act on. Each is logged
  once per daemon. An agent that relies on a stop sequence will not see the
  model stop at it.
- **Server tools are dropped.** A Messages tool with a server type (web
  search, for example) and a Responses tool other than a function tool
  (Codex's sub-agent tools, hosted web search) are left out of the request
  and logged once: Vornik runs no server tools. Codex and Claude Code still
  work; those features are not available through Vornik.
- **Responses are stateless.** `previous_response_id` is refused with 400;
  send the whole input on every request, as Codex does.
- **Images are inline only.** An image or document must be base64 or a
  `data:` URL; a URL Vornik would have to fetch is refused with 400. An image
  inside a Messages tool result reaches the model as `[image omitted]`.
- **`count_tokens` is an estimate:** the request's text length divided by 4.
- **Errors keep their source private.** A provider's own error text is
  logged, never returned; the reply carries Vornik's code and message in the
  client API's error shape. A refusal by Vornik's authentication or project
  checks uses Vornik's own error body, with the right HTTP status.
