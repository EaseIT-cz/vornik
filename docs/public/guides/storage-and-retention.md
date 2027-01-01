---
sources:
    - path: docs/operator/storage-and-retention.md
      sha256: b3b02f2c58e6374f8d0348a8d071ad0f156be1521b8557e16d8eb22b29369e28
---
# Storage and Retention

vornik produces two kinds of data that grow over time: **artifacts** (files
agents read and write) and **operational history** (task records, execution
logs, cost rows). This guide covers where artifacts live, how to keep history
from growing without bound, and how to back up and restore a deployment.

All settings here live in your daemon config
(`~/.config/vornik/config.yaml`; the Enterprise package:
`/etc/vornik/vornik.yaml`). See
[Configuration reference](../reference/configuration.md) for the full key
list.

---

## Artifact storage

By default vornik stores artifacts on the local filesystem. You can instead
point it at an S3-compatible object store — AWS S3, MinIO, or Ceph RGW — which
is the better choice for durability and for deployments that may scale beyond
a single host.

### Filesystem (default)

```yaml
storage:
  artifacts_path: /var/lib/vornik/artifacts
  # backend: "filesystem"   # default; may be omitted
```

### AWS S3

```yaml
storage:
  artifacts_path: /var/lib/vornik/artifacts   # still used for staging
  backend: "s3"
  s3:
    region: "us-east-1"
    bucket: "vornik-prod-artifacts"
    prefix: "vornik/prod"
    # Leave endpoint and credentials empty to use the AWS SDK's
    # default resolver and credential chain (IAM role, ~/.aws, env).
```

For production, prefer an IAM role over static credentials. Run the daemon
under an instance profile that grants only the permissions it needs:
`s3:PutObject`, `s3:GetObject`, `s3:DeleteObject`, and `s3:ListBucket` on your
bucket and its contents.

### MinIO (local development)

```yaml
storage:
  artifacts_path: /var/lib/vornik/artifacts
  backend: "s3"
  s3:
    endpoint: "http://localhost:9000"
    region: "us-east-1"          # MinIO accepts any non-empty value
    bucket: "vornik-dev"
    access_key_id: "minioadmin"
    secret_access_key: "minioadmin"
    use_path_style: true         # required for MinIO
    force_ssl: false             # only safe for localhost development
```

### Credentials via environment

You can leave the credential fields blank in YAML and supply them via
environment variables instead — the recommended pattern for production:

```bash
export VORNIK_STORAGE_S3_ACCESS_KEY_ID="AKIAIOSFODNN7EXAMPLE"
export VORNIK_STORAGE_S3_SECRET_ACCESS_KEY="wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
```

!!! warning "Create the bucket first, and mind TLS"
    vornik does not create buckets for you. When it starts it tries to list
    the bucket, and logs an error if it cannot. It starts all the same, and the
    first file that a task stores then fails. It does not check whether it may
    write: a missing write permission shows at the first stored file.
    Versioning, object lock, and lifecycle policies are yours to configure and
    are recommended for production.

    `force_ssl` defaults to `true` and refuses plain-HTTP endpoints. Only set
    it to `false` for local MinIO development.

---

## Retention

The retention sweeper prunes old operational data on a schedule. It is **off
by default** — nothing is deleted until you enable it. Each category of data
has its own age threshold in days.

```yaml
retention:
  enabled: true            # default: false - opt in
  interval: "6h"
  task_llm_usage_days: 90  # cost history
  tool_audit_days: 180     # tool-call and recall audit (never below 180, see below)
  tasks_days: 60           # finished tasks: completed, failed, cancelled or closed
  executions_days: 60      # finished executions
  artifacts_days: 60       # artifact records and their files
  task_messages_days: 30   # messages of tasks (0 = keep with the parent task)
  memory_chunks_days: 0    # long-term memory (0 = no limit beyond each kind's own)
```

What the defaults mean:

- `tool_audit_days` never resolves below **180 days** (six months), whatever
  the daemon or a project sets. That is the minimum the EU AI Act (Art 26(6))
  asks deployers of high-risk AI systems to keep these logs. Raise the floor
  with `tool_audit_floor_days`. To keep them for less — because another law
  requires a shorter period, or because yours is not a high-risk deployment —
  set `tool_audit_floor_override: true` and say which in
  `tool_audit_floor_override_basis`; an override without a basis is ignored.
  The record of a connected assistant's refused calls (shown on its page
  under **Manage → Coding agents**) is kept for the same time, and so is the
  memory recall audit: the text of each memory search and which records it
  returned. Before 2026.11.3 the recall audit was never pruned. Since 2027.1.0 the
  safety checks of tool calls, with the arguments of each checked call, go at the same age.
  Before, only deleting the project removed them. Erasing a person hides that person in them.

- `memory_chunks_days: 0` sets no age limit across all long-term memory, which is
  right for most deployments. Each kind of memory still has its own period: by default, specs and
  decisions that agents store stay, and the others go after 7 days (diagnostics) to 90 days
  (research, notes from chats). Set a value only if you want an upper limit for every kind.
- Text a task read from outside is kept with the task while `taint_lineage.mode` is `judge`,
  after secrets are removed, and is deleted with it (`tasks_days`). `enforce` keeps a hash.
- `task_messages_days: 0` means the messages of a task are pruned only with
  the task. Set it to remove them sooner. It does not cover chats: see
  [Chats](#chats).

### Records under a restriction

Since 2027.1.0 no automatic clean-up deletes records of a person whose data is restricted
(`vornikctl subject restrict`, GDPR Art 18), for example because they need them for a legal claim.
This covers their tasks' messages, chat turns, memory records and files that are linked to them.
Records that cannot be linked to a person, such as the tool-call audit, model usage and stored step
texts, still go at their own age. A
task with such a message stays, with all its messages. After the restriction is
lifted, the next sweep deletes what is past its age. The daemon's log, `vornikctl retention` and the
preview on the project page say how many records were kept.

Deleting a project that has such records stops and says how many records of how many people
are restricted. To delete them too, tick the box next to **Delete now** on the project page, or use
`vornikctl project delete-now <project> --confirm-restricted`, or send
`{"confirm_restricted": true}` to the API. An administrator can do this,
or a managed instance's owner. The audit log records who confirmed. When the grace
period of an archived project ends, Vornik does not confirm by itself: the project waits, and
the project page and the log say why.

### Chats

- **Web chat.** Vornik deletes a web chat 30 days after its last message or task
  update; nobody can open it then. This runs with the sweeper off too and has no
  setting. A chat stays longer while the processing of its person's data is
  restricted (`vornikctl subject restrict`).
- **Telegram, Slack, e-mail and GitHub.** The conversation Vornik keeps for these
  channels has no period. Only the erasure of a person removes it, and in
  Telegram `/new`.
- **Deleting a project** deletes its web chats. It leaves the conversations of the
  other channels, and web chats from before 2027.1.0: those can hold text of
  several projects, and go after the 30 days.
- **On SQLite** no chat is stored. A restart ends every chat.

### Copies of conversations: diagnostic caches and upgrade dumps

Some stores hold *copies* of conversation text rather than the original.
An erasure empties the task traces, but does not reach project summaries and
upgrade dumps directly, so each store has a limit on how long it can keep a copy. These limits are always on while the sweeper is
enabled; setting a key to `0` means "use the default", not "keep forever".

```yaml
retention:
  blackbox_trace_cache_days: 1   # assembled task traces (default 1 day)
  project_gists_days: 7          # project summaries and their narrative (default 7)
  upgrade_dump_keep: 2           # database dumps left by vornik-update.sh
  upgrade_dump_grace_days: 14    # kept this long after their upgrade succeeded
  upgrade_dump_dir: ""           # where the backups are; empty = your home directory
```

- **Task traces** (the black box's trace view) are a cache: a trace older than
  a day is rebuilt from the original records when you open it, so nothing is
  lost by removing it.
- **Project summaries** are rebuilt every few minutes while a project's
  memory loop runs. A summary that has not been refreshed for a week, and a
  narrative that has not been rewritten for a week, are removed. A project
  page then shows its "no summary yet" state until the loop runs again.
- **Upgrade dumps.** Each run of `vornik-update.sh` saves a full copy of the
  database in `<home>/vornik-upgrade-backup-<date>/`. The newest two are
  kept at most, and each is removed 14 days after the upgrade that wrote it
  succeeded. The newest dump of an upgrade that did *not* succeed is kept until
  a later upgrade runs: it is your way back. Only the dump file is removed;
  the previous binaries and the run's record stay, and the record notes when
  and why the dump went. `vornik-update.sh` applies this at the end of every
  successful upgrade, and the sweeper applies it between upgrades.

```bash
vornikctl retention upgrade-dumps            # preview
vornikctl retention upgrade-dumps --apply    # delete the dumps past the policy
```

`vornikctl doctor` reports dumps past the policy as `upgrade_dumps`.

!!! warning "With the sweeper off"
    With `retention.enabled: false` (the default) the task-trace cache and the
    project summaries keep their copies indefinitely. Upgrade dumps are still
    pruned, but only when an upgrade runs.

    The fixed-grace cleanups run either way: expired sign-in sessions,
    expired or revoked API keys, used pairing codes, the companion sign-in
    codes and tokens, push targets of finished tasks (with their bearer
    tokens), companion events and web chats. Each goes 7 days after it falls due, except
    companion sign-in codes (1 day), companion clients unused for 30 days and
    [web chats](#chats) (30 days after their last message or task update). They have
    no setting: they remove stored credentials, dead rows and chats nobody can open.

### Per-project overrides

Any of these thresholds can be set on an individual project's config to
override the daemon default. A common pattern is keeping cost data longer for
billing while trimming chat sooner:

```yaml
# In a project config:
retention:
  task_llm_usage_days: 365
  task_messages_days: 14
```

The minimum effective retention is one day. Setting a field to `0` means
"inherit the default," not "delete immediately."

### Recording a project's model exchanges

A project can opt in to keeping every model request and response of its agent
steps, redacted, for replay and post-mortem:

```yaml
# projects/<id>.yaml
recording:
  llm_exchanges: true    # default false
```

Off by default because it costs storage: one row per model call carrying the
whole conversation at that point, so a 30-iteration step stores roughly 30
times its final context. The rows live exactly as long as their execution and
are swept with it; `vornikctl retention preview` reports how many are waiting
under `llm_exchanges`. Read them back with
`vornikctl execution exchanges <executionId> <stepId>`, or export a replayable
recording with `--export`. The switch is read at each model call, so a reload
takes effect at a running step's next request.

### Reading what a step was handed and what it handed back

Every agent step keeps, beside the prompt its model was first told, the two
files at the container boundary: the `task.json` the daemon wrote for the
container and the `result.json` the container wrote back. Both are stored
after secret redaction (a `[REDACTED:type]` marker stands where a credential
was, so do not read the stored input as exactly what the container saw where
one appears), content-addressed, and removed with their run
(`executions_days`); there is no separate setting. Deleting a project removes them
at once, unless a step of another project has the same text. The step's figures (model,
outcome, times) stay for quality trends. A file over 4 MiB is not stored; `vornik_executor_step_io_skipped_total` counts it.

```
vornikctl execution input  <executionId> <stepId> [--export task.json]
vornikctl execution result <executionId> <stepId> [--export result.json]
```

Bare JSON on stdout, so both pipe into `jq`; `--export` writes the file with
mode 0600. A step run before the daemon kept these files answers "not
recorded", and one whose file has since been pruned answers "gone".

### Previewing and applying

`vornikctl retention` runs in preview mode by default — it shows what *would*
be pruned without deleting anything. Add `--apply` to actually delete.

```bash
# Preview across every project (no deletes)
vornikctl retention

# Preview a single project
vornikctl retention --project personal-assistant

# Actually prune
vornikctl retention --project personal-assistant --apply

# Machine-readable output
vornikctl retention --json
```

!!! danger "Artifact pruning is permanent"
    Pruning removes the file, on disk or in your S3 bucket, and then its
    record. Vornik cannot undo it: recovery means restoring from a backup. Run a
    preview first.

- **When a file cannot be deleted**, its record stays, with its execution and
  task. `files_failed` in the table (`artifact_files_failed` in the JSON) counts
  these, and the next run tries again. See [the causes](#when-a-file-cannot-be-deleted).
- **A file that two records name stays until both are due.** This happens when a
  step wrote the same output name twice.
- **A pruned execution takes its files with it**, also when `artifacts_days` is
  longer than `executions_days`. Before 2027.1.0 such files stayed on the disk
  without a record.
- **The preview counts files on S3 too.** When the server does not answer, it
  says that the files were not counted.
- **A bucket with versioning keeps old versions** of a deleted file. Add a
  lifecycle rule that expires noncurrent versions.

#### When a file cannot be deleted

The log has one warning for each project, with the first error.

| cause | what to do |
|---|---|
| The S3 server does not answer, or its key may not delete | Correct the server or the key's rights. The next run deletes the files. |
| The daemon's user may not delete in the folder | Correct the owner or the rights of the folder. |
| The file is outside `storage.artifacts_path`, for example because that setting was changed. The log names one such file as `outside_path`. | See below. |

Vornik deletes only in `storage.artifacts_path` and in a project's own
`email.attachment_store_dir`. It leaves a file in another folder alone, in every
run, until you do one of these:

- **Set the folder back:** put the old folder in `storage.artifacts_path` and
  restart Vornik.
- **Move the files:** stop Vornik, make a backup, and move the files to the
  folder that is set now, with the same folders below it. Then correct the
  records, here for PostgreSQL:

    ```sql
    UPDATE artifacts
       SET storage_path = '/new/folder' || substr(storage_path, length('/old/folder') + 1)
     WHERE starts_with(storage_path, '/old/folder/');
    UPDATE extracted_documents
       SET storage_path = '/new/folder' || substr(storage_path, length('/old/folder') + 1)
     WHERE starts_with(storage_path, '/old/folder/');
    ```

#### S3 files that earlier versions left behind

Before 2027.1.0, retention and the erasure of a person's data deleted the
record and left the file in the bucket. No record names these files, so Vornik
cannot list them. To find them, compare the bucket with the records while no
task runs:

```bash
# every file in the bucket, without your storage.s3.prefix
aws s3api list-objects-v2 --bucket BUCKET --prefix PREFIX/ --output json \
  | jq -r '.Contents[].Key' | sed 's|^PREFIX/||' | sort > in-bucket.txt

# every file a record names, without your storage.artifacts_path
psql "$DATABASE_URL" -At -c "SELECT storage_path FROM artifacts" \
  | sed 's|^/var/lib/vornik/artifacts/||' | sort > in-records.txt

comm -23 in-bucket.txt in-records.txt > without-record.txt
```

Without a prefix, leave out `--prefix PREFIX/` and the first `sed`. Read
`without-record.txt` before you delete anything from it. Files left by an
erasure are personal data that somebody asked you to delete, so do this soon
after the update.

#### Text extracted from documents

Vornik keeps the text it takes from documents, pictures and recordings, and the
frames it takes from videos, under `<artifacts_path>/<project>/extracted/`, on the
local disk also with S3. No setting removes them after a period. They go when you
erase a person they are linked to and that they concern alone, erase one source
file with `vornikctl erase artifact` (PostgreSQL; the id of a file that is
already gone works too), or delete the project.

Before 2027.1.0 two cases left a folder that no record names: the erasure of a
person linked to the text, and a second extraction of the same file. Since then a
warning in the log names a folder that a second extraction could not remove.

No command removes these folders. To find and remove them (PostgreSQL), stop
Vornik, make a backup, and compare the folders with the records by name:

```bash
# the name of every folder a record names
psql "$DATABASE_URL" -At -c "SELECT storage_path FROM extracted_documents" \
  | sed 's|.*/||' | sort -u > in-records.txt

# every folder that no record names; put in your storage.artifacts_path
find /var/lib/vornik/artifacts/*/extracted -mindepth 1 -maxdepth 1 -type d \
  | while read -r dir; do
      grep -qxF "$(basename "$dir")" in-records.txt || echo "$dir"
    done > without-record.txt

wc -l in-records.txt without-record.txt
```

Stop here when `in-records.txt` is empty although you use documents: the query
did not reach the right database. Read `without-record.txt`. Then move the folders
out of the way:

```bash
mkdir /var/lib/vornik/leftover-text
while read -r dir; do
  mv "$dir" /var/lib/vornik/leftover-text/
done < without-record.txt
```

Start Vornik, open some documents in the web interface, and delete
`leftover-text`. Vornik finds extracted text only through its record, so it does
not read these folders. A folder left by an erasure is personal data that somebody
asked you to delete: do not keep `leftover-text`, and remember that your backup
has a copy.

Such an erasure also left what memory took from the text. This lists it:

```sql
SELECT c.project_id, c.id, c.source_name
  FROM project_memory_chunks c
 WHERE c.derived_from_extracted_document_id <> ''
   AND NOT EXISTS (SELECT 1 FROM extracted_documents d
                    WHERE d.id = c.derived_from_extracted_document_id);
```

Delete the entries with `vornikctl memory evict --project PROJECT --chunks ID,ID
--reason "..." --confirm`. It also removes the graph data built from them. It
cannot be undone.

### On SQLite

Retention and `vornikctl retention` work on both database drivers. On
SQLite every table the SQLite schema has is pruned on the same windows as on
PostgreSQL. The differences:

- Pruning project memory (`memory_chunks_days`, per-class TTLs) and the
  phone-approved idle-memory flow need PostgreSQL. Project memory itself is
  PostgreSQL-only, so there is normally nothing to prune; if old memory ever
  exists on SQLite, the sweep reports it as kept rather than deleting it.
- Tables SQLite does not have (the response and embedding caches, the
  memory-eviction audit) are skipped.
- SQLite runs without foreign-key enforcement, so since 2026.10.6 vornik
  applies the PostgreSQL cascade itself: deleting or pruning a task,
  execution or artifact also deletes or clears its child rows. Child rows
  left behind by deletes before 2026.10.6 are not cleaned up.
- Since 2026.10.6, wiping an archived project (the grace-period wipe or
  delete-now) works on SQLite too, and a wipe that fails says so instead of
  reporting success.

**After a power loss.** Since 2027.1.0 a power loss or a crash of the
operating system can lose about the last second of work on SQLite. If the
disk had stopped answering, everything since it stopped can be lost. A task
from that time runs again. The database is not damaged.

These are on disk before vornik confirms them, so a power loss does not undo
them: taking access away (a key, device, session, user, group member or
connection), a used one-time code, a deletion or erasure you asked for, the
start of an approved action, configuration changes and stored connection
tokens. Something you had just added or allowed can be missing: check it and
add it again. A cleanup vornik does by itself runs again.

A restart or a crash of vornik itself loses nothing. PostgreSQL loses nothing
that was confirmed, with its default settings.

---

## Backup and restore

### Scheduled backups

From 2026.12.7 the installer and the updater set up a daily backup. A user
timer, `vornik-backup.timer`, runs `vornikctl backup --scheduled` at 03:30 at
low CPU and disk priority. Each run:

- writes a restorable archive named `vornik-scheduled-<date>.tgz` into
  `retention.backup_dir` (default `~/vornik-backups`), mode 0600;
- checks the archive reads to the end before keeping it;
- deletes the oldest scheduled archives beyond `retention.backup_keep`
  (default 7, at least 2).

Only `vornik-scheduled-*` archives are ever deleted: a backup you make by hand
is kept until you remove it. If either unit file already exists, the
installer leaves both alone. `vornikctl doctor` reports the newest archive's
age, and warns when it is more than 26 hours old.

```yaml
retention:
  backup_dir: /srv/vornik-backups   # empty = ~/vornik-backups
  backup_keep: 14                   # 0 = 7
```

The archive holds the secret store's key, so treat it as you treat the host.
Nothing copies it off the machine. To keep a copy elsewhere, sync the
directory, for example `rsync -a ~/vornik-backups/ backup-host:vornik/`.

To turn scheduled backups off: `systemctl --user disable --now
vornik-backup.timer` (the doctor then reports them as turned off, not as a
problem). On a machine without systemd user units, such as macOS, schedule the
same command yourself, for example with cron:

```text
30 3 * * * . ~/.config/vornik/shell-env.sh && ~/.local/bin/vornikctl backup --scheduled
```

The Enterprise package sets up no timer. Run `sudo vornikctl backup --scheduled`
once a day from root's cron; the archives go to `/root/vornik-backups`, unless
`retention.backup_dir` names another folder.

To test a restore without touching the live system, restore an archive into a
scratch database and compare row counts with the live one.

### Backing up by hand

`vornikctl backup` writes one archive that you can restore later. The daemon
may run meanwhile. It works with PostgreSQL; on SQLite it refuses and tells
you what to copy instead.

```bash
# A backup for another machine: with the secrets
vornikctl backup --restorable --out /backups/vornik.tgz

# Without the secrets, auto-named in the current directory
vornikctl backup
```

On the Enterprise package write `sudo vornikctl`: only root and the service user
can read its configuration. When the command warns that a folder is NOT in the
archive, set the key that it names and make the backup again. A package
installed before 2026.12.7 has no `runtime.project_workspace_path` in its
configuration; its value is `/var/lib/vornik/workspaces`.

The archive appears under its name only when it is complete. When the disk
fills up or the folder cannot be written, the command fails, and an older
archive of the same name stays as it was. It is put together in `TMPDIR`
first, so that disk needs room too.

| in the archive | not in the archive |
|---|---|
| the whole database: projects' tasks, results, memory, missions, reminders, accounts, API keys, sealed credentials | the `secrets/` folder, unless you give `--restorable`. It holds `store.key`; without it no sealed credential opens on another machine |
| every result file (filesystem backend) and all project workspaces | symbolic links, sockets and pipes in those folders |
| `config.yaml` and the `configs/` folder | environment variables and files elsewhere, such as `shell-env.sh` and the service's unit file |
| | the program, the agent images and models |

The database is one moment in time. The files are copied after it, so a task
that runs during the backup may have newer files than its record.

!!! note "S3 backends are backed up separately"
    If you use the S3 artifact backend, `vornikctl backup` does **not** copy
    your S3 objects — back the bucket up with native S3 tooling (for example,
    `aws s3 sync`). The database dump and workspaces are still captured.

Backup and restore reach the database with the encryption that `database.sslmode`
asks for. Up to 2027.1.0 they did not: with a database on another machine, set
`PGSSLMODE` to the same value before you run them there. For `verify-ca` and
`verify-full`, also set `PGSSLROOTCERT` to the file with the certificates you trust.
Later versions need that only when the system has no certificate file of its own.

### Restoring on a new machine

1. Install the same version of Vornik or a later one. From
   2027.1.0 an older version refuses the archive and changes nothing. Restore
   also needs the PostgreSQL client `psql` 13.22, 14.19, 15.14, 16.10, 17.6 or later.
   Older ones would run commands that somebody put into the archive, so they are refused.
2. Start the daemon once, so that it makes its tables and its `secrets/`
   folder, then stop it.
3. Take the configuration out of the archive. Restore does not apply it,
   because paths and the database address may differ:
   `mkdir old && tar -xzf vornik.tgz -C old config.yaml configs`.
   Copy `configs/` into place and merge what you need from `config.yaml`.
   On the Enterprise package do this as root, then give the copy to the service
   user: `sudo chown -R vornik:vornik /etc/vornik/configs`. Keep the new
   machine's `database` section. For the old administrator key to work, copy
   it into `api.api_keys` and `admin.allowed_keys`; keys made in Vornik come with the database.
4. Restore. The new daemon has already created its tables, so add `--clean`:

    ```bash
    vornikctl restore --from vornik.tgz --force --clean
    ```

5. *(Enterprise, with the bundled web reader.)* An archive made with
   `--restorable` brings the old machine's web reader token in
   `secrets/scraper.env`. Put the same `SCRAPER_AUTH_TOKEN` line in the `.env`
   beside `scraper.compose.yaml`, in place of the one there, and run
   `podman compose -f scraper.compose.yaml up -d`. Otherwise the web reader
   refuses every call.
6. Start the daemon and run `vornikctl doctor`. `scraper_token` warns when the
   two tokens differ.

The folders may have other paths than on the old machine: restore moves the
files' recorded paths to the new artifacts folder. An archive from before
2027.1.0 does not always name its old folder; when its `config.yaml` sets the
path through an environment variable, the paths stay as they were.

People sign in as before, API keys keep working, waiting questions can be
answered, and missions and reminders go on. Do not run the old machine at the
same time: both would send the same reminders and do the same work.

A phone that approved something after the backup is signed out, because each
approval renews its sign-in. When no other paired device is left, take the
phone's id from `vornikctl devices list`, run `vornikctl devices revoke <id>`
and pair it again with `vornikctl pair-device`. What waited for approval still
waits.

### What restore refuses

It changes nothing when it refuses:

- a database that already has Vornik's tables, projects or tasks, without
  `--clean`. `--clean` **deletes** Vornik's data in that database and puts the
  archive's in its place, in one transaction: if it fails, the old data is
  still there. `--allow-non-empty` skips the check without deleting, and
  usually fails on the tables that exist;
- an archive that is damaged or cut short;
- an archive from a newer version of Vornik;
- an archive with secrets when there is no `secrets/` folder beside
  `config.yaml`;
- a `psql` that is too old, and a dump that holds a command for `psql`: Vornik
  writes none, so somebody changed that archive;
- a dump that runs a program on the database server (`COPY ... PROGRAM`), or that
  adds a PostgreSQL extension that Vornik does not use and the database does not
  have. The message names the line. If your old database had that extension on
  purpose, create it in the new one first;
- run as root: an artifacts or workspaces folder that another user could point
  elsewhere. That is a link out of a folder of theirs or, when they own
  `config.yaml`, a folder that is not theirs;
- a missing `--force`.

Restore only an archive you made or whose maker you trust. In the quickstart,
compose and Helm set-ups the daemon's database role is a superuser, and SQL that
hides what it does can still run programs on the database server. Restore warns
about such a role.

The files are copied after the database. If that step fails, for example on a
full disk, the database is already restored: solve the cause and run the
command again with `--clean`. Files that are already in the folders and not
in the archive stay.

!!! warning "Stop the daemon before restoring"
    Restoring into a database the daemon is actively using has undefined
    results. The `--force` flag is a contract that you have stopped the
    daemon, not a way to skip doing so.

---

## Context budget and tier

Separate from disk storage, each chat session has a token budget — the model's
context window. As a conversation fills that budget, vornik progressively
tightens how many tools it exposes per turn, recovering prompt space exactly
when it matters. This keeps long conversations working instead of failing once
they approach the window limit.

This behavior only turns on when you tell vornik how large the context window
is:

```yaml
chat:
  # Set to your model's context window in tokens to enable tier-aware
  # tool management. 0 (the default) leaves it off.
  context_size: 200000
```

With this set, chat replies carry an `X-Vornik-Context-Tier` header
(`peak`, `good`, `degrading`, or `poor`) that the UI uses to colour the
session's context badge so you can see at a glance how much headroom remains.

If you want guaranteed full-tool turns, either raise the budget or shorten the
conversation with `/summarize`.

---

## Where to go next

- [Cost and caching](cost-and-caching.md) — keep LLM spend predictable.
- [Memory and RAG](../features/memory-rag.md) — what long-term memory stores.
- [Configuration reference](../reference/configuration.md) — every key and its
  default.


## Approval before deleting unused project memory

For a personal knowledge project such as `companion-personal`, add this block to
its **project YAML** in the configuration tree your daemon reads:

```yaml
retention:
  memory_require_approval: true
  memory_idle_days: 365  # optional; 365 is the default in approval mode
```

Then reload the configuration with `vornikctl config reload`. The requests come
from the daemon's retention sweeper, which must be enabled (`retention.enabled: true` in
the daemon config; default interval six hours). Pair an approver phone using
the existing [approval-device setup](assistant-setup.md); pending requests
appear in the inbox and on the paired phone's approval page. The operator alert
channel sends a link when configured, without the source preview.

In this mode, automatic class-TTL and creation-age chunk deletion are disabled
for the project. A final returned recall hit resets its idle clock, including
memory used through context assembly. A never-used or historical chunk with
no recorded use starts from its creation time. No history of old recalls is
invented. The idle window is the greater of `memory_idle_days` and the chunk's
stored original TTL duration, so an explicit longer `ttl_days` is preserved.
Chunks with no expiry remain indefinite and do not receive deletion requests.

After the idle window, the daemon asks on the paired phone before deleting a
specific chunk. The phone shows the project, source, bounded content preview
and last-use date. Approve deletes that chunk and cleans its dependent links
and graph provenance. Reject or leave unanswered to keep it; it remains
searchable, and the daemon can ask again after 30 days. At most 20 requests per
project are proposed each sweep. Only the paired-device principal can decide;
API and companion keys cannot approve. A later recall, content replacement,
TTL extension or retention-policy change invalidates the old deletion request.

`vornikctl retention --apply` also respects this protection; it does not file
phone requests. With no available phone approval service, memory is retained.
Explicit erasure and manual hard eviction remain separate actions. Disabling
approval mode restores legacy TTL and age-based retention, so old expired
chunks can become hidden or be removed by the next sweep. Back up the store
before choosing that policy change.
