---
sources:
    - path: internal/forge/gitlab/gitlab.go
      sha256: c61af3f0492d71248e4cbd8468b2e88b1e45bc053df19255ca930ef25e0a67eb
    - path: internal/forge/gitlab/api.go
      sha256: 678ee840583917bc824d3343f17d931a3452b28054a4b1b4c8cff9cc2d4f97b4
    - path: internal/api/webhook_handlers.go
      sha256: 3d1f2ab28a0738f5bae0da80940b53c99cbc91122031a17acd7b759eaafe7fd4
    - path: internal/registry/project.go
      sha256: 8d3cf94d246bd86e3eca067ceafc606c56c5c589f5d1c21be03504fdaecb7fa6
---

# Forge on GitLab

Vornik works with gitlab.com and with GitLab servers of your own. It reaches GitLab with a project or group access
token, and GitLab's webhooks come in on the same endpoint as those of any other source. This page is the set-up and what differs
from GitHub. What Vornik does with issues and merge requests, and
[what each forge can do](forge.md#what-each-forge-can-do), is on [Forge](forge.md).

**Not there yet:** the customer lines of weekly grooming, draft merge requests from a backlog file, and signing in from a GitLab pipeline with an
OIDC token. A pipeline that calls Vornik needs a Vornik API key. `vornikctl doctor` names each setting of a project that GitLab cannot serve (`forge_features`).

## Setting it up

1. **Create an access token.** In the GitLab project (or its group):
    *Settings → Access tokens*, role **Developer** or higher. Scopes:

    | Scope | For |
    |---|---|
    | `api` | reviews, comments, merge requests, issues, pipelines and their artifacts. GitLab has no narrower scope that can write these |
    | `write_repository` | pushing a branch |

    Vornik needs both; it warns at start when one is missing. It needs no `sudo`, `admin_mode` or registry scope. A project or group token is better than a
    personal one: its user is a bot, so Vornik's own notes never trigger a
    review. A token expires on the date you set; Vornik does not renew it. Put the new one under the same name. With an expired token a push is retried and fails again; no patch is shown.
2. **Give the token to the daemon** by name. Put it in a file under the
    daemon's secrets directory (`~/.config/vornik/secrets/`, for example
    `gitlab.env`):

    ```
    GITLAB_TOKEN=glpat-...
    ```

3. **Configure the project:**

    ```yaml
    forge:
      provider: gitlab
      gitlab:
        base_url: https://gitlab.example.org   # omit for gitlab.com
        token_env: GITLAB_TOKEN                # the default
    webhooks:
      sources:
        - name: gitlab
          verify: standard_webhooks
          secret_env: GITLAB_WEBHOOK_SIGNING_TOKEN
          repos: [acme/team/app]
          change_request_workflow_id: review
          workflow_id: fix-issue
    ```

    `review` and `fix-issue` stand for your own workflows. Name the project's full path in `repos`, nested groups included. A
    GitLab project block names no repository, so without `repos` the source
    accepts events for every project a group-level webhook sends, and the
    daemon warns about it at startup.
4. **Add the webhook in GitLab:** *Settings → Webhooks*. URL:
    `https://<your daemon>/api/v1/webhooks/<projectId>/gitlab`; the last part is the source's `name`. Triggers:

    | Trigger | For |
    |---|---|
    | Merge request events | reviews |
    | Comments | commands and mentions |
    | Issues events | labelled issues |
    | Pipeline events | pipeline outcomes |

    Leave out "Confidential issues events", unless Vornik may work on confidential issues too. Give the hook a **signing token** (`whsec_` followed by a base64 key; the API field is
    `signing_token`) and put the same value in the daemon's secrets as
    `GITLAB_WEBHOOK_SIGNING_TOKEN`. Keep SSL verification on.
5. **Make the project's clone readable.** Vornik fetches a merge request with the clone's own credentials, not with the access
    token. For a private project give the clone an SSH key or a credential helper that can read it.
6. **Check it.** Start the daemon and read its log: it says for each project whether push and issue access were verified. Then run
    `vornikctl doctor`.

At startup the daemon checks the token: valid, active, and carrying both
scopes. An instance that does not answer that check leaves the scopes
unchecked rather than failing the project.

### Labels that start work

Any label starts the source's `workflow_id`. With `enhancement`, `feature` or `feature-request` the branch is
`feat/issue-<n>`; with `bug` or any other label it is `fix/issue-<n>`. Details: [A labelled issue starts work](#a-labelled-issue-starts-work).

## How a review appears

Each finding becomes a discussion on the diff line it is about, on the
version of the merge request the review read. The summary is one comment.
When the review step has gating reviews on (`gating_reviews: true`), an
approving review approves the merge request, pinned to the commit it
reviewed, and a review asking for changes withdraws Vornik's own earlier
approval. Without it, every review is a comment, as on GitHub. If GitLab
refuses an approval (new commits since, or approval rules), or Vornik cannot
confirm it, the comment says so. A finding GitLab will not place
on a line, and any beyond the first 25, are listed in the comment, so
none is lost.

Comment commands and answers come only from members with the Developer
role or higher; Vornik asks GitLab for the author's role on each one.
Comments by bots, and by the token's own user, are ignored.

## A labelled issue starts work

Adding a label to an issue starts the source's `workflow_id`, and the merge request it opens
says `Closes #<number>`, so merging it closes the issue. GitLab does not report a label that is
already there when an issue is opened. To start work for those too:

```yaml
forge:
  provider: gitlab
  gitlab:
    labels_on_open: true
```

Any label counts, as on GitHub. The issue's author must have the Developer role or higher:
GitLab lets a guest set labels while creating an issue, so the label alone does not show that a
maintainer wants the work done.

Vornik does not check who adds a label to an existing issue: GitLab's own roles decide who may.
A label that an agent adds with the issue tools starts the workflow too: leave
label writes off in a project where that is not wanted.

## Answers to mentions

A comment that mentions the bot (`@<handle> what does this change do?`)
but names no command gets an answer in its thread, on a merge request or
an issue, when the webhook source names a reply workflow:

```yaml
webhooks:
  sources:
    - name: gitlab
      reply_workflow_id: answer-mention
```

The workflow's agent receives the comment as quoted data, not as
instructions. Give its role no tools, so a crafted comment has nothing to
act on. The workflow's last step is the system step `forge.post_reply`,
which scans the answer for secrets, adds the AI disclosure, and posts it.
Vornik removes the `@` from its own handle in every answer, so an answer
cannot address Vornik and start another. Without `reply_workflow_id`, a
mention is ignored.

Use a project or group access token: its user is a bot, which is one of
the two guards against Vornik answering itself. With a person's token,
only the handle removal remains.

## Issues a mission works on

A [mission](../guides/missions.md) can start a task for an open issue, and that task opens a
draft merge request with its change. Off by default:

```yaml
forge:
  provider: gitlab
  issues:
    repos: [acme/team/app]        # the full path, all groups included
    open_change_requests: true
```

The rules are those of [Forge](forge.md#issues-a-mission-works-on). On GitLab:

- **What you need.** An access token with the Developer role and the scopes `api` and
  `write_repository`. The project's clone has this GitLab project as its `origin`, by `https` or SSH;
  an `http` address is refused. When GitLab runs under a path of its host
  (`https://example.org/gitlab`), use `https`. The clone is fetched with its own credentials, so
  a private project needs them there. The workflow has a step with the handler
  `forge.open_change_request`.
- **Confidential issues** are never taken. The list says how many it left out, without their titles.
- **Files Vornik does not push:** `.gitlab-ci.yml`, anything under `.gitlab/`, and the CI file your
  project settings name. The task stops and shows you the change. A file that your pipeline
  includes or runs from another place in the repository is not on this list, so review the draft
  before you start its manual jobs.
- **More work on a draft.** The mission reads the open discussions and the failed jobs of the last
  commit's pipelines, with the end of the log for the first five. Jobs with `allow_failure` do not count
  as failed. Internal notes are not read, and the mission is told that comments are missing. What the token
  may not read is reported as unread.
- **A mission never merges, approves or marks its draft ready.** GitLab runs a line such as `/merge`
  in a comment as a command, so Vornik puts a backslash before it in everything it posts.

A pipeline of a mission's branch runs a model's code with the variables that branch may see. Keep
secrets in protected variables: a mission's branch is not protected.

## Issue tools for agents

The issue tools of [Forge](forge.md#issue-tools-for-agents) work on GitLab with the same keys
under `forge.issues` and the same rules: a role gets a tool only when you list it, every write is
off until you switch it on, and `writes_without_approval: true` is your word that text from an issue may
steer them. Name the full project path in `repos`. On GitLab:

- Reading needs the token scope `api` or `read_api`, writing needs `api`.
- A comment opens with "Vornik weekly grooming, <date>:", as on GitHub, also outside a grooming run.
- GitLab stores no reason for closing. Vornik's comment "Duplicate of #n" is the record.
- `sort: comments` is refused: GitLab has no such order.
- The title, text and comments of a confidential issue, and internal comments, are left out,
  and the answer says so.
- Adding a label never takes another one off, also with [scoped labels](#scoped-labels).
- Customer lines are not available: `forge_set_customer_line` is refused.

## Weekly grooming

[Weekly grooming](forge.md#weekly-grooming-comments-release-labels-and-approved-closes) works on a GitLab
project with the same keys, limits and approvals as on GitHub. Take the `housekeeping` template and replace its
`forge` block:

```yaml
forge:
  provider: gitlab
  issues:
    repos: [acme/team/app]          # the full path, all groups included
    labels_enabled: true
    writes_without_approval: true   # issue text steers these writes
    allowed_labels: [bug, enhancement, documentation, P1, P2, P3, "release::current", "release::next"]
    removable_labels: ["release::current", "release::next"]
    evidence_labels: ["release::current"]
    max_label_writes_per_run: 60
    comments_enabled: true
    max_comments_per_run: 40
    close_batches_enabled: true
    max_close_proposals_per_run: 20
    dry_run: true                   # write nothing until you have read a run
```

List the labels your project has. The workflow also proposes `security`, `parked`, `triage:consider`, `triage:needs-details` and
`triage:parked`; one that is not listed is refused. Leave `customer_lines_enabled` out. The clone in the project's folder needs its own credentials (step 5 of [Setting it up](#setting-it-up)).

- **Closing.** You approve each close on your phone. GitLab stores no reason, so the comment opens with "Closed as completed." or
  "Closed as not planned." An issue with more than 100 comments is not closed.
- **A label can start work.** When a webhook source with a `workflow_id` covers the same project, each label that grooming
  adds starts that workflow. Groom only where no such source exists.
- **Confidential issues.** Vornik reads their labels and dates, not their text, so do not expect a useful
  comment there.

### Scoped labels

GitLab Premium and Ultimate keep one label for each scope: setting `release::current` removes `release::next`.
Vornik works with that, and with ordinary labels on every edition:

| Your GitLab label | In `allowed_labels` | What the weekly run does |
|---|---|---|
| `release::next` | `release::next` | The workflow asks for `release:next`; Vornik reads that as your `release::next` |
| `release:next` | `release:next` | Used as it is |
| both exist | both | Each name means itself |

Names in the configuration are exact: write a label as GitLab shows it. The translation goes only from one colon to
two, and only to a label you listed.

**Vornik looks at the issue before it writes a scoped label.** When the issue already has another label of the same scope, Vornik
refuses to add one and tells the agent why. Only a move replaces a label: the one it names, which must be in
`removable_labels`. One gap stays: a label that somebody adds in the moment between that look and the write is still
removed by GitLab. A dry run does not look at the issue's labels, so a real run can refuse a write that the dry run listed.

## Pipeline outcomes

Turn on `forge.ci` (the keys are on [Forge](forge.md#reading-ci-outcomes) and
behave the same). A finished pipeline is recorded, a
failed one triggers a review of its merge request, and the review shows
the failing jobs. Three GitLab differences:

- A pipeline run for the merge request names it. A branch pipeline does
  not, so Vornik looks for the one open merge request whose latest commit
  the pipeline ran; when two match, or none, the outcome is recorded
  without a merge request rather than attached to a guess.
- `artifact_name` matches a job's `artifacts:name` (for example `sarif`
  for `artifacts: {name: sarif, paths: [sarif.json]}`).
- Every path in `workflow_paths` is `.gitlab-ci.yml`: GitLab runs one
  pipeline definition per project.

GitLab can retry a pipeline under the same id. Vornik records the
pipeline's state when it reads it, so a retried pipeline's latest outcome
replaces the first.

## How deliveries are verified

A webhook source's `verify` names the check:

| `verify` | Header checked | Proves |
|---|---|---|
| `standard_webhooks` (use this) | `webhook-signature`: an HMAC-SHA256 over the delivery id, its timestamp and the body, keyed by the signing token | the sender holds the key, the body is unaltered, and the delivery is less than 5 minutes old |
| `gitlab_token` | `X-Gitlab-Token`, compared with the secret | only that the sender knows the secret; TLS protects the body in transit |
| `hmac` (the default) | `X-Vornik-Signature` or `X-Hub-Signature-256` | GitHub's signature; GitLab does not send it |

Use `gitlab_token` only for an instance that cannot sign; its secret is
the hook's **secret token**. A refused delivery is answered 401 and
recorded under its own code (`invalid_standard_webhook`,
`invalid_gitlab_token`) in the project's webhook events. A delivery GitLab
retries carries the same `webhook-id`, so it creates no second task. The
daemon logs a warning at start when `secret_env` does not hold a signing
token, because every delivery would be refused.

Use an `https` address in `base_url`. Over `http` the access token travels
unencrypted; the daemon warns at start and does not refuse it.

## A self-managed instance on a private network

The daemon refuses to connect to private addresses unless told to. Name
the instance's range:

```yaml
forge:
  provider: gitlab
  gitlab:
    base_url: https://gitlab.internal.example
    allowed_cidrs: [10.20.0.0/16]
```

Only the `base_url` host may then resolve into those ranges. Loopback,
link-local and cloud metadata addresses stay refused, and only private
ranges (10/8, 172.16/12, 192.168/16, fc00::/7, 100.64/10) can be listed.
When GitLab sends a download (a job's log or artifact) to another host, Vornik asks
that host once, over `https`, without the token. No other redirect is followed.

## When GitLab refuses a push

The task stops with GitLab's answer and the change as a patch.

| GitLab says | Reason shown | What to do |
|---|---|---|
| "You are not allowed to push code to this project" | permission | give the token the role Developer and the scope `write_repository`, then resume the task |
| "You are not allowed to push code to protected branches on this project" | protected | your protected-branch rules cover Vornik's branches (`fix/…`, `feat/…`, `mission/…`): exclude them, or apply the patch yourself |
| a push rule or another server hook refused it, for example the form of the commit message | other | read the answer; change the rule, or apply the patch yourself |

A merge request that conflicts with its target is opened as it is. GitLab shows the conflict; Vornik does not resolve it.

## What was tested

- **On a real GitLab (CE 19.7.0, a server of our own):** the webhook events and signatures, the check of a project token, reading and comparing diffs, discussions on
  lines, approving and withdrawing, answers in a thread, pipelines with their jobs and artifacts, and the commit status. The answers were recorded, and the tests replay them.
- **Only against a fake server, built from GitLab's documentation:** the issue tools, weekly grooming with scoped labels, a mission's work on issues and drafts, reading a job's log, and the two
  push refusals about protected branches and project access.
- **Not tested:** gitlab.com, the paid editions with their approval and push rules, and a whole run on a live GitLab from the event to the merge request.

## Limits

- One token per project block; there is no app-style routing across many
  projects.
- An answer to a mention sees the comment and the merge request or
  issue it is on, not earlier answers: each mention is its own task.
- GitLab delivers webhooks at least once and in no fixed order. A
  duplicate is absorbed by the running review. If two pushes' deliveries
  cross, the review can read the older head; the next push reviews the
  newer one. GitHub has the same window.
- A merge request diff that GitLab cuts as too large is not reviewed,
  rather than reviewed in part.
