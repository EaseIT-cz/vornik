---
sources:
    - path: docs/operator/cost-and-caching.md
      sha256: 891687931d058086a479cb83e572bd77cc713b8bea229c58b78622f73c2f926e
---
# Cost and Caching

vornik routes a lot of traffic to language-model providers, and that traffic
is the single biggest line item in most deployments. This guide covers the
controls that keep that cost predictable: hard per-project spend caps, dynamic
per-role tool budgets, an effective-cost-per-success signal, prompt caching, an
embedding cache, memory consolidation tiers, per-project API keys, and rate
limits.

Most of the settings here live in your daemon config
(`~/.config/vornik/config.yaml`); spend caps are set per project. See
[Configuration reference](../reference/configuration.md) for the full list of
keys and defaults.

---

## Prompt caching

Every agent turn sends the system prompt, the tool descriptions and the whole
conversation again. Provider-native prompt caching lets the model reuse the
part it has already seen instead of processing it at full price.

Some providers cache only the part a request marks. The setting below makes
vornik mark it. Others cache by themselves, with or without the setting.

| Provider | Caching | What the setting adds |
|---|---|---|
| Claude, with a subscription or an Anthropic API key | marked | the system prompt and the conversation are cached |
| AWS Bedrock, Claude | marked | the system prompt and the conversation are cached |
| AWS Bedrock, Amazon Nova | marked | the system prompt is cached |
| AWS Bedrock, newer models such as Amazon Ergo, GLM 5.3 and Kimi K3 | automatic | nothing |
| OpenRouter, Claude and some Qwen models | marked | the system prompt and the conversation are cached |
| OpenRouter, any model | automatic for most vendors | a session id that keeps a role's requests on one upstream provider |
| Google Vertex (Gemini), Ollama, Ollama Cloud | automatic | nothing |
| OpenAI-compatible HTTP endpoints, named ones included | depends on the server; OpenAI, vLLM and llama.cpp are automatic | a cache key, which OpenAI uses for routing |
| Claude CLI, Codex CLI | managed by the CLI | nothing |

Older Bedrock models, such as GLM 5, Kimi K2.5, Qwen3 and DeepSeek, list no
caching in their AWS model cards. The Qwen models marked on OpenRouter are
`qwen3-max`, `qwen-plus`, `qwen3.6-plus`, `qwen3-coder-plus` and
`qwen3-coder-flash`. To get OpenRouter's caching, configure the `openrouter`
provider, not a generic HTTP endpoint.

```yaml
chat:
  # Off by default. Recommended value: "auto".
  #   "auto" - cache the system prompt and the conversation automatically.
  prompt_cache_mode: "auto"
```

The old value `prefix` still loads and means `auto`.

It is safe to turn on globally: a provider that takes no marks is sent none.
Writing to the cache on Claude, or on Qwen through OpenRouter, costs 1.25 times
the normal input price and reading costs less than the normal price, so the
saving comes from repeated turns. Turning the setting off does not stop a
provider that caches by itself.

One request to the chat API can switch caching off for itself with
`"cache_strategy": {"mode": "off"}`.

!!! note "Provider caches have a short lifetime"
    Many providers hold a cached prefix for only a few minutes between hits. A
    project that runs only occasionally (for example, an autonomy loop that
    ticks every half hour) may let the cache expire between turns and see
    little or no saving. Busy, frequently-running projects benefit the most.

### Using an Anthropic API key

Give the key to the `anthropic` provider. The same key on the `http` provider
gets no caching, because Anthropic caches on its native API only.

```yaml
chat:
  provider: router
  prompt_cache_mode: "auto"
  router:
    anthropic:
      enabled: true
      api_key: "${ANTHROPIC_API_KEY}"   # keep the value in ~/.config/vornik/secrets/
      model: claude-opus-5-6
```

Restart the daemon to apply it. Models whose name starts with `claude-` then
use the key. If a Claude subscription is also enabled, it keeps them; to use
the key instead, add `{ prefix: "claude-", kind: "anthropic" }` under
`chat.router.routes`.

### Seeing the effect

The spend dashboard at `/ui/spend` shows a cache hit ratio for each API key and
for each role and model: the share of all input that was read from the cache.
Under the total it shows what caching saved, after the extra price of cache
writes, or what it cost if too little was read back. If a
ratio stays at zero, caching isn't helping there — usually
because the backend doesn't support it, the project runs too infrequently, or
your provider plan doesn't include cache capacity for large prompts.

---

## Embedding cache

When [memory and RAG](../features/memory-rag.md) ingests content, it asks an
embedding model to turn text into vectors. Identical text produces identical
vectors, so the embedding cache stores them and serves repeats locally instead
of paying for the same embedding twice.

```yaml
memory:
  embedding_cache_enabled: true   # default: false
```

Things to know:

- The cache is keyed on both the text and the embedding model. If you change
  `memory.embedding_model`, the previously cached vectors no longer match and
  the next ingest pass re-embeds under the new model.
- The cache stores 1024-dimension vectors, as memory does. See
  [Choosing an embedding model](../features/memory-rag.md#choosing-an-embedding-model).

---

## Memory consolidation tiers

vornik periodically summarizes each project's memory into a short "gist" so
agents can orient quickly without re-reading everything. There are two tiers,
and they have very different cost profiles.

- **Tier 1 — keyword gist (LLM-free).** A fast term-frequency pass over each
  project's memory. It runs by default, costs no LLM tokens, and is cheap
  enough to leave alone.
- **Tier 2 — narrative gist (LLM-driven).** A short natural-language summary
  written on top of the keyword gist. This one calls a model, so it is
  off by default and opt-in.

```yaml
memory:
  # Tier 1 (keyword) - on by default.
  consolidate_interval_seconds: 600

  # Tier 2 (narrative) - opt in once Tier 1 has run for a few days.
  llm_consolidate_enabled: true
  llm_consolidate_interval_seconds: 3600
  llm_consolidate_model: "openai.gpt-oss-20b-1:0"
```

Keep the narrative model small. The narratives are short summaries, not deep
analysis, so a compact open-weight model produces results indistinguishable
from a large one at a fraction of the cost. Picking a large model here is a
common way to run up an unexpected bill.

You can read the latest gist for a project from the CLI:

```bash
vornikctl memory gist <project-id>
```

---

## Recall reranking (quality vs. latency)

By default, memory recall ranks results by merging a vector search and a
keyword search, without a model call. An optional **LLM reranker** scores the
top candidates by relevance. **Scored sufficiency** needs it: it searches again,
wider, until enough hits are relevant.

```yaml
memory:
  reranker:
    enabled: true                    # default false
    model: "openai.gpt-oss-20b-1:0"  # keep it small and fast
    max_candidates: 20               # how many hits the model scores
    timeout_seconds: 8               # degrade to the fast ranking past this
  sufficiency:
    enabled: true                    # widen-and-retry; only active with the reranker
    min_high_rel: 3
    score_floor: 0.6
    max_rounds: 2
```

Set `memory.search_candidates_per_arm` (default 20, at most 200) higher
together with `sufficiency`. At 20, a further round of a vector and keyword
search has no new candidates: it costs no model call and finds nothing more.
Values above 20 can change which notes a search returns, and make it slower.

!!! warning "Reranking adds seconds"
    The reranker is **one extra model call per recall**, a few seconds even on
    a small model. It runs in two places: the memory hint a `delegate` returns,
    and a companion `recall` that asks for `sufficient: true`. The agent's
    `memory_search` tool and a plain `recall` never pay for it. A call that
    exceeds `timeout_seconds` falls back to the fast ranking, and no result is
    dropped. Keep `model` small; lower `max_candidates` or set
    `enabled: false` if recalls become slow.

Without the reranker, a vector and keyword search gives no hint before a
delegation. `memory.recall_hint_without_reranker` (default `false`) allows one
for notes that rank high in both searches and share the words of the prompt. In
a test it was wrong for 3 of 16 unrelated prompts.

---

## Per-project API keys

API keys let you attribute traffic — and therefore cost — to the right
project, and contain a key that leaks or misbehaves without disrupting
everything else.

Each key is minted for a specific project. The bound project is the
authoritative target for cost accounting, so spend always lands on the right
ledger regardless of how the caller is configured.

```bash
# Mint a key (the secret is shown once - capture it immediately)
vornikctl key create --project personal-assistant --name "ha-loop" --expires 90d

# Mint a key with no expiry
vornikctl key create --project personal-assistant --name "scripts"

# List active keys (secrets are never shown again)
vornikctl key list --project personal-assistant

# Rotate (issue a new secret, revoke the old key)
vornikctl key rotate <key-id> --project personal-assistant

# Revoke
vornikctl key revoke <key-id> --project personal-assistant
```

`--expires` accepts a timestamp or a duration such as `30d`, `6m`, or `1y`.

!!! warning "The secret is shown only once"
    `vornikctl key create` and `vornikctl key rotate` print the raw secret a
    single time. vornik stores only a hash, so it cannot show it again. Save
    it to your secret store right away.

Rotation issues a fresh secret and revokes the old one immediately. Any client
still using the old key starts getting `401 Unauthorized` within seconds, so
coordinate rotation with whoever consumes the key.

For more on enabling and operating authentication, see
[Authentication](../features/auth.md).

---

## Rate limits

Rate limits protect both your budget and your upstream provider quotas. They
operate at several independent layers, so you can put a ceiling exactly where
you need one.

- **Per API key.** A token-bucket limit attached to a single key. Useful for
  containing a runaway integration without revoking its key. Off unless you
  set it.
- **Per IP.** A backstop that sits in front of authentication so an
  unauthenticated flood never reaches the rest of the system.
- **Per LLM route.** An in-process queue for each model backend that smooths
  autonomy bursts instead of forwarding them upstream as provider errors.
- **Per project.** A cap on how many tasks a project can create per minute and
  per hour, shared across all the ways tasks get created.

The per-IP backstop is configured on the daemon:

```yaml
api:
  rate_limit:
    per_ip:
      rps: 20
      burst: 40

server:
  real_ip:
    enabled: true
    trusted_proxies:
      - "10.0.0.0/8"
      - "127.0.0.1/32"
```

Notes:

- Setting either `rps` or `burst` to `0` disables the per-IP layer entirely —
  both must be non-zero for it to enforce anything.
- The limiter keys on the client IP vetted by the real-IP middleware, which is
  configured under `server.real_ip`, not under the limiter. If vornik sits
  behind a reverse proxy, tunnel, or load balancer, set
  `server.real_ip.enabled: true` and list the proxy's address ranges in
  `server.real_ip.trusted_proxies`. With the block off (the default) every
  request is keyed on the direct connection. Behind a proxy that means all
  requests share the proxy's address, so the per-IP limiter cannot tell
  clients apart.
- The old `api.rate_limit.per_ip.trusted_proxies` key still works as a
  fallback when `server.real_ip.trusted_proxies` is empty; the daemon then
  logs a one-time startup warning naming it deprecated. Use
  `server.real_ip` for new configuration.

The per-project task-creation limiter warns as you approach the cap (logged
and surfaced in the UI) and only blocks once you exceed it, so you get a heads
up before requests start failing.

---

## Where a cost figure comes from

Every call's cost has one of three sources. The spend page shows the total of
each under **Total spend**.

| Source | Meaning |
|--------|---------|
| charged by provider | the cost the provider sent with its reply; today OpenRouter does |
| calculated | tokens × the model's price in `pricing.yaml` |
| self-hosted | the same calculation for a model you run yourself; nobody bills for it |

Spend and caps count the provider's cost when there is one and the calculated
cost otherwise. Vornik stores both, and the spend page compares them per model: a
steady difference means the price in `pricing.yaml` is wrong. With your own
vendor key on OpenRouter, the cost is OpenRouter's fee plus the vendor's charge
when the reply gives both; otherwise it is calculated.

A model counts as self-hosted when it answers from the same machine or a private
IP address. Set `notional: true` on its `pricing.yaml` entry when your own server
has a public address or a host name, and `notional: false` when a local relay
passes calls to a paid provider. A subscription's calls count as calculated.
Calls recorded before 2027.1.0 show as "not recorded".

A model server you name yourself (`chat.router.endpoints`) can answer with
another model name than your role uses, for example when its route has
`strip_prefix`. An agent step is priced by the role's name and the daemon's own
calls by the name in the reply. If that server charges, give both names a price.

---

## Hard spend caps

The strongest cost control is a per-project USD cap. Caps are set in the
**project** configuration (not the daemon config) under a `budget` block, with
separate soft and hard limits on daily and monthly spend:

```yaml
budget:
  daily_soft_usd: 15.0
  daily_hard_usd: 25.0
  monthly_hard_usd: 400.0
  timezone: "Europe/Prague"     # when the daily/monthly windows reset
```

- A **soft** cap is advisory: tasks keep running, but vornik logs the breach and
  raises an operator alert.
- A **hard** cap is enforced: once the project's committed plus in-flight spend
  would exceed it, new tasks are **refused with `429 BUDGET_EXCEEDED`**. The cap
  is enforced identically across every way a task can be created — the API, the
  dispatcher, and autonomy — so a project can't slip past it through a side door.
- A task that exists already does not start another step over a hard cap, also
  after a retry or an approval. It **waits for you** in the Inbox: raise the cap,
  or wait for the next day or month, and choose Resume; it then runs again from its first
  step. "Abandon" cancels it.
- **Not stopped by a hard cap:** your conversation with the assistant, and programs that
  call a model through Vornik's OpenAI-compatible address with a project's key. Their
  cost counts towards the cap, so it stops new tasks, but the calls go on. To stop
  such a program, revoke its key.
- Also not stopped: what Vornik learns from a finished task, the second opinion on an
  action in chat, a diagnosis, and a reminder written as text. Since 2027.1.1 their cost
  is recorded and counts towards the cap. So does the call in which autonomy decides
  what to do next, which a hard cap does stop. A project can reach its cap sooner than before.
- A call whose answer Vornik could not use is paid too, so it is recorded and counts. A fix-it chat about
  one project counts towards that project's cap since 2027.1.1. Some calls
  belong to no project and count towards no cap: setting up a project, a fix-it chat about the
  whole installation, the
  check that a model answers, help with a connection of the whole installation, and
  `vornikctl`'s rewrite of a shared record in an erasure. An administrator sees them on the spend page.
- An agent that sees the cap coming in the middle of a step stops there. The step
  counts as failed, not as done.

A zero on any dimension means "no cap" for that dimension. Set the `timezone` to
your billing locale so daily and monthly windows reset when you expect. Caps are
editable from the project's config page in the UI.

---

## Dynamic per-role tool budgets

Each role runs with a ceiling on how many tool-calling iterations a task may use.
Dynamic tool budgets scale that ceiling by the **complexity** of the task, so a
trivial task doesn't get the same loop budget as an open-ended one:

```yaml
tool_budget:
  enabled: true              # default false → roles use their static budget unchanged
  max_factor: 2.0            # hard ceiling on any scale factor
  autonomy_max_factor: 1.5   # tighter ceiling for unattended tasks
  min_step_timeout_seconds: 300
```

When enabled, the role's configured budget is treated as the **`complex` (1.0×)**
anchor, and the planner's complexity verdict scales it:

| Tier | Factor |
|------|--------|
| `trivial` | 0.25× |
| `standard` | 0.5× |
| `complex` | 1.0× |
| `open_ended` | 2.0× |

Two safety properties worth knowing: an absent or unrecognised verdict resolves
to **1.0×** (never a silent downscale — only an explicit `trivial`/`standard`
verdict reduces the budget), and the same factor scales the coupled step timeout.
The optional learned-budget signal from the [instinct layer](../features/instinct.md)
is **advisory and off by default** — it never changes a budget on its own.

!!! note "Recalibration when you first enable it"
    `standard` was previously the 1.0× reference; it is now 0.5×. Turning the
    feature on therefore *halves* the budget for tasks the planner rates
    `standard`. That's intended (most tasks are small), but expect the change in
    behaviour the first time you enable it.

---

## Effective cost per success

Raw spend doesn't tell you whether money is being *wasted* — a workflow that
fails half its runs costs far more per useful result than its sticker price.
vornik tracks an **effective cost per success** (cost divided by successful
outcomes) per role and model, and surfaces a drift ratio that compares the last
24 hours to a 7-day baseline.

The spend dashboard at `/ui/spend` shows the drift ratio as a coloured badge per
role/model (green below 1, amber 1–2, red above 2), and the project detail page
carries a 24-hour cost-per-success summary. A drift monitor can also alert when
the ratio crosses a threshold — see the `effective_cost.*` keys in the
[Configuration reference](../reference/configuration.md).

---

## Where to go next

- [Storage and retention](storage-and-retention.md) — keep historical cost and
  task data from growing without bound.
- [Workflows and LLM controls](workflows-and-llm-controls.md) — choose which
  models run where.
- [Configuration reference](../reference/configuration.md) — every key and its
  default.
