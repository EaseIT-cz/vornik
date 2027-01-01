#!/usr/bin/env bash
# deploy-idle-gate.sh — wait until the daemon is idle enough to restart.
#
# Idle means, in the same round: no RUNNING or LEASED task in any project the
# daemon lists, AND no in-flight chat-proxy request (`vornikctl daemon
# inflight` exits 0). GitHub #97: the 2026.10.5 deploy cut an external chat
# request because the gate it replaces looked at tasks only.
# see LLD § https://docs.vornik.io §8
#
# --drain (GitHub #290): at 0 tasks (since 2026-12-06 even with chat requests
# in flight) set the daemon's drain bit FIRST (`vornikctl daemon drain`, a
# lease of --drain-ttl seconds), then read tasks and in-flight again AFTER
# it, waiting under drain until in-flight is 0. One drained wait lasts at
# most --drain-rounds; after it the gate undrains and drains again only at
# an idle moment. A
# request that starts after the bit gets 503, so none can start uncounted
# before the restart. A task appearing under drain undrains and waits
# undrained. Every non-zero exit while drained undrains first. On exit 0 the
# drain is LEFT SET: restart at once (SIGTERM makes it permanent); if the
# deploy aborts instead, run `vornikctl daemon undrain` (or let it expire).
# see LLD § https://docs.vornik.io §9, §14
#
# With --drain the gate also holds queued tasks from its first round
# (`vornikctl daemon drain --tasks`, GitHub #1340): running tasks finish, no
# new one starts, so a daemon whose queue is never empty reaches 0. The hold
# lasts at most --task-rounds; if tasks still run then, the gate releases it
# and waits as before. Every non-zero exit releases it; exit 0 leaves it set
# (`vornikctl daemon undrain --tasks` if the deploy aborts instead). A daemon
# too old to hold tasks is waited for as before.
# see LLD § https://docs.vornik.io §15
#
# --config FILE (GitHub #581 D3): on a managed image, read the operations
# URL and the instance_admin key from the instance's own config file, through
# `vornikctl daemon operations-credentials`, into this gate's environment;
# never onto an argv. The current key is tried first; between a rotation and
# its restart the running daemon accepts only the previous one, so that is
# tried next. Neither accepted: exit 1, `gate-auth`.
# see LLD § https://docs.vornik.io, amendment 2026-10-29 (#581) D3
#
# Usage: deploy-idle-gate.sh [--rounds N] [--interval SECONDS]
#                            [--drain [--drain-ttl SECONDS] [--drain-rounds N] [--task-rounds N]] [--config FILE]
#   defaults: 80 rounds, 30 s apart (a 40-minute ceiling); drain TTL 300 s;
#   (1 to 3600); one drained wait at most 12 rounds; queued tasks held for at
#   most 40 rounds (20 minutes).
# Reads vornikctl from PATH; without --config the caller exports
# VORNIK_API_URL and an admin VORNIK_API_KEY. A failed read is never taken
# for idle.
#
# Exit codes: 0 idle (drained, with --drain); 1 a read or drain call failed
# (aborted); 3 never idle within the rounds; 64 bad usage; 129/130/143 a
# signal.
#
# Deploy order: swap binaries → this gate --drain → systemctl restart, with
# nothing in between the last two (the undrained pre-gate was dropped
# 2026-12-06: under steady chat traffic it never passed; LLD §14.6).
set -u

rounds=80
interval=30
drain=0
drain_ttl=300
# drain_rounds bounds one drained wait: 12 rounds at the default 30 s
# interval is 6 minutes, longer than the 5-minute provider timeout a chat
# request runs under (a shorter --interval shortens it; running out only
# undrains, it never cuts a request). 2026-12-06.
drain_rounds=12
# task_rounds bounds how long queued tasks are held: 40 rounds at the default
# interval is 20 minutes, half the ceiling (LLD §15.4).
task_rounds=40
config=
usage() {
  echo "deploy-idle-gate: $1" >&2
  echo "usage: deploy-idle-gate.sh [--rounds N] [--interval SECONDS] [--drain [--drain-ttl SECONDS] [--drain-rounds N] [--task-rounds N]] [--config FILE]" >&2
  exit 64
}
while [ $# -gt 0 ]; do
  case "$1" in
    --rounds|--interval|--drain-ttl|--drain-rounds|--task-rounds|--config)
      [ $# -ge 2 ] || usage "$1 needs a value"
      case "$1" in
        --rounds) rounds=$2 ;;
        --interval) interval=$2 ;;
        --config) config=$2; [ -n "$config" ] || usage "--config needs a file" ;;
        --drain-rounds) drain_rounds=$2 ;;
        --task-rounds) task_rounds=$2 ;;
        *) drain_ttl=$2 ;;
      esac
      shift 2 ;;
    --drain) drain=1; shift ;;
    -h|--help) sed -n '2,/^set -u/{/^set -u/!p;}' "$0"; exit 0 ;;
    *) usage "unknown argument: $1" ;;
  esac
done
for v in "$rounds" "$interval" "$drain_ttl" "$drain_rounds" "$task_rounds"; do
  case "$v" in
    ''|*[!0-9]*) usage "--rounds, --interval, --drain-ttl, --drain-rounds and --task-rounds take whole numbers" ;;
  esac
done
if [ "$drain_ttl" -lt 1 ] || [ "$drain_ttl" -gt 3600 ]; then
  usage "--drain-ttl must be from 1 to 3600 seconds"
fi
if [ "$drain" = 1 ] && [ "$interval" -ge "$drain_ttl" ]; then
  usage "--interval must be shorter than --drain-ttl, or the drain runs out between two rounds"
fi
if [ "$drain_rounds" -lt 1 ]; then
  usage "--drain-rounds must be at least 1"
fi
if [ "$task_rounds" -lt 1 ]; then
  usage "--task-rounds must be at least 1"
fi

# accepted returns 0 when the daemon answers the in-flight read with the key in
# VORNIK_API_KEY (idle or busy alike), and non-zero for a refusal or failure.
accepted() {
  local rc=0
  vornikctl daemon inflight >/dev/null 2>&1 || rc=$?
  [ "$rc" = 0 ] || [ "$rc" = 2 ]
}

# use_config_credentials exports VORNIK_API_URL and the first accepted of the
# current and previous keys from --config, or aborts (exit 1). The keys pass
# through this shell's variables and stdin only.
use_config_credentials() {
  local creds key previous
  if ! creds=$(vornikctl daemon operations-credentials --config "$config" 2>&1); then
    echo "deploy-idle-gate: could not read the operations credentials from $config: $creds; aborting" >&2
    exit 1
  fi
  VORNIK_API_URL=$(printf '%s\n' "$creds" | sed -n 's/^url=//p')
  key=$(printf '%s\n' "$creds" | sed -n 's/^key=//p')
  previous=$(printf '%s\n' "$creds" | sed -n 's/^previous=//p')
  export VORNIK_API_URL
  export VORNIK_API_KEY="$key"
  accepted && return 0
  if [ -n "$previous" ]; then
    VORNIK_API_KEY="$previous"
    if accepted; then
      echo "deploy-idle-gate: using the previous instance_admin key (a rotation awaits its restart)"
      return 0
    fi
  fi
  echo "deploy-idle-gate: gate-auth: neither the current nor the previous instance_admin key from $config is accepted; aborting" >&2
  exit 1
}
if [ -n "$config" ]; then
  use_config_credentials
fi

# count_tasks prints the number of RUNNING+LEASED tasks over every project,
# or returns 1 when any vornikctl call fails.
count_tasks() {
  local projects p st out n=0
  projects=$(vornikctl project list 2>/dev/null) || return 1
  projects=$(printf '%s\n' "$projects" | awk 'NR>1 && NF {print $1}')
  [ -n "$projects" ] || return 1
  for p in $projects; do
    for st in RUNNING LEASED; do
      out=$(vornikctl task list --project "$p" --status "$st" 2>/dev/null) || return 1
      n=$((n + $(printf '%s\n' "$out" | grep -c '^task_')))
    done
  done
  printf '%s\n' "$n"
}

# inflight prints the in-flight count line and returns 0 idle, 2 busy, and
# anything else for a failed read.
inflight() {
  vornikctl daemon inflight 2>&1
}

# drained is 1 while this gate holds a drain it set.
drained=0
undrain() {
  [ "$drained" = 1 ] || return 0
  drained=0
  if vornikctl daemon undrain >/dev/null 2>&1; then
    echo "deploy-idle-gate: undrained"
  else
    # A daemon already shutting down refuses the undrain (409); its drain
    # clears only when the process restarts (review f072 #1).
    echo "deploy-idle-gate: undrain failed; the drain expires by itself within ${drain_ttl}s (if the daemon is already shutting down, it clears at restart)" >&2
  fi
}
# tasks_held is 1 while this gate holds queued tasks; may_hold is 0 once it
# must not hold them (again).
tasks_held=0
may_hold=$drain
release_tasks() {
  [ "$tasks_held" = 1 ] || return 0
  tasks_held=0
  if vornikctl daemon undrain --tasks >/dev/null 2>&1; then
    echo "deploy-idle-gate: queued tasks released"
  else
    echo "deploy-idle-gate: releasing the queued tasks failed; the hold expires by itself within ${drain_ttl}s" >&2
  fi
}
# hold_tasks sets or renews the hold; a failure counts as possibly applied.
hold_tasks() {
  local out rc=0
  [ "$tasks_held" = 1 ] || echo "deploy-idle-gate: holding queued tasks for at most $task_rounds round(s); running ones finish"
  tasks_held=1
  out=$(vornikctl daemon drain --tasks --ttl "${drain_ttl}s" 2>&1) || rc=$?
  case "$rc" in
    0) ;;
    2) tasks_held=0
       may_hold=0
       echo "deploy-idle-gate: this daemon cannot hold queued tasks (older version); waiting for a moment with none running" ;;
    *) echo "deploy-idle-gate: vornikctl daemon drain --tasks failed: $out; aborting" >&2
       finish 1 ;;
  esac
}
# finish undrains and releases what this gate holds, and exits with the given
# code.
finish() {
  undrain
  release_tasks
  exit "$1"
}
trap 'finish 129' HUP
trap 'finish 130' INT
trap 'finish 143' TERM

# set_drain sets or renews the drain; a failure counts as possibly applied.
set_drain() {
  local out
  drained=1
  if ! out=$(vornikctl daemon drain --ttl "${drain_ttl}s" 2>&1); then
    echo "deploy-idle-gate: vornikctl daemon drain failed: $out; aborting" >&2
    finish 1
  fi
}

# read_round sets tasks, rc and busy_requests, or aborts (exit 1).
read_round() {
  if ! tasks=$(count_tasks); then
    echo "deploy-idle-gate: task list failed (auth? daemon down?); aborting" >&2
    finish 1
  fi
  line=$(inflight)
  rc=$?
  case "$rc" in
    0) busy_requests=0 ;;
    2) busy_requests=$(printf '%s\n' "$line" | sed -n 's/^in-flight chat-proxy requests: \([0-9][0-9]*\).*/\1/p') ;;
    *) echo "deploy-idle-gate: vornikctl daemon inflight failed (exit $rc): $line; aborting" >&2
       finish 1 ;;
  esac
  [ -n "$busy_requests" ] || busy_requests="?"
}

# drain_busy: with --drain, phase A drains at 0 tasks even with chat
# requests in flight (under steady traffic an idle instant may never come;
# the bit refuses new requests and those in flight finish). After one
# drained wait runs out, it drains only at an idle instant, as before
# (2026-12-06, LLD deploy-idle-gate §14).
drain_busy=1
drained_round=0
# may_drain: phase A may set the bit this round: at an idle instant, or
# with --drain at 0 tasks while the busy fallback is not spent.
may_drain() {
  [ "$rc" = 0 ] || { [ "$drain" = 1 ] && [ "$drain_busy" = 1 ]; }
}
i=1
held_rounds=0
while [ "$i" -le "$rounds" ]; do
  if [ "$may_hold" = 1 ]; then
    hold_tasks # before the first count, then renewed every round
  fi
  if [ "$drained" = 1 ]; then
    set_drain # renew: the lease must outlive the wait
  fi
  read_round
  if [ "$drained" = 0 ] && [ "$tasks" = 0 ] && may_drain; then
    if [ "$drain" = 0 ]; then
      echo "deploy-idle-gate: idle (0 tasks, 0 in-flight requests)"
      exit 0
    fi
    # Set the bit, then read again AFTER it, this round.
    set_drain
    drained_round=0
    read_round
  fi
  if [ "$drained" = 1 ]; then
    if [ "$tasks" = 0 ] && [ "$rc" = 0 ]; then
      held_too=""
      [ "$tasks_held" = 1 ] && held_too=", queued tasks still held"
      echo "deploy-idle-gate: idle under drain (0 tasks, 0 in-flight requests; drain left set$held_too; it expires in ${drain_ttl}s unless the daemon restarts first)"
      exit 0
    fi
    if [ "$tasks" != 0 ]; then
      echo "deploy-idle-gate: $tasks task(s) under drain; undraining to wait without refusing requests"
      undrain
    else
      drained_round=$((drained_round + 1))
      if [ "$drained_round" -ge "$drain_rounds" ]; then
        echo "deploy-idle-gate: $busy_requests request(s) still in flight after $drained_round drained round(s); undraining, and draining again only at an idle moment"
        undrain
        drain_busy=0
      fi
    fi
  fi
  if [ "$tasks_held" = 1 ]; then
    held_rounds=$((held_rounds + 1))
    if [ "$held_rounds" -ge "$task_rounds" ]; then
      echo "deploy-idle-gate: still $tasks task(s) and $busy_requests request(s) after holding queued tasks for $held_rounds round(s); releasing them and waiting without the hold"
      release_tasks
      may_hold=0
    fi
  fi
  echo "deploy-idle-gate: busy: $tasks task(s), $busy_requests in-flight request(s); waiting (round $i/$rounds)"
  if [ "$i" -lt "$rounds" ]; then
    # In the background so a signal's trap runs at once, not after the sleep.
    sleep "$interval" &
    wait $!
  fi
  i=$((i + 1))
done
echo "deploy-idle-gate: never idle after $rounds round(s); aborting" >&2
finish 3
