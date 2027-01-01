---
sources:
    - path: internal/forge/github/github.go
      sha256: fe31f75346c499d29c1912dcf8e53b203aa9bea6e9c59030b0d6e59e2a66e9c2
    - path: internal/forge/github/issues.go
      sha256: 621073b69d358256dcb9208f7c8c37fb16839db095b139a80358ac669d706e13
    - path: internal/forge/github/draft_1344.go
      sha256: c840da24544b7b3131e033e02682c10d4bd3c415544b0292c5fd199063a8e5d1
---
# Forge on GitHub

Vornik works on GitHub as a **GitHub App**, on github.com or GitHub Enterprise. This page is the set-up and what differs from
GitLab. What Vornik does with issues and pull requests is on [Forge](forge.md).

The short way is the console: it creates the App for you and sets up a review project for each repository you install it on
([GitHub App](../integrations/github-app.md)). The steps below connect one project by hand.

## Setting it up

1. **Create a GitHub App** and download its private key (PEM). Note the App ID.
2. **Grant permissions:**

    | Permission | Access | For |
    |---|---|---|
    | Metadata | read | everything |
    | Contents | read and write | pushing a branch; checked at start |
    | Issues | read and write | issue tools; reading is enough for reports |
    | Pull requests | read and write | opening and reviewing |
    | Checks | read and write | Vornik's own check on the commit; reading is enough for a mission's further rounds |
    | Actions | read | CI outcomes, and the logs of a mission's failed checks |

    Add Actions only when you use one of the two. When you add a permission to an existing App, each repository owner
    must **accept it again**. The daemon warns at start when Issues access is missing, whatever Contents allows.
3. **Subscribe to events:** `issues`, `pull_request`, and `issue_comment` for commands and mentions. Add `workflow_run` for CI outcomes.
4. **Point the webhook** at `POST /api/v1/webhooks/{projectId}/{source}` on your daemon and set a webhook secret. Vornik checks the
   `X-Hub-Signature-256` HMAC of each delivery. Give the secret to the daemon by the *name* of a variable, not in the YAML.
5. **Install the App** on your repositories and note the installation ID.
6. **Configure the project:**

    ```yaml
    forge:
      provider: github
      github:
        app_id: 123456
        installation_id: 78901234
        private_key_path: /etc/vornik/secrets/forge-app.pem
        repo: acme/service
        # api_base_url: https://github.example.com/api/v3   # GitHub Enterprise only
    webhooks:
      sources:
        - name: github
          secret_env: GITHUB_WEBHOOK_SECRET
          repos: [acme/service]
          change_request_workflow_id: review
          workflow_id: fix-issue
    ```

    `review` and `fix-issue` stand for your own workflows. A project that uses the App registered on this installation writes
    `use_registration: true` instead of the three App keys.

## Answers to mentions

Set `forge.mention_handle` to the slug of your own App: that is the name people mention.

A separate GitHub App *channel* answers `@<bot>` in issue comments: Vornik answers a user on the allowlist with a comment
([set-up](../guides/conversation-channels.md#github)). A webhook source's `reply_workflow_id` does nothing on GitHub; `vornikctl doctor` says so.

## Reviews

- A review is posted through GitHub's review API. Line comments go on the diff lines; when GitHub refuses them, they are in the text of the review.
- Calls are paced for each installation. An answer that says "rate limited" holds back every call for as long as GitHub asked, and
  writes are at least a second apart. A task that failed because of it is tried again when that time is over.

## CI outcomes

[Reading CI outcomes](forge.md#reading-ci-outcomes) needs the permission **Actions (read)** and the event `workflow_run`. It is off until you
set `forge.ci.enabled`.

**A run for a pull request from a fork starts no review.** GitHub does not say which pull request such a run
belongs to. The run is recorded, and a review of that commit sees it.

## Issues a mission works on

The rules are on [Forge](forge.md#issues-a-mission-works-on). On GitHub the App needs write access to Contents and Pull requests. For
[more work on a draft](forge.md#issues-a-mission-works-on) it also needs read access to Checks and Actions; without it the round has the comments alone and
says so. A CI system that reports a commit status and not a check is not read.
