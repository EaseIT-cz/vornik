# Updating a Community-Edition install

If you installed Vornik with the [quickstart](quickstart.sh)
(`curl -fsSL https://get.vornik.io | bash`), `vornik-update.sh` upgrades it
**in place** — same topology, no data loss, with a full backup and one-command
rollback. It is the counterpart to the quickstart: the quickstart installs,
this updates.

> **Don't re-run the quickstart one-liner to "update".** The quickstart is
> idempotent and will update the binaries, but `vornik-update.sh` additionally
> takes a DB dump + binary/config backup first and prints exact rollback
> commands — use it for upgrades so you always have a way back.

## Container images are part of the update

After fetching, `--ref main` uses `origin/main`, including when the local
`main` branch is stale. Bare branch names containing slashes behave the same
way. Existing tags retain precedence; use `refs/heads/main` to explicitly
select the local branch.

The updater refuses a target that is an older ancestor of the installed
binary's commit, before backup or checkout. `--yes` and `--force` do not bypass
this check; an intentional rollback requires `--allow-downgrade` and a separate
assessment of database and deployed-config compatibility. `--check` returns
nonzero for a refused downgrade too. When installed provenance is unavailable,
the updater warns that it could not verify downgrade safety. This ancestry
check does not establish compatibility for divergent histories.

> **Since 2026.9.3 the agent image is PULLED, not built.** The release publishes
> it to `ghcr.io/easeit-cz/vornik-agent`, and the updater fetches it **by digest**
> — so an ordinary update no longer spends several minutes building a container.
> Images the release did not publish (the broker, the scraper, the cluster pair)
> are still built locally, and so is the agent image on a host that cannot reach
> the registry. `vornikctl doctor` reports which of your images were pulled and
> which were built.

Agent-side product code ships **inside** the agent image, not in the daemon
binary: `cmd/mcp-bridge`, `cmd/agent-helper` and
`images/vornik-agent/entrypoint.sh` are baked in at build time. An update that
swaps only the binary therefore delivers **half** of any release that changed
both sides.

That is not hypothetical. Commit `356e74cd` ("four agent tools bypassed the
per-role allowlist") changed `internal/agenttools` **and** the agent
entrypoint. Between 2026-07-13 and 2026-08-25 `vornik-update.sh` treated the
image rebuild as opt-in, so installs updated through the documented path
received the daemon half only and kept the bypass reachable.

Since 2026-08-25 **images are refreshed by default**, and only images whose build
revision differs from the target commit are rebuilt — a release that touched no
image inputs costs one label read per image, not a build. `vornikctl doctor`'s
`image_freshness` check reports any image that has drifted from the running
daemon.

If you are updating an install that predates this change, the first update
rebuilds every image once, because no deployed image carries a revision label
yet. Expect it to take longer than usual; that is the catch-up pass, not a hang.

## What it assumes (the quickstart layout — all env-overridable)

| Thing | Default | Override |
|---|---|---|
| Source checkout | `~/vornik` | `VORNIK_DIR` |
| Binaries | `~/.local/bin/{vornik,vornikctl}` | `VORNIK_BIN_DIR` |
| Service | `vornik.service` (rootless `systemctl --user`) | `VORNIK_SERVICE` |
| Config | `~/.config/vornik/config.yaml` | `VORNIK_CONFIG` |
| Database | rootless podman container `vornik-postgres`, db/user `vornik` | `VORNIK_PG_CONTAINER` / `VORNIK_PG_DB` / `VORNIK_PG_USER` |
| UI/API port | the port in `vornik.env`, else `8080` | `VORNIK_HTTP_PORT` |
| Build image | `docker.io/library/golang:1.26.12` | `VORNIK_GO_IMAGE` |

Like the quickstart, it rebuilds `vornik` + `vornikctl` in an **ephemeral
golang container** — no host Go toolchain required.

## Upgrade

```bash
cd ~/vornik/deployments/podman

./vornik-update.sh              # newest fetched tag (asks to confirm)
./vornik-update.sh --check      # report current vs. available; change nothing
./vornik-update.sh --ref 2026.8.0     # pin a specific tag or commit
./vornik-update.sh --ref origin/main  # track the tip of main
./vornik-update.sh --yes        # skip the confirmation prompt (automation)
./vornik-update.sh --yes --ack-upgrade-requirements=<target>  # ...when the target has upgrade requirements
./vornik-update.sh --no-rebuild-images  # skip the image rebuild (see caveat below)
./vornik-update.sh --force      # rebuild+reinstall even if the checkout already matches
./vornik-update.sh --help
```

### Upgrade requirements are shown before anything changes

A release that needs action before upgrading says so in an **"Upgrade
requirements"** box in its release notes. Before the backup, the updater reads
the TARGET's notes and prints the box of every release newer than the installed
one (the installed release is the newest tag behind the installed binary's
commit). If there is at least one, it stops until you acknowledge them:

- interactively, by typing the target's name (`2026.11.2`, `origin/main`);
- with `--yes`, by also passing `--ack-upgrade-requirements=<target>`. `--yes`
  alone refuses, and an acknowledgement names one target only.

`--check` prints the boxes and changes nothing. A target older than the notes
file gets a warning and no gate. The first upgrade TO 2026.11.2 runs the older
updater, which has no gate: read that release's box yourself.

### What it does, step by step

1. **Preflight** — verifies podman/git/curl/systemctl, the checkout, config, the
   user unit, and that the `vornik-postgres` container is up. It warns when
   `skopeo` is missing: without it the published agent image cannot be
   resolved, so step 3b builds it locally when there is none and leaves an
   existing one as it is. Install `skopeo` to pull it instead. It also reports
   buildah working containers left by an earlier interrupted build, with the
   command that removes them.
2. **Backup** → `~/vornik-upgrade-backup-<UTC>/`: a full `pg_dump` (custom
   format), the current binaries (`*.prev`), `config.yaml`, and `STATE.txt`
   (the installed commit and version, the checkout's commit, and the DB
   migration version). Only your user can enter the folder. The folders of
   earlier updates are closed to other users too.
3. **Checkout + rebuild** — checks out the target ref and rebuilds CE binaries
   in the golang container, version-stamped via `-ldflags`.
3b. **Obtain drifted images** — for every image this host's deployment uses,
   `vornik-images -obtain` decides: pull it by digest where the release
   published one, build it locally where it did not, or leave it alone when the
   registry cannot be reached and an image is already present. A failed pull
   cleans up and falls back to a build. A pulled image is tagged with the name
   the deployment uses. If this step is interrupted, the build containers it
   created are removed on exit. This runs **before** the cutover and is
   **fatal** on failure, so a failure leaves the running install completely
   untouched rather than pairing a new daemon with an old image.
4. **Smoke check** — runs the new binary's `-version` before touching the
   service; a binary that can't start is caught before any swap.
4b. **Config-class preflight** — runs the NEW binary's
   `vornikctl doctor --offline` against the DEPLOYED config dir and refuses the
   cutover on an ERROR from `config_class_compat`.

   This step exists because the strict loader refuses an unknown step error
   class and the refusal is fatal to the WHOLE daemon, not scoped to the
   workflow. On 2026-09-17 a service started on a HEAD build whose class set
   had shed `container_non_zero_exit`, failed, and then flapped on
   `Restart=on-failure` until stopped. The tree was valid for the OLD binary,
   so nothing before cutover could have known — which is precisely why the
   check has to run from the NEW binary, here, and not at step 6.

   Step 6's `doctor` runs AFTER the swap. It diagnoses; it cannot prevent.

   Since 2027.1.1 this step also shows the warning of `workflow_swarm_compat`:
   the roles that are asked for subtasks and that the new version does not let
   create them, now or from a release it names. The update goes on. An update
   runs the updater of the version it leaves, so an update from 2027.1.0 or
   older does not show it: run `vornikctl doctor` after such an update.
4b2. **Database image check** (since 2027.1.0) — pulls the database image and
   reads the compose file, before anything stops. If the image cannot be moved,
   the update ends here and says what to set. `--no-db-image` skips it.
4c. **Wait for running work** (since 2027.1.0) — queued tasks stay queued,
   and the script waits up to 10 minutes for running steps and chat requests
   to finish. `--drain-minutes N` changes the limit; `0` does not wait. The
   update then goes on, also when work still runs: an interrupted step starts
   again after the restart and costs the task no attempt. The wait needs an
   admin API key, which it takes from `VORNIK_API_KEY` or from `shell-env.sh`
   next to `config.yaml`; without one it says so and goes on. Queued tasks run
   after the update.

   The version you update FROM decides part of this. 2026.12.7 and older
   cannot hold queued tasks, so the script waits for a moment with none
   running, and a step they interrupt can cost an attempt or leave its task
   `PAUSED`: resume such a task by hand.
4d. **Recreate the sidecars those images run in** — a rebuilt image changes
   nothing already running, so every long-running container created from a
   rebuilt image (the scraper, the broker sidecars) is recreated: a compose
   service with `up -d --no-deps --force-recreate` against its own compose
   file (the IB Gateway is never touched), a unit-run container by restarting
   its unit. A `--health-on-failure` setting is carried over. Also before the
   cutover and fatal on failure. A tool call in flight against that sidecar
   fails, so this comes after the wait of step 4c. The containers of running
   tasks are left alone. The trading stack's environment file
   is `VORNIK_TRADING_ENV` (default `~/.config/vornik/secrets/trading.env`).
5. **Cutover** — stops the service, installs the new binaries, deploys config
   assets the release added (`scripts/config-deploy.sh`: it adds missing files,
   such as new templates, and never changes a file you have), and starts it.
   The shipped unit is `Type=notify` (since #898), so the start returns only
   once the daemon sent `READY=1`: migrations applied and listeners serving.
   A start that fails, or that is still not ready after `TimeoutStartSec`
   (300 s), prints the rollback. Since 2027.1.0 the daemon asks for more time
   while it upgrades the database, and logs `database upgrade started`, `still
   running` and `finished`. While it says `still running`, wait: do not roll
   back, even when the script has printed how. A start that was cut off in
   between can be repeated: the upgrade goes on where it stopped. A unit
   installed by an older quickstart is `Type=simple`: the start returns at once
   and a hung boot is never timed out. The update warns about it and names the command that installs the
   shipped unit; the updater never rewrites the unit itself.

   **The database image** (since 2026.12.7): right after the service stops,
   `pg-image-step.sh` moves the bundled Postgres to the image
   `deps.compose.yaml` pins, when it runs another one. It keeps the old image
   (tagged `localhost/vornik-postgres-previous:<UTC>`, recorded in the
   backup's `STATE.txt`), recreates only the `postgres` container, rebuilds
   the text indexes whose sort order a newer glibc changes, refreshes each
   database's collation version, and updates the `vector` extension. On this
   project's reference host, 432 such indexes took about two minutes. Database
   settings missing from `deployments/podman/.env` are taken from the running
   container and kept in the backup's `postgres.env`, readable by you only. If it
   fails before the rebuild, it goes back to the old image and the old
   service starts again. If `pg-image-step.sh` fails during the rebuild, the
   old service starts again on the new image and some text indexes are not
   yet rebuilt; `vornikctl doctor` warns. Fix the cause and run the updater
   again soon: it continues where the step stopped. Offline, `pg-image-step.sh` leaves the
   database on its current image and prints that it skipped the step.
6. **Verify** — polls `/readyz`, prints the DB migration version bump, then
   runs the newly installed `vornikctl doctor` against the upgraded daemon and
   prints its report. The doctor is a warning only: a finding (or a doctor that
   cannot finish within 300 s) never turns a successful upgrade into a failed
   one; the script names the command to re-run. (Since 2026-10-17, #415: before
   that this step was documented and never ran.)
7. **Prune older database dumps** (since 2026-10-16, #394) — appends
   `upgrade_completed_at=<UTC>` to this run's `STATE.txt`, then runs the new
   `vornikctl retention upgrade-dumps --dir "$HOME" --apply`. See
   [Database dumps are pruned](#database-dumps-are-pruned) below. A failure
   here is a warning; the upgrade has already succeeded.
8. **Scheduled backups** (since 2026.12.7, #1203) — runs
   `install-timer.sh`, which installs and enables the daily
   `vornik-backup.timer` when neither `vornik-backup.service` nor
   `vornik-backup.timer` exists in `~/.config/systemd/user`. An existing unit
   is left alone, and a failure is a warning. What the backup does, and how to
   turn it off: the storage and retention guide, "Scheduled backups".
   The same script installs `vornik-deps.timer` (#1365), which keeps project
   dependencies installed and removes old copies, and leaves it off. How to turn it on, and what to
   know first: the zero-egress page, "Install by itself after every change".

You need no quiet moment for an update: see step 4c.

### `--no-recreate-sidecars`

Rebuild the images but leave the scraper and broker containers on the ones
they were created from. The script prints what it *would* have recreated so
the pin is visible, and `podman ps` will keep showing the old image until you
recreate them yourself (`deployments/podman/recreate-sidecars.sh --dry-run`
shows the exact commands). The daemon's connection to a recreated broker is
re-established only by a daemon restart, so recreate before restarting.

### `--no-db-image`

Leaves the bundled Postgres on its current image. `vornikctl doctor`'s
`postgres_collation` check warns if a database's recorded collation version
no longer matches the server's, the state that needs the rebuild.

Do not move the database to a new image by re-running the quickstart or
`podman compose up`: the quickstart refuses when an existing database runs
another image, because only the updater does the rebuild.

### `--no-rebuild-images`

The flag is honoured, but while images are stale `vornikctl doctor` reports a
WARNING on every run. That is deliberate: the warning **confirms the pin is
intentional**, it is not a fault to be silenced. There is no per-image
suppression, because a switch that hides drift would restore exactly the
silent-staleness this change removed.

### Why this is safe for the DB

Every Vornik migration to date is **additive** — `CREATE TABLE IF NOT EXISTS`,
`ADD COLUMN IF NOT EXISTS`. Upgrading does not drop or rewrite existing data.
The script still takes a full dump every run as a safety net.

> **Caveat:** the automation assumes migrations stay additive. If a future
> release ships a destructive migration, read its release notes before running
> unattended (`--yes`). The pre-upgrade dump lets you restore regardless.

## Recovering from an update that reported "Nothing to do"

**Since 2026.10.2** the updater compares the **installed** binary's commit with
the target, not only the checkout. When the checkout is already at the target
and the installed binary is not, the update proceeds without `--force` and says
why. It still needs `--force` when the installed binary's version cannot be
mapped to a commit (for example a binary built as `dev`).

**If you updated between 2026.9.0 and 2026.9.3, check this before anything
else.** Until 2026.9.3 the updater checked out the new release *while bash was
still reading the script file*, so on any upgrade where `vornik-update.sh`
changed size the run died right after the checkout with a nonsense error — and
nothing after it ran. No binaries were installed, no images rebuilt, no restart.

Because the checkout had already moved, re-running the script then reported:

```
==> Checkout already at target commit. Nothing to do.
```

and exited 0. That message means the *checkout* is current — it says nothing
about your installed binaries or images, which in this case were not touched.

To check whether you are in that state:

```bash
vornik --version                    # the installed binary
git -C ~/vornik describe --tags     # what the checkout claims
```

If they disagree, or if `vornikctl doctor` reports `image_freshness` drift:

```bash
cd ~/vornik/deployments/podman
./vornik-update.sh --force          # rebuild + reinstall from the current checkout
```

`--force` is required precisely because the checkout already matches the target.

## Rollback

The script prints exact rollback commands at the end of every run:

```bash
BK=~/vornik-upgrade-backup-<UTC>              # the dir the run printed
systemctl --user stop vornik.service
install -m0755 "$BK/vornik.prev"    ~/.local/bin/vornik
install -m0755 "$BK/vornikctl.prev" ~/.local/bin/vornikctl
git -C ~/vornik checkout <pre_upgrade_commit> # from $BK/STATE.txt
systemctl --user start vornik.service

# Full DB restore — only if a migration ever misbehaves (additive ones don't need it):
podman exec -i vornik-postgres pg_restore -U vornik -d vornik --clean < "$BK/vornik-vornik-<date>.dump"
```

`pre_upgrade_commit` is the commit of the binary that was **installed** when the
run started, read from its version. If that version cannot be mapped to a
commit, `STATE.txt` says `unknown` and the printed rollback has no
`git checkout` line: check out the commit `$BK/vornik.prev -version` reports.

**Backups written by 2026.10.1 or earlier can be wrong here.** They took
`pre_upgrade_commit` from the git checkout, so after an interrupted run and a
`--force` re-run they name the release you were upgrading **to**. For such a
backup, ignore `STATE.txt` and use `$BK/vornik.prev -version`.

### Database dumps are pruned

Each dump is a **full copy of the database**. Kept forever, every dump would
undo, inside itself, every data-subject erasure made after it. So since
2026-10-16 (#394) the dumps are pruned:

- at most the **newest 2** dumps are kept (`retention.upgrade_dump_keep`);
- a dump is removed **14 days after the upgrade that wrote it succeeded**
  (`retention.upgrade_dump_grace_days`) — so the full DB restore above is
  available for two weeks after an upgrade. After that, roll back with the
  binaries (they are kept) rather than a restore, which would throw away two
  weeks of data anyway;
- the dump of an upgrade that **did not succeed** (no `upgrade_completed_at` in
  its `STATE.txt`) is kept while it is the newest one: it is the way back. Once
  a later upgrade runs, it ages out 14 days after that run started.

Only the `.dump` file goes. The `*.prev` binaries, `config.yaml` and
`STATE.txt` stay, and `STATE.txt` records `dump_pruned_at=<UTC> reason=<keep|grace>`.
The script applies this at the end of every successful upgrade; the daemon's
retention sweeper applies the same rules between upgrades when
`retention.enabled` is on. `vornikctl doctor` reports dumps past the policy as
`upgrade_dumps`.

```bash
vornikctl retention upgrade-dumps            # preview what would go
vornikctl retention upgrade-dumps --apply    # prune now
```

**Backups from before this change** carry no completion stamp. They are pruned
by the same rules (each counts as superseded when the next newer backup
started) at the next upgrade or sweep. Preview first if you want to keep one:
move it out of the `vornik-upgrade-backup-*` layout and it is left alone. To
take database copies you keep for longer, use `vornikctl backup` and your own
retention.


## Optional: a daily "update available" check

`vornik-check-update.sh` is a silent, unattended check for a newer tag. It never
changes anything — it just writes `~/.cache/vornik/update-available` and logs a
journal NOTICE when an upgrade is waiting. Wire it to a systemd user timer:

```ini
# ~/.config/systemd/user/vornik-update-check.service
[Unit]
Description=Check for a newer Vornik release
[Service]
Type=oneshot
ExecStart=%h/vornik/deployments/podman/vornik-check-update.sh
```

```ini
# ~/.config/systemd/user/vornik-update-check.timer
[Unit]
Description=Daily Vornik update check
[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
Persistent=true
[Install]
WantedBy=timers.target
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now vornik-update-check.timer
loginctl enable-linger "$(id -un)"     # so it runs while logged out
```

Surface the notice on shell login (optional — add to your `~/.bashrc` yourself):

```bash
[ -f "$HOME/.cache/vornik/update-available" ] && \
  printf '\033[1;33m%s\033[0m\n' "$(cat "$HOME/.cache/vornik/update-available")"
```

Disable the check: `systemctl --user disable --now vornik-update-check.timer`.
