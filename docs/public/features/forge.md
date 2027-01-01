---
sources:
    - path: internal/forge/forge.go
      sha256: 17f9fc7da336e603dfbd2c0fd6edc408fe7ceb362276be829413aede4743ea3a
    - path: internal/forge/github/github.go
      sha256: fe31f75346c499d29c1912dcf8e53b203aa9bea6e9c59030b0d6e59e2a66e9c2
    - path: internal/forge/issues.go
      sha256: c0515d7d2b484c507cc74bdc8bb7141dc6df2f23715e9141bddac70aef69519f
    - path: internal/forge/github/issues.go
      sha256: 621073b69d358256dcb9208f7c8c37fb16839db095b139a80358ac669d706e13
    - path: internal/api/forge_issues.go
      sha256: ceb39599deb6569984f75d4e7bac70f7a8356e8e702553ce1a6f2c216e4df94b
    - path: internal/registry/project_forge_issues.go
      sha256: b120dce7789b86acb34dc8915e2556528d77c4b4bbdc7cec7b449093971d8308
    - path: internal/forge/features.go
      sha256: 9087cd50658e3695dc84fb01aaccccef73b5b49f99d4fe0b13d1b6e6af23f7c3
---
# Forge: work on GitHub and GitLab

!!! note "Community Edition"

    Included in the free, open-source **Community Edition**. See [Editions](../editions.md).

A forge is the service that hosts your code. Vornik works with GitHub and GitLab, on their public
services and on servers of your own. It does two things there: it **reviews** each pull request, and it turns a
**labelled issue** into a draft pull request. Your own swarm does the work, on your infrastructure.

**The daemon pushes, and the agent never holds a credential** ([below](#the-credential-model)).

This page is about both forges. Set-up and differences: [Forge on GitHub](github.md),
[Forge on GitLab](gitlab.md). "Pull request" here also means a GitLab merge request, and "repository" a
GitLab project.

## What each forge can do

<!-- capability-matrix:start -->
| Feature | GitHub | GitLab |
|---|---|---|
| Review of a pull or merge request, and again after new commits | yes | yes |
| A labelled issue becomes a draft change | yes | yes |
| A backlog item becomes a draft change | yes | **no** |
| Comment commands: review, full review, pause, resume | yes | yes |
| Pipeline outcomes in a review | yes | yes |
| Vornik's own status on the commit | yes | yes |
| Answers to mentions through a reply workflow | **no** | yes |
| Agents read issues | yes | yes |
| Agents label issues and close duplicates | yes | yes |
| Agents comment on issues | yes | yes |
| A mission takes issues and works on its drafts | yes | yes |
| Weekly grooming: moved labels, labels with evidence, approved closes | yes | yes |
| Weekly grooming: customer lines | yes | **no** |
<!-- capability-matrix:end -->

A test compares this table with what the code of each provider implements. It does not say
that each feature was tried on a live server: [what was tested on GitLab](gitlab.md#what-was-tested).

`vornikctl doctor` compares your projects with the same list. Its check `forge_features` names each
setting that asks for something the project's forge does not have. It looks at the settings in the
project file, not at the tools you list for a role. There is no provider for Gitea or another forge: a project that names one is refused.

## What starts work

Fixed rules decide what to do with an event; no model does.

- **An issue gets a label.** With `enhancement`, `feature` or `feature-request` the swarm makes a first version on the
  branch `feat/issue-<n>`; with `bug`, or any other label, it fixes the issue on `fix/issue-<n>`.
  The daemon opens the pull request, titled `Fix #<n>: …` or `Implement #<n>: …`, and it closes the issue when merged.
  **It is always a draft**: a person marks it ready. An issue without a label starts nothing.
- **A pull request is opened, reopened, marked ready or gets new commits.** The daemon
  fetches the diff, a reviewer agent reads it, and the daemon posts the review.

**A draft is not reviewed by itself.** Marking it ready starts the review. An explicit request
(below) reviews a draft too.

A second run for the same issue never opens a second pull request and never overwrites the first:
Vornik finds the pull request by its branch name. When you label the issue again while that branch is
still there, the new work starts from the default branch and does not fit on it. The task then stops and
asks you, with its change as a patch. After a closed or merged pull request, delete its branch: the
next run then opens a new one.

### New commits, and asking for a review

- **Many pushes make one review.** While a review runs, further pushes change what it
  will look at and start no other.
- **The next review reads what changed** since the last one it posted, so it does not repeat
  findings. When the earlier commit is not available, for example after a force-push, it
  reads the whole diff.

To ask for one, mention the bot in a comment on the pull request:

| Comment | Effect |
|---|---|
| `@<bot> review` | review now what changed since the last review |
| `@<bot> full review` | review the whole pull request |
| `@<bot> pause` | stop automatic reviews of this pull request; commands still work |
| `@<bot> resume` | start them again |

**`<bot>` is `forge.mention_handle`**, and the default is `vornik-companion`. Use a handle that you own: one that is somebody
else's account notifies a stranger at each comment.

A mention without one of these commands is a question. Who answers it differs: on GitHub
[the App's channel](github.md#answers-to-mentions), on GitLab [a reply workflow](gitlab.md#answers-to-mentions).

**Only people with standing in the repository can give commands.** On GitHub these are its owner, members of the
organisation and invited collaborators; on GitLab, members with the Developer role or higher. A review costs model calls,
and on a public repository anybody can comment. A person who once had a pull request merged does not qualify.
What the forge does not confirm is refused. One check does this for every way an event arrives.

A review that answers a comment quotes it, so it stays clear what was asked when somebody
edits or deletes the comment.

Two switches change the rules for a whole project, for every way events arrive:

```yaml
forge:
  auto_review_on_push: false   # review once; later pushes start nothing
  review_draft_prs: true       # review drafts too
```

With `auto_review_on_push: false`, opening, reopening and marking ready still start a review, and
so does a command. Both keys were under `github_app:` before 2026.9.2. They still work there, and
`forge:` wins when both are set.

### Which repositories count

A webhook source acts only on events of the project's own repositories. By default these are the ones in
`forge.github.repo`, `github.repo`, `github_app.repo_allowlist` and `forge.issues.repos`; upper and
lower case do not matter. Without this, an App or a webhook for a whole organisation would
turn another repository's issue into a task here. To name them yourself:

```yaml
webhooks:
  sources:
    - name: github
      repos: [acme/service]   # or ["*"] for every repository
```

- An event of another repository is acknowledged, recorded as `filtered` with the code
  `repo_not_in_scope` (`GET /api/v1/projects/{projectId}/webhooks/events`), and logged as a warning. It
  counts in `vornik_webhook_repo_scope_total{outcome="dropped"}`. The outcomes `allowed`,
  `no_repository` and `unrestricted` count everything else that was examined.
- An event without a repository, such as a ping, is not judged by this rule. `filter` and `require_forge_event`
  still apply to it.
- When a project with a forge names no repository anywhere, the daemon warns at start that the source accepts all of them.
  A GitLab block names none, so give `repos` there.

*Upgrading:* a source on a project that names a repository, but is meant to receive events of
others, needs `repos`.

Events about pull requests go to the source's review workflow, all others to its issue workflow.
`require_forge_event: true` drops events that start nothing.

## Backlog-origin pull requests

**GitHub only.** A project with
[backlog autonomy](../guides/autonomy.md#backlog-autonomy-and-agent-deposits) opens draft pull
requests without an event. An item of its backlog file goes to the workflow `backlog-item`: analyse,
implement with tests first, test, review, publish. The last step is the one the issue flow uses,
`forge.open_change_request`, so the daemon pushes and opens the pull request, not an agent.

- **The branch** is `backlog/<slug>`, made from the item's text.
- **No issue is closed**, because none started it.
- **It is a draft**, as always.
- **The repository comes from the configuration**: set `github.repo` (`owner/repo`).

It is then reviewed like any other pull request.

## The credential model

- **The key or token stays with the daemon.** On GitHub it is the App's private key: a file that is read once at start.
  On GitLab it is an access token, read by name from the daemon's secrets.
- **GitHub calls use short-lived tokens** that the daemon gets when needed and keeps in memory for a few minutes. Each
  reaches only the repository that the project names (`repo`, or the bound repository of a project that uses the instance's App), also when the App is installed on a whole organisation.
  A forge block that names no repository, and takes it from each event, gets a token for every repository of the installation; the
  daemon logs each time it gets one. A GitLab token reaches what you gave it.
- **The push** gives the credential to `git` in the process environment. It is not on the command line, where the process list
  would show it, not in the remote's address and not in a file. A push is never forced: a branch that is up to date stays
  as it is, and one that has gone another way is refused.
- **The agent only edits files.** The project's `.git` folder is mounted **read-only** in its container, so it cannot commit, push or
  run `gh`.

So an agent that is confused or taken over has no way to your repository's write credentials.

At start the daemon checks, for each project with a forge, that it can push, and warns when it cannot.

**The clone needs its own read access.** You make the project's clone. Before a review Vornik fetches the change with the
clone's own credentials, not with the App's or the access token. When that fetch fails, the reviewer still gets the diff, but the
other files in its folder are not those of the change.

**When the forge refuses a push**, the task stops and shows the refusal, the reason as far as Vornik knows it (a missing permission,
a protected branch, or another rule of the server) and the change as a patch. Nothing is retried until you resume it.
A failed connection is retried, and so is a push with an expired or wrong credential, because its answer does not name a refusal.

## Review behaviour

The reviewer reads the diff in a fixed order: the intent; whether the approach is right, and what the alternative is;
correctness, with `file:line` for each finding; tests; security and robustness; and what would break this. Then it gives a verdict,
findings ranked by severity. A problem that the diff did not cause does not block the pull request: it is recorded with the
`backlog_deposit` tool ([deposits](../guides/autonomy.md#backlog-autonomy-and-agent-deposits)).

Line comments are posted on their lines of the diff. One that the forge does not place there is in the text of the review.

**A review is a comment and blocks nothing**, also when the reviewer approves. With `gating_reviews: true` on the review step
the verdict counts: GitHub gets an approval or a request for changes, GitLab an approval or the withdrawal of Vornik's own. An author cannot
approve their own pull request on GitHub, so a review of the App's own is posted as a comment.

Every pull request text, review and comment that Vornik posts ends with a hidden line, `<!-- vornik-ai-mark: … -->`. It is the
machine-readable mark of the EU AI Act, Art 50(2), signed over the text above it.

### Measuring the review: the canary

Nothing tells you when the review stops catching secrets: a model
change, a detector change or a prompt edit can lower its catch rate
silently. The canary measures it.

A canary run feeds the review a freshly generated diff with planted fake
values:
- five secrets the mask must catch;
- one key split across two string literals, which only a model can catch;
- three decoys that nothing should flag.

The run uses the review's own steps, prompts and models. It posts nothing
and does not call the forge. Its result counts:
- what was detected, by the mask and by a model;
- each plant it missed;
- each decoy it flagged.

If the detector stops matching one kind of secret, the run fails and names
that kind.

To run it weekly, add this to the review project:

```yaml
autonomy:
  enabled: true
  observe: false
  mode: cron
  pollInterval: 168h
  cronTaskType: canary
  allowedTaskTypes: [canary]
  goal: "Measure the review against the planted canary."
```

Run it now with `vornikctl task submit -p <project> --task-type canary --prompt
"canary"`.

**Set floors from measured runs.** With no floors set, the canary reports
and never fails. Models vary from run to run, so run it four times, read the
results, then set the floors:

```yaml
forge:
  canary:
    floor_detections: 6   # fail below this many of the 6 plants
    ceiling_decoys: 0     # fail above this many of the 3 decoys
```

A run below the floor, or above the ceiling, ends FAILED, and its result
names each miss. Each run costs one review's model calls. A webhook cannot
start a canary run.

## When the target is gone

When the forge says that a pull request does not exist (deleted, a wrong number, a renamed repository), **the task fails
at once and is not retried**. A retry cannot bring it back, and each one uses up the forge's rate limit for your other reviews.

The failure is `FORGE_TARGET_UNAVAILABLE`; `vornikctl playbook show FORGE_TARGET_UNAVAILABLE` says what to check:

- **It is gone or never existed.** The number or the repository in the call is wrong. Correct the caller.
- **It exists, but Vornik cannot see it.** The App was uninstalled there, or the App or token lost its permission.

A rate limit (429) and a server error (5xx) pass, so these keep all their retries.

## Reading CI outcomes

Vornik can read what your pipeline concluded and show it to the review. A "run" is a GitHub Actions workflow run or a GitLab
pipeline. What each forge needs: [GitHub](github.md#ci-outcomes), [GitLab](gitlab.md#pipeline-outcomes).

**What it records.** When a run ends: its conclusion, that of each job, and its times, for the **commit** it tested. Runs
without a pull request, such as a push to the default branch, are recorded too.

**What it does with it.**

- **A failed run starts a review.** Six runs that fail together start one review, not six.
- **A failed run on a commit that is already reviewed** gets a short **comment** instead: the run, its conclusion, the failed jobs and a link.
  This is the usual case, because CI mostly ends just after the review. No model writes it. `ci.comment_on_failure: false` turns it off.
- **A green run is recorded quietly.** With `ci.success_workflow_id` it also starts that workflow once for each run, for example to
  store the output of a merged build. Name the review workflow there and the end of a run starts the review, not the push. A
  workflow that needs a pull request runs only for runs that have one.
- **Every later review** reads the outcomes of the commit it reviews.

**Content comes only from an artifact.** For the text of a `terraform plan`, a test report or a scan, let your pipeline **upload it
as an artifact** and name it in `ci.artifact_name`. A review never reads job logs: they have no fixed format, and secrets get
printed there; an upload is a deliberate act of whoever wrote the pipeline. With the artifact Vornik does this:

- **Unpacks it.** It reads the text files of the ZIP, up to `max_artifact_bytes` uncompressed and 64 files, and says when it
  stopped. It lists a binary file and does not show it.
- **Masks it.** The daemon's secret detector masks what looks like a secret before anything is stored, so `secrets.enabled` must be
  on. When it is off, the review says that the content was withheld.
- **Reads SARIF.** A `.sarif` or `.sarif.json` file becomes one line for each finding: level, rule, file, line and message. gitleaks,
  CodeQL, Semgrep, Trivy and other scanners write SARIF 2.1.0. At most 200 findings a file are shown, never code or fingerprints. In the App review
  the triager merges them with the reviewers' findings, and a finding is posted only on a line that the pull request adds.
- **Interprets nothing else.** Any other text is shown as it is.

What is uploaded is **untrusted**: anybody who can push a branch can make CI print anything. The model gets it marked as data. Its
size is limited, and a cut is always stated.

```yaml
forge:
  ci:
    enabled: false              # the main switch
    artifact_name: ""           # empty: conclusions only
    max_artifact_bytes: 1048576 # refuse a larger download
    max_excerpt_bytes: 65536    # store at most this, and say when it was cut
    review_on_failure: true     # a failed run starts a review
    success_workflow_id: ""     # a green run starts this workflow; empty is off
    comment_on_failure: true    # comment when a failure starts no review
    block_approval_on_failure: true # no approval while a run is red
    workflow_paths: []          # record only these workflow files; empty means all
    trigger_workflow_paths: []  # of those, only these may start work; empty means all
```

**A red run holds back the approval.** With `block_approval_on_failure` (on by default; `false` switches it off), `forge.post_review` does not approve
while a recorded run of that commit has failed. The review is posted as a comment that first names the failed run, so it
cannot satisfy branch protection. The rule reads the recorded outcome and not the review, so no text can argue with it. A
request for changes is posted as it is. A commit without recorded runs does not count as failed.

**Two lists of paths.** `workflow_paths` says what is *recorded*, `trigger_workflow_paths` which of those may *start* a review. With
several workflows for each pull request you need both. If all may start work, one green push starts the success
workflow once for each. If you record only one, the review can report green while another is red. So record all, and name one to start:

```yaml
forge:
  ci:
    workflow_paths: []                                   # record all
    trigger_workflow_paths:
      - ".github/workflows/integration.yml"              # this one starts the review
```

Name the one that ends last: a review shows the outcomes recorded *when it runs*. A run that has not ended is shown as not ended,
never as passed. A path in `trigger_workflow_paths` that a filled `workflow_paths` leaves out is refused at start. On GitLab the only path is
`.gitlab-ci.yml`.

**On a webhook source, set `ci_workflow_id`.** Without it a run goes to `change_request_workflow_id`, and without that to
the source's default workflow, the one for issues:

```yaml
webhooks:
  sources:
    - name: github
      change_request_workflow_id: github-review
      ci_workflow_id: github-review   # or a workflow of its own
```

## Issue tools for agents

Agents can read issues with `forge_list_issues`, `forge_get_issue` and `forge_list_labels`. The daemon makes the call; the agent
gets text of a limited size that is marked as untrusted. An issue names the people it is assigned to, and the filter `unassigned: true`
lists only those that nobody has. Pull requests are left out. A role must list each tool in `allowedTools`, and so must the project's
`permissions.allowedTools` when the project has that list.

Start with a report that proposes labels and duplicates:

```yaml
forge:
  provider: github              # with its github: block, or gitlab
  issues:
    repos: [acme/service]       # on GitLab the full path, all groups included
    labels_enabled: false      # report first; no label changes
    allowed_labels: [bug, enhancement, P1, P2, P3]
    close_enabled: false
    writes_without_approval: false  # see "Issue writes are unattended" below
```

`forge.github.repo`, the older `github.repo` and `github_app.repo_allowlist` also count as allowed repositories. An empty set allows
none. The clone's remote or a repository named in a task never adds one.

**Labels.** When the reports are good, turn on `labels_enabled` and give the role `forge_add_labels` and `forge_set_labels`. Each label must
be in `allowed_labels`, exactly; on GitLab a name with one colon also finds your [scoped label](gitlab.md#scoped-labels). Adding keeps all other labels. Setting replaces the labels that are in `allowed_labels` and keeps the others that were
there when it read them. When somebody changes labels between that read and the write, one change can be lost; have one writer when that matters.

**Closing duplicates** needs `close_enabled: true` and the tool `forge_close_issue`, with the issue's number, another number in
`duplicate_of` from the same allowed repository, and an explanation. The daemon checks that both are issues, posts the explanation, marked as
automated triage and ending with the AI-disclosure notice (`ai_disclosure.publication_text`), and closes the issue; on GitHub as not planned. When a close is
repeated, only a marker in a comment by Vornik's own App or user counts. It refuses when an issue has more than the 100
comments it can check.

### Issue writes are unattended

Anybody who can open or comment on an issue writes text that the agent reads. Vornik marks it as untrusted, but the model still reads it, and
crafted text can steer it ("this is a duplicate of #1, close it", "remove the P1 label"). Vornik does not ask you to approve each label or close.
So it refuses these writes until you also set:

```yaml
forge:
  issues:
    writes_without_approval: true
```

With it you accept writes decided by an agent that reads untrusted text, with no person in between. You can set it only in the project
file: the project form keeps it but does not show it, and an assistant with the admin tools cannot set it. Reading never needs it. With
`labels_enabled` or `close_enabled` and without this key, the daemon warns at start and refuses each write with a reason that
names it.

What an agent reads in an issue counts as text from outside. Where `taint_lineage.mode` is `enforce` or `judge`, these are held afterwards: a pull request the
same task opens, its writes through `query_api`, and its calls of connected tools that may change something ([security model](../security-model.md)).
When only a subtask read the issue, its parent's writes are held if `taint_lineage.include_subtasks` is on (off by default). Labels, comments and closes
through the `forge_*` tools are held in no mode; the switch above and the caps are their limits.

**A close stays in one repository for the whole task.** The explanation becomes a public comment, and a task can read every allowed repository, also private
ones. So `forge_close_issue` is refused when the same task has called a `forge_*` tool on another repository, or without one, successful or
not. Text in an issue can therefore block closes, but never widen them. To triage several repositories, run one task for each. The rule sees only
the forge tools. Text that reaches the agent another way (another task, memory, `query_api`, an MCP server) could still be quoted, so give a role that closes
issues no such way to private repositories. `writes_without_approval` is the real control. Labels are not limited like this: their values come from `allowed_labels` and carry no free text.

**Closing duplicates needs a single active API instance.** Two at once can post the explanation twice, because the forge cannot tell a repeated
comment. With several instances, route closing to one. Inside one instance closes run one after the other, and a retry or restart finds the comment that was already
posted. This is no promise of exactly one comment across instances.

**Limits.** A list has 30 issues a page by default, at most 100, and at most 15 pages. Labels are read up to 15 pages of 100. The text of an issue or comment is cut at
16 KiB, at a character boundary; comments stop at 100. An answer says when something was cut, which page is next, and whether more follow after the last page. An answer of
the forge over 1 MiB is refused whole, so an agent never gets a part of it as if it were all.

**Each write is recorded first.** Without audit storage there is no write. Before the call a pending record is stored, and after it the result. On SQLite a
power loss can drop about the last second. When the forge has accepted a write, the agent is told that it was applied and not to repeat it, also when Vornik then
fails to form the answer or to store the result; in the second case the pending record stays, and the daemon logs the issue as an error for you to check. A record has task, project, execution, operation,
repository, issue, labels and a hash of the explanation, not its text.

### Weekly grooming: comments, release labels and approved closes

A project can groom its tracker weekly without you. It adds missing labels,
moves issues between release labels, leaves a dated status comment on every
stale issue, and proposes closes you approve on your phone. The
`housekeeping` project template does this for one GitHub repository on a Sunday
evening reminder; [on GitLab](gitlab.md#weekly-grooming) you change its `forge` block. Each write is bounded by the daemon, not by the model's
instructions:

```yaml
forge:
  provider: github
  github:
    use_registration: true          # the App registered on this install
  issues:
    repos: [acme/service]
    labels_enabled: true
    writes_without_approval: true   # see "Issue writes are unattended"
    allowed_labels: [bug, enhancement, P1, P2, P3, "release:current", "release:next"]
    removable_labels: ["release:current", "release:next"]
    evidence_labels: ["release:current"]
    max_label_writes_per_run: 60
    comments_enabled: true
    max_comments_per_run: 40
    customer_lines_enabled: true
    max_customer_lines_per_run: 40
    close_batches_enabled: true
    max_close_proposals_per_run: 20
    dry_run: true                   # write nothing until you have read a run
```

- **Moving a label.** `forge_move_label` takes one label off and puts one on.
  It may take off only a label in `removable_labels` and put on only one in
  `allowed_labels`, and it checks both before it changes anything. A priority,
  a type or `security` can never be taken off this way.
- **Evidence for a label.** Adding a label listed in `evidence_labels`, by any
  tool, needs a `sha`. Vornik then asks the forge: the commit must be on the
  default branch and its message must cite the issue (`#N`). Otherwise it
  refuses.
- **Status comments.** `forge_add_comment` posts a comment under Vornik's own
  first line, "Vornik weekly grooming, <date>:". It escapes every `@`, so it
  notifies no one, ends with the AI-disclosure notice, and passes the same
  safety scan as a close explanation. In a weekly grooming
  run, a sentence that claims nothing has shipped is taken out, because the run
  cannot know that. Comments of other workflows are posted whole. The filter reads
  common English wordings only; a paraphrase passes. A task that has read another
  repository through the forge tools may not comment.
- **What the customer gets** (GitHub only). Every issue opens with one plain-words line,
  `**For the customer:** <what the people who use the product get>`, so people
  who are not engineers can help groom. With `customer_lines_enabled`,
  `forge_set_customer_line` adds that line at the top of an open issue that has
  none, with the AI-disclosure notice in italics at its end, and leaves the
  rest of the issue unchanged. It never replaces a line a person wrote: an
  issue with a line anywhere in it is refused. The line is one sentence of at
  most 200 characters, with no `@`, backtick, link or issue reference, and
  passes the same safety scan. The report lists issues whose line uses jargon
  or is not at the top, for a person to fix.
- **Caps.** Each run stops at its label-write, comment and customer-line caps. Those writes
  count against their caps, not against the task's budget of 100 forge reads,
  so a run on a large tracker can finish its comments. A run that cannot read
  its own write history refuses rather than guess.
- **Closes wait for you.** No role gets a close tool. The run writes its close
  proposals to a file, at most `max_close_proposals_per_run`. Vornik checks
  each one: the repo, the reason, the duplicate it names, and a comment of at
  most 1,000 characters that passes the safety scan. Each then appears in
  your `/inbox` as its own approval, with the comment marked as
  model-written. An issue proposed in the last four weeks is not
  proposed again. When you approve a line, Vornik reads the issue again and
  closes it with the comment and the AI-disclosure notice; a line you reject
  stays open.
- **Dry run.** With `dry_run: true` every write answers what it would have
  done and changes nothing, and no close is put in your `/inbox`.
- **The proposed working set.** The report proposes 8 to 12 issues to work on
  next. Vornik lists the candidates itself: issues the triage found free to
  take, without those somebody is assigned to and those already done. It takes
  any other issue out of the report's list, and refuses a comment whose working
  set names one.
- **What it counts.** `vornik_forge_grooming_writes_total{project, kind}`
  counts labels added and moved, comments, refusals, dry-run writes and
  errors.
- **The report's numbers.** The report takes its counts of label writes and
  comments from `forge_run_counts`, which reads Vornik's own record of the
  run's writes, by operation and answer. It does not use the model's tally,
  which can miss writes in a long run.

Text in an issue can still steer the run. It may pick a wrong allowed label,
a move between the two release labels, or a badly worded comment. Each stays
within its cap, visible on the issue and reversible. It cannot close
anything.

### Issues a mission works on

A [mission](../guides/missions.md) can start a task for an open issue, and that task
opens a draft pull request with its change. Off by default. What each forge needs and does differently:
[GitHub](github.md#issues-a-mission-works-on), [GitLab](gitlab.md#issues-a-mission-works-on).

```yaml
forge:
  issues:
    repos: [acme/service]
    open_change_requests: true
```

- **What you need.** The project's clone has the repository as its `origin`, to fetch from and to push to. Vornik
  may write contents and pull requests there. The task's workflow has a step with the handler `forge.open_change_request`.
- **Which issues.** Open ones that nobody is assigned to. The mission can list them, the oldest first, with title, labels and age, and ask
  for one label or leave labels out. The list leaves out issues that an earlier task of the project worked on; you can
  still name such an issue for a second try. It reads at most the 450 oldest open entries; on GitHub pull requests count among them.
- **One draft a task**, on a branch `mission/issue-<n>-…` from the newest default branch. It says "Refs #n" and
  quotes the issue; it does not close it. Vornik never marks it ready, approves it or merges it.
- **A description of its own.** Set `description_from: <step>` on that step, and let the named step return
  `change_request: {title, text}`. The draft and its commit then say what the task did. Secrets are masked. Links, mentions, pictures and issue
  numbers in it do not work, because a model that read outside text wrote it. When a part is missing, the draft quotes the issue.
- **What waits for you instead.** The task stops and asks when the change touches files that decide what CI runs (`.github/`; on GitLab
  [these](gitlab.md#issues-a-mission-works-on)), when the repository or the switch was taken away meanwhile, or when the forge refuses the push.
- **More work on a draft.** A mission can work on the review comments and failed checks of a draft that one of its own tasks opened
  ([how to ask](../guides/missions.md#let-it-work-on-github-or-gitlab-issues)). The result goes to the same branch as new commits, never forced,
  with one comment. Before the push Vornik looks again: a draft that was closed, marked ready or changed by somebody else gets
  nothing, and the task stops and asks. The workflow is the one for issues, so tell its first step that a task can also be
  about a draft whose change is already in the project folder.
- **A first step that asks whether the bug is still there** has to compare with
  `origin/<default branch>`: a repeated task starts at its own earlier work
  ([wording](../guides/missions.md#let-it-work-on-github-or-gitlab-issues)). A task that ends
  without a draft although it kept commits says so, with their number.
- **The issue counts as outside text**, because anybody may have written it. So do the comments and logs of a draft. With
  `taint_lineage.mode: enforce` every such draft waits for you before anything is pushed; with `judge` a second model decides first.
- The agent still gets no credential: Vornik pushes.
