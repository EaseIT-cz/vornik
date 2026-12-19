---
sources:
    - path: internal/forge/gitlab/gitlab.go
      sha256: 7ff1ce251eee0004095e2ef42e5840d605d6e443d5798b2ac84cfb6ab9950e4c
    - path: internal/forge/gitlab/api.go
      sha256: f9b8caa834304a48b57cabd9406768751b752d8226c11c7797dc8663f4c47940
    - path: internal/api/webhook_handlers.go
      sha256: 955e923187dfac20ab32330ebee25189ecfcc0c888bac906caaff25586f46d23
    - path: internal/registry/project.go
      sha256: 4fd3038e970e12172e4786c6007d405a5b0f798dadb9d9f7425537412ef1f859
---

# Forge on GitLab

Vornik reviews GitLab merge requests and turns labelled GitLab issues into
merge requests, on gitlab.com or a self-managed instance. It reaches GitLab
with a project or group access token and receives GitLab's webhooks on the
same endpoint as any other webhook source. Measured against GitLab CE 19.7.0.

## What works, and what does not yet

| Capability | GitLab today |
|---|---|
| Review a merge request when it opens, gets new commits, or leaves draft | yes |
| Incremental re-review of the commits since the last review | yes |
| Findings on the diff lines they are about | yes, as discussions |
| Approve, or withdraw Vornik's approval on request changes | yes, where your GitLab allows it |
| A labelled issue becomes a branch and a merge request | yes |
| Comment commands (`@<handle> review`, `full review`, `pause`, `resume`) | yes, from members with the Developer role or higher |
| Answers to a comment that mentions the bot | yes, in the same thread, with a reply workflow |
| Pipeline outcomes in reviews (failed jobs, a pipeline artifact) | yes, from pipelines of the merge request or of its branch |
| Vornik's status on the commit | yes, as a commit status (no line annotations: findings are discussions) |
| Issue grooming | not yet |

The rules that decide when a review runs (drafts, pauses, re-reviews) are
the ones [Forge on GitHub](forge.md) describes; GitLab's events are mapped
onto them.

## Setting it up

1. **Create an access token.** In the GitLab project (or its group):
   *Settings → Access tokens*, role **Developer** or higher, scopes **api**
   and **write_repository**. A project or group token is better than a
   personal one: its user is a bot, so Vornik's own notes never trigger a
   review.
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

   Name the project's full path in `repos`, nested groups included. A
   GitLab project block names no repository, so without `repos` the source
   accepts events for every project a group-level webhook sends, and the
   daemon warns about it at startup.
4. **Add the webhook in GitLab:** *Settings → Webhooks*. URL:
   `https://<your daemon>/api/v1/webhooks/<projectId>/gitlab`. Triggers:
   **Merge request events**, **Comments**, **Issues events**, and
   **Pipeline events** for pipeline outcomes. Give the hook
   a **signing token** (`whsec_` followed by a base64 key; the API field is
   `signing_token`) and put the same value in the daemon's secrets as
   `GITLAB_WEBHOOK_SIGNING_TOKEN`. Keep SSL verification on.

At startup the daemon checks the token: valid, active, and carrying both
scopes. An instance that does not answer that check leaves the scopes
unchecked rather than failing the project.

## How a review appears

Each finding becomes a discussion on the diff line it is about, on the
version of the merge request the review read. The summary is one comment.
When the review step has gating reviews on (`gating_reviews: true`), an
approving review approves the merge request, pinned to the commit it
reviewed, and a review asking for changes withdraws Vornik's own earlier
approval. Without it, every review is a comment, as on GitHub. If GitLab refuses an approval (new commits since,
or approval rules), the comment says so. A finding GitLab will not place
on a line, and any beyond the first 25, are listed in the comment, so
none is lost.

Comment commands and answers come only from members with the Developer
role or higher; Vornik asks GitLab for the author's role on each one.
Comments by bots, and by the token's own user, are ignored.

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

## Pipeline outcomes

Turn on `forge.ci` (the keys are on [Forge on GitHub](forge.md), "Reading
CI outcomes"; they behave the same). A finished pipeline is recorded, a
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
retries carries the same `webhook-id`, so it creates no second task.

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
The client never follows a redirect, so the token cannot be carried to
another host.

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
