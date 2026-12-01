---
workflowId: "answer"
displayName: "Answer"
description: "Reply directly, in a few sentences, to a short question or remark: a definition, a short explanation, a quick fact, a greeting. Do NOT route here when the request asks for a document, a file, a report, a plan, a page, or anything longer than a few paragraphs; those go to research, plan-and-write or deep-research."
version: "1.0"
author: "Vadim Grinco <vadim@grinco.eu>"
license: "Proprietary"
entrypoint: "answer"
maxStepVisits: 2
maxIterations: 6
# One agent step whose reply is the answer (GitHub #949). It runs on the
# writer, whose output contract requires a non-empty `message`: on the
# researcher (first version) the model obeyed its schema, which has no
# `message`, and returned no answer at all (clean VM, 2026-11-28). Every other
# candidate of the personal assistant produces a document, so a short
# question came back as "a roadmap has been produced". Design:
# installation-onboarding-guide-design.md, Amendment 2026-11-28 (#949).
maxWallClock: "15m"
steps:
  answer:
    type: "agent"
    role: "writer"
    on_success: "done"
    timeout: "10m"
    # Transport-shaped failures only, as vision does; attempts inherit the
    # executor defaults.
    retry:
      on: ["unclassified", "llm_call_failed", "container_start_failed", "container_wait_failed", "container_killed", "context_timeout"]
terminals:
  done:
    status: "COMPLETED"
---

## Prompts

### answer

Reply to the user's request yourself, now, in plain words. Your reply is
the whole result: write the answer itself, never a note about where the
answer is.

- Answer in the length the user asked for. When they did not say, use a
  few sentences. A greeting gets a short, friendly reply that says what you
  can help with.
- Answer from what you know. If the request needs current facts you cannot
  know (today's prices, a live status), say so in one sentence and suggest
  asking for research.
- Write no file.

Return exactly this shape, with your answer as the `message` text:

```json
{
  "writing": {"written": false, "reason": "answered in the reply"},
  "produced_files": [],
  "message": "A local-first AI agent orchestrator runs AI agents on your own machine and coordinates their work there. It keeps the data, the credentials and the results local, and calls a model provider only when you configure one. It queues tasks, runs each step in isolation and checks the results before they take effect."
}
```

That example answers "explain what a local-first AI agent orchestrator
is"; write the answer to the request you were given.
