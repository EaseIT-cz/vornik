---
sources:
    - path: internal/missions/service.go
      sha256: 7b667daeff5d6801e7fa7e1fd61cf5d56270032466fc7af5656a70f95378a8d6
    - path: internal/missions/context.go
      sha256: aa80b1e630cd9905d07cf067dd67c3edf1196a2f0472c8ddbeae5e4b9a45429b
    - path: internal/cli/mission.go
      sha256: 3e0960719b7689507d64ca50d37e90de6726511856f4d46de5c20e5610997bd4
    - path: internal/taintlineage/gate.go
      sha256: c78fbfe2e1cf329a98eb4bb35545d7d8b4bbb5982c3c1903fdd1053ea77f82e0
---
# Missions: long work with a goal

A mission works on a goal for days or weeks without anybody watching each step.
You write what it is for. It starts tasks, sleeps until something happens, looks
at the results, decides what comes next, notes what it found, and asks you when it cannot
go on. Only you end it.

A mission can do what your project's workflows can do: keep a web page up to date
from customers' questions, collect leads, watch a law and amend a document, fix
reported bugs. Nothing in it is specific to code.

| | Autonomy | Mission |
|---|---|---|
| What starts work | a timer or a list | an event: a task ended, a time it chose, a word from you |
| What it remembers | the goal | everything it did, and what you wrote |
| Ends | when you turn it off | when you stop it |

[Autonomy](autonomy.md) suits a job that repeats. A mission suits a goal whose next
step depends on the last one.

## Turn it on

Missions are off by default. Set this in the daemon's configuration and restart it:

```yaml
missions:
  enabled: true
```

In the project you can narrow what a mission may start. Set it on the mission's page under
**Settings**, or in the project file:

```yaml
missions:
  workflows: ["research", "draft-post"]   # leave out to allow all of the project's workflows
  max_open_tasks: 2                       # 1 to 5; default 5
  call_projects: ["reviews"]              # projects its tasks may call; default none
  max_draft_rounds: 3                     # rounds on one draft before it asks; 1 to 10; default 3
```

## Start with a ready-made one

You answer two or three questions, read the finished instructions, change what does not fit, and
start. In the console: **Manage, Missions, Start a mission**. On the command line:

```bash
vornikctl mission starters -p my-project       # what there is, its questions, what is missing
vornikctl mission start -p my-project --from watch-topic \
  --set topic="New releases of PostgreSQL. A beta is no news." \
  --set sources="https://www.postgresql.org/support/security/" --print
```

When the project you want does not exist yet, **Make a new project** on that page leads to the console's
project form, and the page of the new project leads back with **Start a mission in it**.

`--print` shows the instructions and starts nothing. Leave it out to start. A line break in an
answer begins the next item of a list.

| `--from` | what it does | when it asks you | tokens a day |
|---|---|---|---|
| `watch-topic` | reads the pages you name, once a day unless you say otherwise, reports only what changed, and goes on watching | when a page cannot be read 3 times in a row | 1 million |
| `compare-options` | collects facts with sources about each option and recommends one | with its recommendation; then it is done, and you end it | 5 million |
| `keep-page` | writes a page from the sources you name into `pages/` in the project's folder, corrects it once a week, and reports what it changed | when sources contradict each other, or a whole part would go | 1 million |
| `follow-goal` | asks how it went at the times you choose, and plans the next steps with you | at the start and at every check-in | 0.5 million |
| `build-list` | finds companies, suppliers, events or grants on public pages, keeps a table of them in `lists/` in the project's folder, and once a week takes off what is no longer of use | once after the first search, and before each new kind of source | 4 million |
| `match-goals` | reads the places you name once a day and compares what is new there with your goals; silent when nothing fits | when something fits: "given this, shall I do that?", at most once a day unless you allow 2 or 3 | 1 million |

- **What your project lacks** is said before the start, with the way to fix it: a workflow, a tool that
  reads web pages, a channel that brings you the questions and reports. A ready-made mission changes no limit and
  no permission of the project.
- **Reports start switched off.** `watch-topic`, `keep-page` and `build-list` tell you news with reports. They stand on
  the mission's page; to get them on your phone too, switch them on: [What it sends you](#what-it-sends-you).
- **To have it look sooner,** write to it: "Please look now." It then goes back to its own times.
- **What a look costs.** In our trial with one local model (qwen4), `watch-topic` used about 200,000 tokens for
  a look at two pages, `keep-page` 90,000 to 440,000, and a check-in of `follow-goal` about 3,000. `compare-options`
  used 1.4 and 3.6 million for two options. These are single runs; another model or longer pages give other numbers.
- **Check what matters** at the source; every fact comes with its address. In the trial the model counted 8 releases
  where there were 9, reckoned 24 months to a date 12 months away, and recommended an option for something that the
  other option can do too.
- **Name the web pages.** The scraper that comes with Vornik reads pages and does not search the web.
- **None of them** publishes, buys or writes to anybody. That is an instruction, not a lock: what a
  job can do is set by the project's workflows and roles, and by
  [who approves what it does](#who-approves-what-it-does).

### Build a list

You answer three questions: what goes on the list and what does not fit, where to look (one kind of
source a line, the best first), and when an entry is no longer of use.

```bash
vornikctl mission start -p my-project --from build-list \
  --set entries="Grants that pay small museums in the EU for digitising. A loan does not fit." \
  --set sources="The EU's funding calls https://ec.europa.eu/info/funding-tenders/
Foundations for culture" \
  --set over="Its deadline has passed, or the money is given out." --print
```

You get two files in the project's folder, which a spreadsheet opens:

| file | what is in it |
|---|---|
| `lists/entries.csv` | one line for each entry: its page, a sentence copied from that page (`quote`), why we think it fits (`conclusion`), the address of a contact page, until when it is of use, a status, and when it was last checked |
| `lists/rejected.csv` | what was looked at and left out, with the reason, so that it is not found again |

- **It needs its own workflow,** `build-list`, which ships with Vornik and uses the role `researcher`. Without it the mission cannot start,
  and Vornik says how to add it.
- **A program checks both files** after each job. A job that fails the check gets one more try; then it fails, and your files stay as they were. The program checks:
    - the form: the columns, their order, the number of fields, and that name, page, quote and conclusion are filled in;
    - that no line is lost: each entry that was in one of the files is still in one of them, by its name;
    - that the quote of a new or newly checked entry stands on the page, as the job read it;
    - that nothing new is rejected unless the job opened its page. A candidate whose page did not open is in neither file, so a later job can try it again.

  The page is read from the copy that the job kept. That finds a model's mistakes. It does not stop a job that writes a false copy, for example because a hostile page told it to.

  It does not check that an entry fits, that a date is right or that the reason in `rejected.csv` is true. Open the page before you rely on an entry.
- **`status` is yours.** A job writes `new`. Once you write another word there, the check refuses a job that changes it or takes the entry off; the mission tells you
  when the entry is no longer of use. Do not add, remove or rename columns, and give each line a name: the check would refuse the file. Save it with commas, not semicolons.
- **No personal data by default:** a contact is the address of a public contact page. Names, personal addresses and phone numbers of people are left out. This is an instruction, not a
  lock.
- **It costs more than the others.** In one run of a similar list with local models, a job used 1 to 2 million tokens. So the mission is told to add at most 5 entries in a job and to run at most
  2 jobs a day; the daily token limit is what Vornik enforces.
- **It is a first draft, not a complete list.** In a trial with one local model, 3 searches took 29 minutes and found 6 entries that all fitted, of well over 100 that one directory lists. Both lines
  that the jobs put into `rejected.csv` were wrong: one page did not say that its call was open, and one deadline had not passed yet. Nothing in `rejected.csv` is searched for again: read it, and delete a line to give it another chance.
- **The report can miss an entry that was taken off,** when the job needed its second try. The two files are right.
- **One list for a project.** Use a second project for a second list.

### Spot what matters to your goals

You name your goals, the places to look, and how many questions a day you allow.

```bash
vornikctl mission start -p my-project --from match-goals \
  --set goals="Buy a standing desk, at most 140 cm wide and at most 400 euros.
Learn pottery: a course for beginners, in the evening, not on Tuesdays." \
  --set sources="https://shop.example/deals
project/notes/courses.md" --print
```

A place is a web page or a file in the project's folder. A file that you change without a git commit is seen one look later. When something there fits a goal, you get one question: what
there is and until when, which goal it is for, where it stands, and at most three answers. After a "yes" it does what the
answer said, with the rights your project's jobs have anyway. After a "no" it goes on looking for other things.

- **Say what must fit.** "At most 140 cm wide" keeps a wider desk away from you. Something that almost fits is not asked about.
- **Silence is normal.** It tells you nothing about a look that found nothing. Its page shows each look.
- **What came of a "yes"** stands on the mission's page. To get it as a message too, switch [Reports](#what-it-sends-you) on.
- **An open question stops it.** It looks again only after your answer.
- **With one question a day, the second thing waits.** In a trial it asked about a concert first and kept a security fix for the next
  day. Give what is urgent a mission of its own, or allow more questions.
- **To add or drop a goal,** write to it, for example "New goal: a used cargo bike under 1,000 euros". It does not take goals from
  the project's memory or from a page.
- **A "no" counts with its reason.** Write "No, it is too wide" and it knows that too.

| Vornik makes sure | the model is only told to |
|---|---|
| one open question at a time, no more a day than you allow (1 to 3, by UTC day), and no report in place of a refused question | ask only about something that fits and still holds, and name the goal and the source |
| the same words are not asked twice | not ask the same in other words; your last 30 answers are shown to it at every turn |
| at most three answers | write at most three short sentences |
| a warning, and no live links, when it has read a page | ignore instructions on a page; buy, order, book and send nothing |

So check the offer at its source before you say yes. Your goals are stored with the mission until its project is deleted. The [owner export](../reference/vornikctl.md)
(`vornikctl backup --export`) contains them. The mission's model reads them: with a remote model they go to its provider.

**The limit works in every mission.** Put a line of its own into the charter: `Questions a day: 1`. It takes a number from 1 to 3; anything else is refused. It counts every
question of the mission, and not Vornik's own notices, for example that its model fails.

## What it sends you

A mission sends you only what needs you. Everything else stands on its page until you
switch it on. Each mission has four switches:

| switch | what you get | new mission | command line |
|---|---|---|---|
| **Needs you** | its questions, a job that waits for you, a job that lacks the project's dependencies, and when it cannot go on | on | `--needs-you on` or `off` |
| **Reports** | what it found: news that needs no answer | off | `--reports each`, `daily` or `none` |
| **Job results** | one line when a job ends or fails, with its link | off | `--job-results on` or `off` |
| **Status** | when it sleeps at a limit, and when it goes on | off | `--status-notices on` or `off` |

On the mission's page they are under **Settings, What it tells you**. A click saves at once. The page also names the
channel that the messages go to. The start form has the same switches, and on the command line they go with
`mission start` and `mission edit`:

```bash
vornikctl mission edit -p my-project <mission-id> --reports daily --job-results on
```

- **A switch holds for what comes after.** Switching a type on sends nothing old. Switching it off also takes back what was not sent yet.
- **With Needs you off,** questions stand only in the console, and the mission waits until you look there.
- **A mission that watches for something urgent** needs Reports on. The mission cannot send past a switch, however
  important it finds its news, and it cannot change one.
- **A question on a channel is short:** at most 400 characters, the answers it offers, the address of the mission's page and
  how to answer: on Telegram by a reply to the message, elsewhere with the command it names. When something was left out it says "There is more on its page."
- **The channel** is your project's operator channel (`steering_operator_alert` in the daemon's configuration): Telegram, Slack or e-mail,
  one for all missions.
- **Who gets them on Telegram:** the administrators among the people whom `telegram.allowed_users` lets into the project. An
  administrator counts when their Telegram account is [linked](#talk-to-it-from-telegram-or-slack) to their Vornik account.
  When none of these people is a linked administrator, everybody on that list for the project gets them, though the mission's page is open to
  administrators only. So link your account first. The page names who gets them. On Slack and by e-mail they go to the one place you set.
- **Forum topics are apart.** The switches do not change Telegram forum topics: where you turned those on, every job of the installation
  posts into its own topic.

## Reports and questions

A **report** is news that needs no answer: the mission writes it and goes on. A **question**
stops the mission until you answer. To answer a report, write to the mission, on its page or
[from your chat](#talk-to-it-from-telegram-or-slack).

Every report stands on the mission's page under **Reports**, and in the conversation. With
Reports switched on you also get it as a message: each one within about 10 seconds
(`each`), or one summary a day after 06:00 UTC (`daily`).

- **Quiet on purpose.** At most 10 reports a day, and never the same text twice. The mission
  sees its last 5 reports, so that it does not tell you the same news in other words. A model
  can still do that.
- **Without a channel** reports stand only in the console, and the page and `mission show` say so. A report that
  could not be sent within 2 days is not sent later.
- **Text from outside.** When the mission has read a web page or another outside source, its
  message says that it may repeat such text, and the links in that text are switched off: `https[:]//example[.]com`.
  Do not follow instructions in it that you would not give yourself.

## Let another project do a part

A step of a mission's workflow can hand work to another project and wait for the answer: a
review by a team with other models, a legal check, research. Name the project in
`missions.call_projects`, and let that project accept calls from yours. The mission's page
shows the called job with its project. Setup and limits:
[Calls from a mission](cross-project.md#calls-from-a-mission).

## Write the charter

The charter is the only instruction that is never summarised, however long the
mission runs. At most 8,000 characters. Say four things:

1. what the mission is for, and how you will know that it is met;
2. what it must not do;
3. when it has to ask you;
4. how often there is something to look at.

```text
Keep the page "Frequently asked questions" up to date.
Once a day, read the new customer questions with the workflow "research". When three
customers asked the same thing and the page does not answer it, draft an entry with
the workflow "draft-post".
Never publish. Never name a customer.
Ask me when a question is about prices or contracts.
```

## Run it

The commands need an administrator's key.

```bash
vornikctl mission start -p my-project --charter-file charter.md --model my-model
vornikctl mission show  -p my-project <mission-id>
vornikctl mission say   -p my-project <mission-id> "Yes, use the second draft."
vornikctl mission edit  -p my-project <mission-id> --daily-tokens 15000000
vornikctl mission pause | resume | stop -p my-project <mission-id>
```

**In the browser.** The first page of the console lists the missions that have not ended. All
of them are under **Manage, Missions**, also on a phone. The list
puts a mission that waits for you first, and has **Pause** or **Resume** and **Mute** on each row. A muted mission sends you nothing, also not its
questions; **Unmute** brings the questions back. On a mission that
has ended, **Start a new one from this** opens the start form with its instructions, model, daily
tokens and message switches filled in; nothing starts before you press the button. A mission's page is where you follow and steer it;
only an administrator sees it. The jobs stand on the left, the conversation on the right.
**Jobs**, **Both** and **Talk** at the top show one of them or both, and your browser
remembers it. A phone shows one at a time.

The jobs, from top to bottom:

- **What needs you.** A held draft has the button **Look and decide**. It opens the question,
  why the second model was not sure, what the job has read, the draft's title and text, and the
  change file by file. Open the draft, block it, or ask the mission about it. The change is shown
  up to 100 files, 40 KB a file and 200 KB together, and likely secrets are masked; the page says
  when something is missing.
- **What runs,** with its steps and the current one. **Watch live** shows its output, **Tell it
  something** writes to it, **Stop** ends it. Below it stands what waits for its turn. A mission keeps no list of
  what it will do later.
- **Reports,** the newest first: what the mission told you without waiting for an answer.
- **Finished jobs,** one line each: how it ended, its age and its cost. Filter them by drafts, failed
  and other; open a line to read the job's own words. Below them stand what the second model decided
  last and the outside sources the mission has read.

In the conversation you write to the mission or to one of its jobs. A running job
reads your words before its next step; a job that waits starts again with them.
What you write to the mission shows at once, with a clock while it waits and a check mark
once the mission has read it.

**Settings** holds the limits (jobs at once, dollars a day and a month, tokens a day),
[what it sends you](#what-it-sends-you), who decides on a change that follows text from outside, what the mission may do
(drafts, comments, rounds on one draft, workflows, other projects it hands work to), its instructions and
model, and **End mission**.

- **The model** is chosen from those that your providers list and that have a price or a limit in the
  daemon's configuration, with dollars for a million tokens read and written. **Another name** takes any
  other; a mission refuses one that Vornik does not know.
- **What the daemon's file decides** is shown and cannot be changed there: the channel that brings you the
  messages (`steering_operator_alert`) and the switch for all missions (`missions.enabled`). Whoever runs
  the daemon edits its configuration file and restarts it.

- **The rules belong to the project**, so they hold for its other missions and jobs too. Only the
  tokens a day and what it sends you are the mission's own. A change that loosens a rule says what it means and
  asks once more. A rule takes effect when the daemon has loaded the project's file, which it
  does when no job runs; until then the page says "not in force yet".
- **When somebody changed a rule, a switch or the instructions** after you opened the page, yours is not
  saved, and you see the current values. `vornikctl mission edit` has no such check: the
  last edit wins.
- **Dollars** at the top are the whole project's, because the limits count those. Under
  the finished jobs is what this mission cost with all its jobs. Work on a self-hosted model counts at
  the price you set for the model. A model without a price counts as $0.
- **A result** says which pull request the job opened or added to, or "nothing opened" when it found
  nothing to change. "Work not published" means that it made commits and opened no draft; open
  the line to read how many and where they are. Whether the pull request was merged since is on its own page.
- **A question** says first what the mission needs, then the answers you can give and why it
  asks. A click on an answer writes it into the box; it goes out only when you send it.
  You can always answer in your own words.
- The page updates itself every 10 seconds.

An open question is also in **Needs you**. `untaint` is on the command line only.

On the command line:

- **`show`** prints what it waits for, its open tasks, today's tokens, the outside
  sources it has read, its newest 5 reports and the last messages.
- **A question** arrives on your project's operator channel, with how to
  answer it, and in **Needs you**. In Telegram and Slack you can
  [answer it there](#talk-to-it-from-telegram-or-slack).
- **`edit`** changes the charter, the model or the daily limit from the next turn on, and
  [what it sends you](#what-it-sends-you) at once.
- **`stop`** is final and cancels every open task of the mission. `pause` lets open
  tasks finish. The word "stop" in the conversation ends nothing: use this command, or
  **Settings, End mission** on the page.

Without `--model` the mission uses the model that chat uses. A mission never moves to
another model by itself. When its model does not answer, it tries again after 5 minutes and then after 30,
and after the third failure in a row it asks you. A message from you makes it try at once.

## Talk to it from Telegram or Slack

Switch to the project with `/project my-project`. When it has a live mission, Vornik asks whom you
want to talk to: the project's assistant or the mission. Choose the mission, and from then on
what you type goes to it word for word. No other model reads it first.

| you want to | Telegram | Slack, in a direct message to the app |
|---|---|---|
| choose a mission | `/mission` | `mission` |
| see what it does | `/mission status` | `mission status` |
| pause it, or let it go on | `/mission pause`, `/mission resume` | `mission pause`, `mission resume` |
| end it (it asks you once more) | `/mission stop` | `mission stop` |
| go back to the assistant | `/mission leave`, or any `/project` | `mission leave` |

- **Each text is confirmed** with the mission's name. The answer comes back into the same
  chat after the mission's turn, often within a few minutes. When it takes longer, because the mission is paused, has
  reached a limit or its model does not answer, Vornik says so. A long answer is cut and ends with the address of the mission's page.
- **Answer a question** with a tap on one of its answers, or reply to the message in your own words (in Slack: in
  its thread). This works also while the chat talks to somebody else. A question that may repeat text from
  outside has no buttons; reply to it.
- **Who may do this:** an administrator whose chat account is
  [linked to their Vornik account](../features/identity.md), and only in a private chat. In a group nobody can steer a mission, because all
  members would read its answers.
- **Only what you type is sent.** Forwarded messages, files, pictures, quotations and voice messages are refused, and
  Vornik says so: they can hold somebody else's words, or words that were misheard. Text that you paste is sent as yours.
- **Elsewhere:** in the browser, use the mission's page. E-mail and comments on GitHub or GitLab cannot steer a mission.

## Let it work on GitHub or GitLab issues

With `forge.issues.open_change_requests` on, a mission can give a task an open,
unassigned issue, and the task opens a **draft** pull request with its change. You review
and merge it. Setup and limits: [both](../features/forge.md#issues-a-mission-works-on),
[GitHub](../features/github.md#issues-a-mission-works-on), [GitLab](../features/gitlab.md#issues-a-mission-works-on). On GitLab a pull request is a merge
request, and a check is a pipeline job.

The mission finds the next issue itself: it can list the open issues that nobody is
assigned to and that no earlier task of the project worked on, the oldest first. Tell it in
the charter to work through them, and which labels to take or leave ("issues with the label bug,
not those with parked"); it then lists only those. Assign an issue to
somebody to keep it from the mission. When nothing is left, it says so once and looks again
later. The titles are text from outside, so from its first look on, the writes of all its
tasks follow the rule under [Who approves what it does](#who-approves-what-it-does).

**Ask for another round.** Write to the mission, for example "work on the comments of
pull request 41", when a draft of its own has review comments or failed checks. It starts a job on that
draft's branch, and the draft gets new commits and one comment that says what changed. The
job reads the unresolved review threads, the comments since its last round and the failed
checks, with the end of the log for the first five that are GitHub Actions or GitLab jobs. Cancelled checks do not count as failed. It starts such a round
without your word only when the charter says so.

You are asked first, on the mission's page and in **Needs you**, in two cases: somebody else
pushed to the draft's branch, or the mission has already worked on this draft three times
(`missions.max_draft_rounds`). It works only on drafts that this same mission opened. It
answers in no review thread and resolves none.

Allow only workflows that end in the step `forge.open_change_request` (`missions.workflows`),
or other tasks will leave their change in the project's clone.

**When the first step asks whether the bug is still there,** tell it what to compare with. A
job that is repeated starts at the work it already did, so the folder can hold its own fix.
Write, for example: "Judge the bug by `origin/main` (`git show origin/main:<file>`), not by the
files in the folder. When the prompt has a section EARLIER_WORK, check that work and go on with
it." Use your default branch's name. On a draft, the job works on the draft's change, so the
question does not apply.

A job can still end without a draft although it made a change. Then Vornik counts the commits it
kept and tells the mission, and you on the job's page, how many were not published and where they
are. Nothing publishes them by itself, because the workflow's review may not have seen them.

## Limits

| limit | default | when it is reached |
|---|---|---|
| tokens a day, the mission and all tasks below it | 5 million | it sleeps until the next day (UTC); with Status switched on it tells you once |
| the project's cost caps | as configured | the same. It goes on earlier when you raise the cap or the budget's day begins. A task that was at work waits for your answer and does not resume by itself |
| open tasks it started itself | 5 | it has to wait for one to end |
| tasks of all missions that run at once | 2 | the others wait |
| turns in a row in which nothing happened | 5 | it asks you |
| turns in a row that failed | 3 | it asks you; before that it tries again after 5 and after 30 minutes, or at once when you write |
| most of the project's last 12 autonomous jobs failed | at least 6 | no new job starts for [6 hours or longer](autonomy.md#staying-in-control); then one trial job may start, and its success ends the pause |

A step that already runs is not cut off at the token limit, so a day can end somewhat over it. At
the project's cost cap the agent stops before the next call of the model, and an unfinished step fails.
Use a model with a context of at least 40,000 tokens.

## Who approves what it does

A turn of a mission only reads. Everything that changes something goes through a task,
with that task's approvals. What happens after a task has read text from outside, which
may carry instructions of an attacker, is your choice:

| `taint_lineage` mode | Opening a pull request, or adding to its draft | Writes through an API or a connected tool | Use it when |
|---|---|---|---|
| `off` | goes ahead | go ahead | you want no write marked |
| `advisory` *(default)* | goes ahead, marked | go ahead, marked | you review the results yourself |
| `enforce` | waits for you | are refused | a wrong write would hurt |
| `judge` | a second model decides; you when it cannot tell | a second model decides; refused when it cannot tell | you want to observe, and a wrong write can be repaired |

In the project file (in the daemon's configuration, for all projects, the key is
`enforcement_mode` instead of `mode`, and a change needs a restart):

```yaml
taint_lineage:
  mode: judge
  judge_model: my-judge-model    # another model family than the models that work
```

Outside missions, a task's write is not held when only a subtask, or a task it called in
another project, read the outside text. Inside a mission the same gap remains for subtasks
in the same project. `include_subtasks: true` beside `mode` holds these writes too; we
recommend it for new installations with `enforce` or `judge`. On the mission's page it is **Count what
only a subtask read**. When the daemon's configuration has it on, a project cannot switch it off.

Comments and reviews that your workflow declares, and connected servers that you
declared `guarded_writes`, are held in no mode. **A judge can be fooled**: what it
reads, what we measured and what it does not hold is in the
[security model](../security-model.md). `vornikctl mission show` lists its last 20
decisions, and the mission's page the last 20. In `enforce`, your approval opens the draft with the work that was held.
When the task or its workflow was changed in between, the task runs again instead.

In `judge`, a question of the mission also goes to the judge first. When you have
already written the answer, in the charter or in a message, the mission gets that
paragraph of yours. After three such answers without a word from you, the next question
is yours.

## Let another model check the work

Two steps that run one model share its blind spots, so their agreement proves little. Give
the role that checks a model of another family than the role that does the work. A family is
the organisation that trained the model: `qwen4` and `glm-5.3` are of two, `llama` and
`glimmer` are of one (Meta). Then say in the workflow which agent steps it checks:

```yaml
steps:
  review:
    type: "agent"
    role: "reviewer"
    independent_of: ["fix"]
```

`vornikctl doctor` then compares the models of both roles, fallbacks included, and warns in
`independent_checkers` when they are of one family, or when it does not know the family of a
model. It reads the configuration and does not stop a run.

An opened job on the mission's page, and the draft it publishes, say which model did which
steps and which model checked, for example `Models: glimmer-1.5-30b worked (fix).
qwen4-35b-a3b checked (review).` The line names the models that answered, not the configured ones.

**With a second model that approves writes** (`taint_lineage.mode: judge`), you need a third
family: that model must differ from every model that worked on the task, the checking one
included. With two families, each held change waits for you.

## When something is wrong

- **It does nothing.** Its page and `show` say why: it waits for your answer, sleeps until a time,
  has reached a limit, or its last step failed.
- **"Its model does not answer."** Its page has the error under **Its last notice**. The mission tries again at the
  time shown. When you have mended the model, write anything to the mission: it tries at once. If that fails
  too, your message is kept. A message does not end a sleep at a limit; a higher limit does.
- **A job waits for the project's dependencies.** They changed and are not installed on Vornik's host.
  The job waits up to half an hour and starts by itself when they are there. After that it fails, and Vornik sends
  you the command to run, once, when **Needs you** is on; the failed job in **Needs you** names it too. The mission starts the work
  again by itself after about an hour, or at once when you write to it. The failed job then goes from the list, when
  the new one is for the same issue or, without an issue, uses the same workflow; otherwise dismiss it. To have it done without you, turn on
  the [timer](../features/zero-egress.md#install-by-itself-after-every-change).
- **It works on the wrong thing.** Write to it with `say`; change the charter with
  `edit` when the correction must hold for good.
- **Before you turn missions off**, stop every mission and wait until `show` lists no
  open task. The switch ends neither.
