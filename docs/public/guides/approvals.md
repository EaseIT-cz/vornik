---
sources:
    - path: internal/ui/task_conversation.go
      sha256: 3a2beb6da5a77f7f384cecd9a8a32a65cc1e4972b61b0fa16dbb0c397dc1bec6
    - path: internal/registry/project.go
      sha256: 8d3cf94d246bd86e3eca067ceafc606c56c5c589f5d1c21be03504fdaecb7fa6
---
# Approvals & human-in-the-loop

vornik is built to run unattended, but you decide where a human has to step in.
There are three distinct gates: one inside a workflow, one at the point an
autonomous task is created, and one, off by default, before a task that has read
text from outside opens a pull or merge request. An agent can also stop and ask you a
question mid-run. All of them surface in the operator **Inbox**, except an approval step
inside a workflow: the task's own page says that it waits, and you approve it in the
task's live view.

## Approval steps in a workflow

A workflow can include an `approval` step. When an execution reaches it, the run
**pauses** and the task shows as *pending*: no agent runs, and
the workflow will not advance until you approve. It also won't auto-resume on a
daemon restart: an approval pause is deliberately a human decision.

To approve, open the task's live view (**Watch live**) and press **Resume** there, or
call `POST /api/v1/executions/<execution>/resume`. To reject, cancel the task. An approval step has no time limit: it waits until you decide.

A workflow can have several approval steps. Send the one you decided on in the body of
the call, `{"step_id": "review"}`. If the run waits at another step by then, the answer
is 409 and nothing is approved. Without `step_id`, the call approves whichever step waits, so a
repeated call can approve the next one. The live view always sends the step it shows.

A workflow can also come back to the same approval step. Add `waiting_since`, the time that the
live stream's `paused` event names: `{"step_id": "review", "waiting_since": "2027-01-01T08:00:00Z"}`.
If the step waits again since another time, the answer is 409. The live view sends the time too. Without `step_id`, the answer is 400.

**Resume** on the task's own page and `vornikctl task resume` do something else: they
end a pause. A task that you paused while it waited for an approval waits for it again.

Declare it like any other step:

```yaml
steps:
  build:
    type: agent
    role: engineer
    on_success: review
  review:
    type: approval        # pauses here until an operator approves
    on_success: deploy
  deploy:
    type: agent
    role: release
    on_success: done      # a terminal of this workflow
```

Use this to put a checkpoint before anything irreversible — a deploy, an
outbound send, a destructive change.

## Approval-gated autonomy

For [autonomous projects](autonomy.md), you can require that *every* task the
project creates for itself be approved before it runs. Set it on the project:

```yaml
autonomy:
  enabled: true
  requireApproval: true
```

Tasks then land in an awaiting-approval state instead of being queued. A
daemon-level watchdog cancels approvals left unanswered too long
(`autonomy.approval_timeout_hours`, default 96), so a forgotten task doesn't sit
forever.

A mission's further round of work on a draft pull or merge request waits in the same way when
somebody else pushed to that draft, or after three rounds (`missions.max_draft_rounds`):
see [Missions](missions.md#let-it-work-on-github-or-gitlab-issues).

## Pull requests that follow text from outside

A web page or an issue that a task has read may carry an attacker's instructions.
With `taint_lineage` set to `enforce`, such a task stops before it opens a pull or merge
request, or adds to a draft it works on, and asks you, with the outside sources listed. Only an administrator can allow
it; blocking it cancels the task. With `judge`, a second model decides first, and
you are asked only when it cannot tell. The default, `advisory`, marks the task and
holds nothing. What only a subtask has read counts when `include_subtasks` is on
(default off). How to set it, and what is not held:
[Missions](missions.md#who-approves-what-it-does) and the
[security model](../security-model.md).

The task is then *awaiting input*, not awaiting approval, so you find it among the
questions.

## Agents that stop to ask

Separately from approvals, an agent can reach a point where it needs a decision
or information from you — it emits a **checkpoint** and the task enters an
*awaiting-input* state. A decision checkpoint presents options as buttons; an
open question waits for your answer. Reply from the CLI:

```bash
vornikctl task answer <taskId> --project my-project \
    --checkpoint <checkpointId> --choice <optionId>
# or provide free-text:
vornikctl task answer <taskId> --project my-project \
    --checkpoint <checkpointId> --content "Use the staging bucket, not prod."
```

A task that has used up its own budget asks too. To raise it, give the new amount with
the answer: in the field beside the question, or with `--choice increase --budget-usd 5`.
It has to be higher than the budget now, and only an administrator can raise it. A task
of a project that has reached its [hard spend cap](cost-and-caching.md#hard-spend-caps)
asks whether to resume, once there is money again, or to cancel. It does not go on by
itself when the next day begins: somebody has to answer. This needs the agent image of
the same release. With an older image, a step whose budget runs out just as the model
answers counts as failed.

When a step fails, the agent asks what to do next, and one of the options is
**abort**. It ends the task as cancelled and nothing runs again. Text that you
add is kept as the reason. In Telegram, Slack or a companion you can also type
`abort`, or `abort: wrong month`. A task that waited for the aborted one is
cancelled too, unless its other subtasks all completed or its workflow accepts
partial results. A question has no time limit: the task waits until somebody answers.

You can also steer a running task with `vornikctl task directive`, pause/resume
it, or amend its brief — see the [vornikctl reference](../reference/vornikctl.md).
A paused run goes on at the step it stopped in; finished steps do not run again. A
task that waited for your answer or for its subtasks goes back to waiting. A new
brief starts the task over.

Every answer, directive, amendment and closure, and every approval, rejection, pause
and resume in the console or over the API, is recorded under the account or API key
that sent it. The approval of a workflow step names the step.
An approval or a rejection with a Telegram button is recorded under the
Telegram user. The `--author` flag adds a display label only. It is
stored as client-supplied and never replaces the recorded author.

## How you're notified

When a task needs you (approval or input), vornik pushes a steering
notification so it doesn't stall unseen (gated by
`steering_notifications_enabled`, default on):

- **Chat-originated tasks** notify the chat/DM that started them, so the prompt
  lands where you were already talking to vornik.
- **Ownerless tasks** — the autonomy loop's own tasks *and the routed
  sub-tasks they spawn* (which carry no originating chat) — are routed by
  **project**: the alert goes to the operators who have access to that task's
  project. On Telegram that's the users in `telegram.allowed_users` whose access
  covers the project (wildcard users plus users scoped to it) — so an
  `assistant` task alerts the assistant operators, a `family` task alerts the
  family operators. Configure the channel (and an optional catch-all fallback
  recipient for projects that resolve to nobody) under `steering_operator_alert`.

Every alert carries a deep link to the task so you can act on it in one tap.

## Acting on approvals

Approvals and questions are actioned in the Web UI, where they're collected in
a pinned "Needs your attention" queue at the top of the **Inbox** ("what needs
me") — ranked so the things blocking work come first: tasks needing approval,
then tasks needing input, then failures. The **Approve** / **Reject** buttons
(for approval-gated tasks), the checkpoint **Answer** control (option buttons
for a decision, a text box for an open question), and **Retry** / **Help me
fix this** (for a recent failure) act right there in the queue — no need to
open the task first. The same actions are also available on the task's own
page for a closer look at context before deciding.

> Approving or rejecting a *task* is a Web UI action (or a steering reply from a
> connected chat channel) — there is no `vornikctl approve` command for tasks.
> (`vornikctl workflow-proposals approve` is a different feature — it approves
> architect-proposed workflow changes, not tasks.)

When a task does fail, see [Recovering failed work](recovery.md) for retrying,
rerunning from a step, and structured recovery.
