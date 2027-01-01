#!/usr/bin/env bash
#
# Vornik Community Edition — one-command quickstart.
#
# Verified install (recommended) — pin a release and check the script against
# its published checksum before running it. This catches tampering in transit
# or a compromised get.vornik.io redirect; it is NOT a signature (someone who
# controls the tag could rewrite both files together), so also skim the script:
#   REF=<release>  # a tag from github.com/EaseIT-cz/vornik/releases that ships quickstart.sh.sha256
#   base="https://raw.githubusercontent.com/EaseIT-cz/vornik/$REF/deployments/podman"
#   curl -fsSLO "$base/quickstart.sh" && curl -fsSLO "$base/quickstart.sh.sha256"
#   sha256sum -c quickstart.sh.sha256 && VORNIK_REF="$REF" bash quickstart.sh
#
# Convenience one-liner (trusts TLS + GitHub; no checksum step). It pins to the
# release tag baked in below, NOT to a moving branch:
#   curl -fsSL https://get.vornik.io | bash
#
# Topology: the Vornik daemon runs ON THE HOST as a rootless
# `systemctl --user` service; only PostgreSQL+pgvector (and, in Enterprise,
# the scraper) run in containers. The daemon spawns each task's agent as a
# sibling container via your rootless podman, so the daemon, its exec
# scratch, the agent workspaces, and the agent containers all share one
# filesystem view. (The previous daemon-in-a-container design broke here:
# the host podman could not statfs bind-mount sources that existed only
# inside the daemon container.) See
# https://docs.vornik.io
#
# What it does, in order:
#   1. Installs podman + a compose provider + git (if missing).
#   2. Fetches this repo (build context + config seed).
#   3. Builds the `vornik` + `vornikctl` binaries in an ephemeral golang
#      container (no host Go toolchain) and installs them to ~/.local/bin.
#   4. Builds the agent image into your rootless podman storage.
#   5. Seeds ~/.config/vornik (config.yaml + vornik.env + configs/) and
#      ~/.local/share/vornik (data) on first run.
#   6. Brings up PostgreSQL (+ scraper on Enterprise) via podman compose.
#   7. Installs + starts the `vornik` user service (schema migrates on boot).
#   8. Waits for readiness and prints how to connect.
#
# Re-running is safe (idempotent; existing config is never clobbered).
# Tunables via environment:
#   VORNIK_REPO_URL   git URL to clone            (default: https://github.com/EaseIT-cz/vornik)
#   VORNIK_REF        branch/tag to check out      (default: pinned release tag; 'main' for bleeding-edge)
#   VORNIK_DIR        where to place the checkout  (default: $HOME/vornik)
#   VORNIK_SKIP_FETCH 1 = use VORNIK_DIR as-is, no clone/pull (offline/dev)
#   VORNIK_HTTP_PORT  host port for the UI/API     (default: 8080)
#   POSTGRES_PORT     host port for PostgreSQL      (default: 5432)
#   VORNIK_PUBLIC_HOSTNAME DNS name for an optional HTTPS front door: a host
#                     Caddy (preinstalled) terminates TLS; Vornik's own login
#                     stays the sign-in (GitHub #839)
#
if [ "${VORNIK_QUICKSTART_SOURCED:-}" = 1 ]; then
  set -eu
else
  set -euo pipefail
fi

REPO_URL="${VORNIK_REPO_URL:-https://github.com/EaseIT-cz/vornik}"
# DEFAULT_VORNIK_REF is stamped to the release tag at release/export time
# (`make quickstart-stamp-ref REF=<tag>`), so the PUBLISHED installer pins a
# concrete release rather than a moving branch. Keep it a real, recent tag in
# the repo. Override at runtime with VORNIK_REF (e.g. VORNIK_REF=main).
DEFAULT_VORNIK_REF="2027.1.1"
REF="${VORNIK_REF:-$DEFAULT_VORNIK_REF}"
DIR="${VORNIK_DIR:-$HOME/vornik}"
HTTP_PORT="${VORNIK_HTTP_PORT:-8080}"
PG_PORT="${POSTGRES_PORT:-5432}"
GO_IMAGE="${VORNIK_GO_IMAGE:-docker.io/library/golang:1.26.12}"

c_blue=$'\033[1;36m'; c_yellow=$'\033[1;33m'; c_red=$'\033[1;31m'; c_green=$'\033[1;32m'; c_off=$'\033[0m'
log()  { printf '%s==>%s %s\n' "$c_blue"   "$c_off" "$*"; }
ok()   { printf '%s ok%s %s\n' "$c_green"  "$c_off" "$*"; }
warn() { printf '%s !!%s %s\n' "$c_yellow" "$c_off" "$*" >&2; }
die()  { printf '%s xx%s %s\n' "$c_red"    "$c_off" "$*" >&2; exit 1; }

# --- install-failure reporting (2026-07-25) ---------------------------------
# On ANY non-zero exit, print a prefilled EaseIT-cz/vornik issue URL the user can
# open + submit with their own GitHub account. The installer is the only actor
# pre-install, so it carries its own (deliberately aggressive) secret scrubber.
# It posts ONLY low-risk structured context (version/platform/exit + the scrubbed
# failing command) — NOT an arbitrary log tail — and asks the user to add detail
# after reviewing it. sourceable by quickstart_test.sh (VORNIK_QUICKSTART_SOURCED=1).

# vornik_scrub — strip likely secrets AND identifiers from stdin before they
# enter a PUBLIC issue. Mirrors the Go scrubber (internal/report) so the
# installer path is no weaker than daemon-up reporting (review-20260725-7530 #3):
# secrets first, then email / IPv4 / home-&-tilde paths (whole path, tail and
# all — a surviving tail leaks project names), base64 last (after paths collapse).
vornik_scrub() {
  sed -E \
    -e 's/(Bearer|token|secret|password|passwd|api[_-]?key|access[_-]?key)([=: ]+)[^[:space:]"'"'"']+/\1\2<redacted>/Ig' \
    -e 's/eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}/<redacted-jwt>/g' \
    -e 's/sk-(vornik|swarmd)-[A-Za-z0-9_.-]{12,}/<redacted-key>/g' \
    -e 's/vo_(at|rt|tk)_[A-Za-z0-9_-]{12,}/<redacted-key>/g' \
    -e 's/\bsk-[A-Za-z0-9_-]{12,}/<redacted-key>/g' \
    -e 's/\bAKIA[0-9A-Z]{12,}/<redacted-key>/g' \
    -e 's/([?&](token|key|api_key|secret|password|access_key)=)[^&[:space:]]+/\1<redacted>/Ig' \
    -e 's/-----BEGIN[^-]+-----[^-]*-----END[^-]+-----/<redacted-pem>/g' \
    -e 's#[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}#<email>#g' \
    -e 's#\b([0-9]{1,3}\.){3}[0-9]{1,3}\b#<ip>#g' \
    -e 's#(/var)?/home/[^[:space:]/]+(/[^[:space:],;)]*)?#<path>#g' \
    -e 's#/Users/[^[:space:]/]+(/[^[:space:],;)]*)?#<path>#g' \
    -e 's#/root(/[^[:space:],;)]*)?#<path>#g' \
    -e 's#~/[^[:space:],;)]*#<path>#g' \
    -e 's#\b[A-Za-z0-9+/]{32,}={0,2}\b#<redacted-b64>#g'
}

# vornik_urlencode — percent-encoder (no jq/python dependency; awk is POSIX
# base). Everything above the source guard must parse under /bin/sh, because
# quickstart_test.sh sources this file with dash in CI — so no C-style for,
# no `+=`, no `printf -v`. The input arrives via the environment, not `awk -v`,
# which would expand backslash escapes in a failing command line; LC_ALL=C
# makes length/substr byte-wise so multibyte UTF-8 is encoded per byte, as
# RFC 3986 requires.
vornik_urlencode() {
  VORNIK_URLENCODE_IN="$1" LC_ALL=C awk '
    BEGIN {
      for (i = 0; i < 256; i++) ord[sprintf("%c", i)] = i
      s = ENVIRON["VORNIK_URLENCODE_IN"]
      n = length(s)
      for (i = 1; i <= n; i++) {
        c = substr(s, i, 1)
        if (c ~ /^[A-Za-z0-9._~-]$/) printf "%s", c
        else printf "%%%02X", ord[c]
      }
    }'
}

# vornik_replace_all <haystack> <needle> <replacement> — literal (non-regex)
# replace-all. sed would treat the needle as a BRE, and hostnames carry dots.
vornik_replace_all() {
  vra_rest="$1" vra_needle="$2" vra_repl="$3" vra_out=''
  if [ -z "$vra_needle" ]; then printf '%s' "$vra_rest"; return 0; fi
  while :; do
    case "$vra_rest" in
      *"$vra_needle"*)
        vra_pre="${vra_rest%%"$vra_needle"*}"
        vra_out="$vra_out$vra_pre$vra_repl"
        vra_rest="${vra_rest#"$vra_pre$vra_needle"}"
        ;;
      *) printf '%s' "$vra_out$vra_rest"; return 0 ;;
    esac
  done
}

# report_install_failure <exit-code> — no-op on success; else print the URL.
report_install_failure() {
  local ec="${1:-0}" os arch cmd hn title body url
  case "$ec" in ''|0) return 0 ;; esac
  os="$(uname -s 2>/dev/null || echo unknown)"
  arch="$(uname -m 2>/dev/null || echo unknown)"
  cmd="$(printf '%s' "${BASH_COMMAND:-<unknown>}" | vornik_scrub)"
  # This machine's hostname is only known at runtime, so strip it here (after
  # the stdin scrubber): a literal replace, hostnames carry no glob chars.
  hn="$(uname -n 2>/dev/null || hostname 2>/dev/null || true)"
  if [ -n "$hn" ]; then cmd="$(vornik_replace_all "$cmd" "$hn" '<host>')"; fi
  # This installer only ever clones EaseIT-cz/vornik, so an install failure is a
  # Community Edition failure by construction — nothing here can be EE. Marking it
  # (body AND title, matching `vornikctl report`) is what lets triage tell which
  # build a reporter was running (operator report 2026-08-03: a CE customer's
  # report named neither edition nor build).
  title="[CE] Install failure: exit ${ec}"
  body="vornik quickstart install failed.

- version (REF): ${REF:-unknown}
- edition: community (CE)
- platform: ${os}/${arch}
- exit code: ${ec}
- failing command: ${cmd}

<Add what you were doing and any error output here. This issue is PUBLIC — review your text for secrets, tokens, hostnames, and file paths before submitting.>"
  url="https://github.com/EaseIT-cz/vornik/issues/new?labels=$(vornik_urlencode 'bug,install')&title=$(vornik_urlencode "$title")&body=$(vornik_urlencode "$body")"
  printf '\n%s xx%s installation failed (exit %s).\n' "${c_red:-}" "${c_off:-}" "$ec" >&2
  printf 'Report it — this opens a prefilled, anonymized GitHub issue you review + submit:\n  %s\n\n' "$url" >&2
}

# Fire the hook on any non-zero exit — but NOT when merely sourced by the test.
if [ "${VORNIK_QUICKSTART_SOURCED:-}" != 1 ]; then
  trap 'report_install_failure "$?"' EXIT
fi

# --- detection / selection helpers (sourced by quickstart_test.sh) -------
# Kept here, above the install body, so a test harness can source just
# these functions with VORNIK_QUICKSTART_SOURCED=1 without triggering the
# podman/git/build steps below.

have_compose() { podman compose version >/dev/null 2>&1 || command -v podman-compose >/dev/null 2>&1; }
is_immutable() { [ -f /run/ostree-booted ] || command -v rpm-ostree >/dev/null 2>&1; }

# sys_install_cmd <pkg...> — print the system package command. brew first
# (immutable-friendly, no root), then the classic distro managers.
sys_install_cmd() {
  if   command -v brew    >/dev/null 2>&1; then echo "brew install $*"
  elif command -v dnf     >/dev/null 2>&1; then echo "sudo dnf install -y $*"
  elif command -v apt-get >/dev/null 2>&1; then echo "sudo apt-get update && sudo apt-get install -y $*"
  elif command -v zypper  >/dev/null 2>&1; then echo "sudo zypper install -y $*"
  elif command -v pacman  >/dev/null 2>&1; then echo "sudo pacman -Sy --noconfirm $*"
  else return 1
  fi
}

# install_sys <pkg...> — run it. Returns non-zero WITHOUT dying so the caller
# can fall back or print guidance.
install_sys() {
  _cmd="$(sys_install_cmd "$@")" || return 1
  eval "$_cmd"
}

# require_sudo_can_ask <pkg...> — a coding agent's shell usually has no
# terminal, so a sudo that needs a password fails there. Stop before that with
# the whole command, so the user is asked once (#944). brew needs no sudo.
require_sudo_can_ask() {
  _cmd="$(sys_install_cmd "$@")" || return 0
  case "$_cmd" in sudo*) ;; *) return 0 ;; esac
  [ "$(id -u)" != 0 ] || return 0
  sudo -n true >/dev/null 2>&1 && return 0
  (: <"${QUICKSTART_TTY:-/dev/tty}") 2>/dev/null && return 0
  die "sudo needs a password, and this shell has no terminal to ask for it.
  Run this in a terminal, then run the installer again:
      $_cmd"
}

# Compose provider: podman's `compose` subcommand just shells out to whatever
# provider is on PATH. Prefer pip --user (no root, no reboot — works on
# immutable hosts), then pipx, then a system package.
ensure_compose() {
  have_compose && return 0
  log "Setting up a podman compose provider..."
  if command -v pipx >/dev/null 2>&1 && pipx install podman-compose >/dev/null 2>&1; then
    have_compose && return 0
  fi
  if command -v python3 >/dev/null 2>&1; then
    python3 -m pip --version >/dev/null 2>&1 || python3 -m ensurepip --user >/dev/null 2>&1 || true
    if python3 -m pip install --user podman-compose >/dev/null 2>&1; then
      export PATH="$HOME/.local/bin:$PATH"
      have_compose && return 0
    fi
  fi
  install_sys podman-compose >/dev/null 2>&1 || true
  have_compose
}

# configure_anonymous_telemetry <config-path> <interactive:0|1>
# Applies the first-install choice. Enabled is the implicit default, so only
# opt-out writes YAML. Environment values make automation deterministic.
configure_anonymous_telemetry() {
  local config_path="$1" interactive="${2:-0}" choice="${VORNIK_TELEMETRY:-}" normalized
  normalized="$(printf '%s' "$choice" | tr '[:upper:]' '[:lower:]')"
  case "$normalized" in
    0|false|no|off)
      printf '\n# Anonymous lifecycle telemetry opt-out (default is enabled).\ntelemetry:\n  enabled: false\n' >>"$config_path"
      ok "Anonymous telemetry disabled in $config_path"
      return 0
      ;;
    1|true|yes|on)
      return 0
      ;;
    "")
      ;;
    *)
      warn "Invalid VORNIK_TELEMETRY value; telemetry is disabled."
      printf '\n# Anonymous lifecycle telemetry opt-out (invalid environment value; fail closed).\ntelemetry:\n  enabled: false\n' >>"$config_path"
      return 0
      ;;
  esac

  if [ "$interactive" != 1 ]; then
    printf '%s\n' "Anonymous telemetry is enabled. Set VORNIK_TELEMETRY=off now, or telemetry.enabled: false later, to disable it."
    return 0
  fi

  while :; do
    cat >/dev/tty <<'EOF'

Anonymous usage telemetry
Vornik reports successful installs and project creations. No IDs, names,
paths, prompts, config, keys, or model/provider details are sent.
Your IP is visible while telemetry.vornik.io handles the request, but is not
included in the payload and must not be retained by the service.

Send anonymous telemetry? [Y/n/s=show sample]
EOF
    IFS= read -r choice </dev/tty || choice=""
    case "$(printf '%s' "$choice" | tr '[:upper:]' '[:lower:]')" in
      ""|y|yes) return 0 ;;
      n|no)
        printf '\n# Anonymous lifecycle telemetry opt-out (default is enabled).\ntelemetry:\n  enabled: false\n' >>"$config_path"
        ok "Anonymous telemetry disabled in $config_path"
        return 0
        ;;
      s|sample)
        cat >/dev/tty <<'EOF'
Example URL:
https://telemetry.vornik.io/v1/collect.json?e=install_succeeded&sv=1&v=2026.7.4&os=linux&arch=amd64&source=quickstart
Example body:
{"schema_version":1,"event":"install_succeeded","vornik_version":"2026.7.4","platform":{"os":"linux","arch":"amd64"},"source":"quickstart"}
After install, run: vornikctl telemetry sample
EOF
        ;;
      *) warn "Please answer y, n, or s." ;;
    esac
  done
}

# make_data_dir <path>: create Vornik's data folder, closed to the machine's
# other accounts, as the Enterprise package does: task results lie in it, and the
# files below it are 0644 (GitHub #1563). An existing folder keeps its mode.
make_data_dir() {
  [ -d "$1" ] && return 0
  mkdir -p "$1" && chmod 0750 "$1"
}

# require_safe_checkout_dir <path> — quickstart may delete and re-clone the
# repo checkout, so refuse dangerous targets after resolving path traversal.
require_safe_checkout_dir() {
  dir="$1"

  [ -n "$dir" ] || die "Refusing empty VORNIK_DIR. Set VORNIK_DIR to a dedicated checkout directory."

  case "$dir" in
    "~"|"~/"*|"."|".."|*/.|*/..|*/./*|*/../*)
      die "Refusing unsafe VORNIK_DIR value: '$dir'. Set VORNIK_DIR to a dedicated checkout directory."
      ;;
  esac

  case "$dir" in
    /*) abs="$dir" ;;
    *) abs="$(pwd -P)/$dir" ;;
  esac
  while [ "$abs" != "/" ] && [ "${abs%/}" != "$abs" ]; do
    abs="${abs%/}"
  done

  parent="${abs%/*}"
  base="${abs##*/}"
  [ -n "$parent" ] || parent="/"
  [ -n "$base" ] || die "Refusing unsafe VORNIK_DIR value: '$dir'. Set VORNIK_DIR to a dedicated checkout directory."
  [ -d "$parent" ] || die "Parent directory for VORNIK_DIR does not exist: '$parent'"

  parent_real="$(cd "$parent" && pwd -P)"
  if [ "$parent_real" = "/" ]; then
    target_real="/$base"
  else
    target_real="$parent_real/$base"
  fi
  home_real="$(cd "$HOME" && pwd -P)"

  case "$target_real" in
    "/"|"$home_real"|/*)
      if [ "$target_real" = "/" ] || [ "${target_real%/*}" = "" ]; then
        die "Refusing unsafe VORNIK_DIR value: '$dir'. Set VORNIK_DIR to a dedicated checkout directory."
      fi
      ;;
  esac

  case "$home_real/" in
    "$target_real/"*)
      die "Refusing unsafe VORNIK_DIR value: '$dir'. Set VORNIK_DIR to a dedicated checkout directory."
      ;;
  esac
}

# print_success_footer — post-install guidance (F5): a failing first task
# should point users at diagnostics + reporting, not leave them stranded.
print_success_footer() {
  printf '\nIf a task fails, run:\n'
  printf '  vornikctl doctor   # checks agent-LLM topology, image uid, upstream key, +more\n'
  printf '  vornikctl report   # opens an anonymized issue you review + submit\n'
}

# ensure_linger — verify `loginctl enable-linger` actually took (F6). The
# unprivileged call can be silently denied on some hosts; when that happens
# linger stays off and the daemon (a `systemctl --user` unit) dies the moment
# no login session remains. Escalate to sudo before giving up.
ensure_linger() {
  local u; u="$(id -un)"
  if [ "$(loginctl show-user "$u" --property=Linger 2>/dev/null)" = "Linger=yes" ]; then
    return 0
  fi
  loginctl enable-linger "$u" >/dev/null 2>&1 || true
  if [ "$(loginctl show-user "$u" --property=Linger 2>/dev/null)" != "Linger=yes" ]; then
    # Unprivileged enable was denied on this host; escalate.
    sudo loginctl enable-linger "$u" >/dev/null 2>&1 || true
  fi
  if [ "$(loginctl show-user "$u" --property=Linger 2>/dev/null)" != "Linger=yes" ]; then
    warn "could not enable login lingering — the daemon and Postgres will stop when you log out. Run: sudo loginctl enable-linger $u"
  fi
}

# enable_podman_restart — Postgres autostarts after a reboot (F7). Rootless
# `restart: always` (deps.compose.yaml) recovers crashes but NOT host
# reboots; the user's podman-restart.service (with linger from
# ensure_linger) restarts restart-policy containers at boot. Guard on the
# unit existing so hosts without it warn instead of hard-failing.
enable_podman_restart() {
  if systemctl --user list-unit-files podman-restart.service >/dev/null 2>&1; then
    systemctl --user enable podman-restart.service >/dev/null 2>&1 \
      || warn "could not enable podman-restart.service — Postgres may not autostart after a reboot (run: systemctl --user enable podman-restart.service)"
  else
    warn "podman-restart.service not found — Postgres may not autostart after a reboot."
  fi
}

# rand_hex — 32 random bytes as 64 hex chars. od reads a finite input, so no
# stage of the pipe is cut short (pipefail-safe).
rand_hex() {
  head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'
}

# ensure_api_key <config_dir> — the seeded config requires an API key
# (vornik.host.yaml api.auth_enabled: true; hardened by default since the
# 2026-10-01 external scan). Writes one to <config_dir>/secrets/api.env
# (0600) unless a non-empty VORNIK_API_KEY is already set in a file the
# daemon's loader reads. secrets/*.env is the location both the daemon
# (internal/config/secrets_env.go) and shell-env.sh source, so vornikctl and
# the daemon share ONE copy. Never prints the key.
ensure_api_key() {
  _cfg="$1"
  for _f in "$_cfg/vornik.env" "$_cfg/secrets/env" "$_cfg"/secrets/*.env; do
    [ -r "$_f" ] || continue
    if grep -Eq '^(export[[:space:]]+)?VORNIK_API_KEY=["'"'"']?[^"'"'"'[:space:]]' "$_f"; then
      return 0
    fi
  done
  mkdir -p "$_cfg/secrets"
  chmod 700 "$_cfg/secrets"
  ( umask 077; printf '# Operator API key: log in to the UI with it; vornikctl reads it\n# via shell-env.sh. Generated by quickstart.sh.\nVORNIK_API_KEY=%s\n' "$(rand_hex)" > "$_cfg/secrets/api.env" )
  chmod 600 "$_cfg/secrets/api.env"
  ok "Generated an API key in $_cfg/secrets/api.env (0600)"
}

# ensure_scraper_token <config_dir> <deps_env> <scraper port> — a token for a
# scraper this install is about to register (GitHub #1711): one value in the deps
# .env (the container's) and in <config_dir>/secrets/scraper.env (the daemon's),
# both 0600. Returns 1, and touches nothing, when config.yaml or a project
# already names a scraper: that entry may send no token, and a scraper that asks
# for one would then refuse every call. The doctor's scraper_token check says
# how to turn it on there. Never prints the token.
ensure_scraper_token() {
  grep -Eqs '^[^#]*name:[[:space:]]*["'"'"']?scraper["'"'"']?([[:space:],}#]|$)' "$1/config.yaml" && return 1
  grep -Eqs "^[^#]*url:.*:$3([/\"'[:space:]]|\$)" "$1"/configs/projects/*.yaml && return 1
  _st="$(env_get "$2" SCRAPER_AUTH_TOKEN)"
  [ -n "$_st" ] || _st="$(rand_hex)"
  mkdir -p "$1/secrets" && chmod 700 "$1/secrets" || return 1
  ( umask 077; printf '# The scraper token the daemon sends; the same value is in the deps .env.\n# Generated by quickstart.sh.\nSCRAPER_AUTH_TOKEN=%s\n' "$_st" > "$1/secrets/scraper.env" ) || return 1
  chmod 600 "$1/secrets/scraper.env"
  env_set "$2" SCRAPER_AUTH_TOKEN "$_st" || { rm -f "$1/secrets/scraper.env"; return 1; }
  ok "The scraper asks for a token (secrets/scraper.env + deps .env, 0600)"
}

# db_volume_absent — true only when podman lists volumes and none is
# vornik-postgres-data, i.e. no local database can hold a password yet
# (Postgres fixes it when the volume is first initialised). A podman that
# cannot list volumes answers "present": the safe direction.
db_volume_absent() {
  _vols="$(podman volume ls --format '{{.Name}}' 2>/dev/null)" || return 1
  case "$_vols" in
    *vornik-postgres-data*) return 1 ;;
  esac
  return 0
}

# db_image_guard <compose_dir> — true when `compose up` may run on the
# database (#1194; postgres image pin design §2.3): a fresh volume (initdb
# runs under the pinned image), or an existing container, running or
# stopped, already on the pinned image. False when an existing database
# would be moved to another image: only vornik-update.sh does that, with the
# collation rebuild a glibc change needs. VORNIK_DB_IMAGE_OK=1 overrides.
db_image_guard() {
  [ "${VORNIK_DB_IMAGE_OK:-0}" = 1 ] && return 0
  db_volume_absent && return 0
  # shellcheck disable=SC2016 # the ${...} is compose text to match, not an expansion
  _pin="$(sed -n 's/^[[:space:]]*image:[[:space:]]*\${VORNIK_PG_IMAGE:-\([^}]*\)}.*/\1/p' "$1/deps.compose.yaml" | sed -n 1p)" # sed reads all its input: no SIGPIPE under pipefail
  [ -n "$_pin" ] || return 0
  _want="$(podman image inspect "$_pin" --format '{{.Id}}' 2>/dev/null)"
  _have="$(podman inspect vornik-postgres --format '{{.Image}}' 2>/dev/null)"
  [ -n "$_have" ] && [ -n "$_want" ] && [ "$_have" = "$_want" ]
}

# fresh_db_install <deps_env_path> — true only when nothing can already hold
# the database password: the deps .env does not exist yet AND no
# vornik-postgres-data volume exists (db_volume_absent).
fresh_db_install() {
  [ -e "$1" ] && return 1
  db_volume_absent
}

# known_default_db_password <value> — true for a shipped constant: a value an
# installer, example or test lane has shipped, plus the generic guesses. This
# list MUST equal knownDefaultDBPasswords in internal/api/doctor_db_credentials.go
# (TestDoctor412_QuickstartKnownDefaultsMatchDoctor fails when they differ). The
# doctor also flags a password equal to the role or database name; that is not
# checked here.
known_default_db_password() {
  _kd="$1"
  # One pair of surrounding quotes is not part of the password: systemd's
  # EnvironmentFile and compose's .env both strip it.
  case "$_kd" in
    \"*\"|\'*\') _kd="${_kd#?}"; _kd="${_kd%?}" ;;
  esac
  case "$(printf '%s' "$_kd" | tr '[:upper:]' '[:lower:]')" in
    vornik|swarmd|postgres|vornik_dev_password|password|changeme|secret|admin|test|your-secure-password) return 0 ;;
  esac
  return 1
}

# env_get <file> <key> — the last value of KEY=... in an env file ("" if none).
env_get() {
  [ -r "$1" ] || return 0
  sed -n "s/^$2=//p" "$1" | tail -n 1
}

# env_set <file> <key> <value> — set KEY=value in an env file, replacing every
# existing KEY= line or appending one, keeping the file's other lines. The value
# reaches awk through the environment, not the program text or a sed
# replacement, so a password holding |, & or \ is written byte-exact and never
# interpreted (#412). A value with a line break is refused (it would split the
# line); the file is then left unchanged. Lines are written with LF endings.
env_set() {
  # A literal newline: $(printf '\n') would strip it and match every value.
  _es_nl='
'
  _es_cr="$(printf '\r')"
  case "$3" in
    *"$_es_nl"*|*"$_es_cr"*) return 1 ;;
  esac
  _es_tmp="$1.tmp.$$"
  ( umask 077
    ES_KEY="$2" ES_VAL="$3" awk '
      BEGIN { k = ENVIRON["ES_KEY"]; v = ENVIRON["ES_VAL"]; done = 0 }
      index($0, k "=") == 1 { if (!done) { print k "=" v; done = 1 } ; next }
      { print }
      END { if (!done) print k "=" v }
    ' "$1" > "$_es_tmp" ) || { rm -f "$_es_tmp"; return 1; }
  chmod 600 "$_es_tmp" && mv "$_es_tmp" "$1"
}

# db_host_local <config_dir> — true when the daemon's database is this host's
# deps Postgres. The host is VORNIK_DATABASE_HOST in vornik.env (the daemon's
# env override), else database.host in config.yaml, else the daemon's compiled
# default, localhost. Local means: the compose service name, localhost, or a
# loopback/unspecified address. Only then does the local vornik-postgres-data
# volume say anything about which password the database holds. A host this
# script cannot read (an unreadable config.yaml, a flow-style database block,
# an empty host value) counts as NOT local, the safe direction: the caller then
# keeps the value and warns rather than regenerate it (review round 3, F1).
db_host_local() {
  _dh="$(env_get "$1/vornik.env" VORNIK_DATABASE_HOST)"
  if [ -z "$_dh" ] && [ -e "$1/config.yaml" ]; then
    [ -r "$1/config.yaml" ] || return 1
    # Prints "H <host>" for a block-style host, "?" for a form it cannot read,
    # nothing when the database block or its host key is absent.
    _dh="$(awk '
      /^database:/ { v = $0; sub(/^database:[[:space:]]*/, "", v); sub(/[[:space:]]*#.*/, "", v)
                     if (v != "") { print "?"; exit } ; f = 1; next }
      f && /^[^[:space:]#]/ { f = 0 }
      f && $1 == "host:" { if (NF < 2 || substr($2, 1, 1) == "#") print "?"; else print "H " $2; exit }
    ' "$1/config.yaml")"
    case "$_dh" in
      "") _dh=localhost ;;
      "?") return 1 ;;
      *) _dh="$(printf '%s' "${_dh#H }" | tr -d "\"'")"; [ -n "$_dh" ] || return 1 ;;
    esac
  fi
  case "${_dh:-localhost}" in
    postgres|localhost|127.*|::1|"[::1]"|0.0.0.0|::) return 0 ;;
  esac
  return 1
}

# stamp_host_values <vornik.env> <uid:gid> <database port> <HTTP port>:
# writes both ports to every setting that names one, so an install on other
# ports starts (GitHub #1690).
stamp_host_values() {
  env_set "$1" VORNIK_RUN_AS_USER "$2" && env_set "$1" VORNIK_DATABASE_PORT "$3" || return 1
  [ "$3" = 5432 ] || env_set "$1" VORNIK_DB_WAIT_PORT "$3" || return 1
  [ "$4" = 8080 ] && return 0
  env_set "$1" VORNIK_SERVER_ADDRESS "0.0.0.0:$4" && env_set "$1" AGENT_LLM_ENDPOINT "http://host.containers.internal:$4/api/v1"
}

# seed_db_password <config_dir> <deps_env> <deps_env_example> — keep the
# daemon's VORNIK_DATABASE_PASSWORD (<config_dir>/vornik.env) and the deps
# compose POSTGRES_PASSWORD (<deps_env>) on ONE value, and never write a
# constant (GitHub #412; quickstart design §3.3, hygiene design §2.1 D1, §2.6):
#   both set, differ     stop: the daemon could not log in
#   a known default, no volume, local database host
#                        nothing holds it (Postgres fixes the password when the
#                        volume is first initialised), so a new value is
#                        generated into BOTH files, whichever file held it
#   a known default otherwise (a kept volume, or an external database host)
#                        kept so the install keeps working, with a warning
#   one set              copy it to the other
#   both set, equal      keep both
#   neither, no volume   generate one into both
#   neither, a volume    stop: no value this script could write is known to
#                        open it
# This function owns <deps_env>: it creates it from the example (0600) when
# absent. The password is never printed.
seed_db_password() {
  _sd_cfg="$1/vornik.env"; _sd_deps="$2"; _sd_ex="$3"
  _sd_runbook="docs/operator/2026-10-21-database-credential-retrofit.md (retrofit runbook)"
  _sd_v="$(env_get "$_sd_cfg" VORNIK_DATABASE_PASSWORD)"
  _sd_d="$(env_get "$_sd_deps" POSTGRES_PASSWORD)"
  if [ -n "$_sd_v" ] && [ -n "$_sd_d" ] && [ "$_sd_v" != "$_sd_d" ]; then
    die "VORNIK_DATABASE_PASSWORD in $_sd_cfg and POSTGRES_PASSWORD in $_sd_deps differ, so the daemon cannot log in to its database. Set both to the password the database was created with, then re-run. Rotating it: $_sd_runbook."
  fi
  _sd_val="${_sd_v:-$_sd_d}"
  _sd_regen=""
  if [ -n "$_sd_val" ] && known_default_db_password "$_sd_val" && db_host_local "$1" && db_volume_absent; then
    _sd_val=""; _sd_regen=1   # a shipped default that no database holds yet
  fi
  if [ -z "$_sd_val" ]; then
    db_volume_absent || die "An existing vornik-postgres-data volume (or a podman that cannot list volumes) may hold a database password that neither $_sd_cfg nor $_sd_deps records. Set VORNIK_DATABASE_PASSWORD in $_sd_cfg to the password that volume was created with (an install made before 2026-10-21 used vornik_dev_password), then re-run. Rotating it: $_sd_runbook."
    _sd_val="$(rand_hex)"
    [ ${#_sd_val} -eq 64 ] || die "could not generate a database password (/dev/urandom unreadable?)"
    _sd_msg="Generated a per-install database password (vornik.env + deps .env, 0600)"
  else
    _sd_msg="Database password: one value in vornik.env and the deps .env"
    known_default_db_password "$_sd_val" && warn "The database password is a shipped default that other installs share. It was kept because a database may already use it; rotate it: $_sd_runbook."
  fi
  if [ ! -f "$_sd_deps" ]; then
    ( umask 077; cp "$_sd_ex" "$_sd_deps" ) || die "cannot create $_sd_deps"
  fi
  env_set "$_sd_deps" POSTGRES_PASSWORD "$_sd_val" || die "cannot write $_sd_deps"
  if [ -z "$_sd_v" ] || [ -n "$_sd_regen" ]; then
    env_set "$_sd_cfg" VORNIK_DATABASE_PASSWORD "$_sd_val" || die "cannot write $_sd_cfg"
  fi
  ok "$_sd_msg"
}

# warn_auth_disabled <config.yaml> — a re-run never edits an existing config;
# it says so when that config still serves the API without a key.
# seed_configs <repo> <config-dir>: the registry tree the daemon reads.
# A fresh install gets the whole repo tree (projects included); every run then
# deploys the assets the release added, preserve-existing, and stamps the
# template baseline. Before 2026-10-02 only the first run copied anything, so
# a re-run never delivered a new subtree such as agent-templates
# (image-freshness design §15.5).
seed_configs() {
  sc_repo="$1"; sc_dir="$2"
  if [ -z "$(ls -A "$sc_dir/configs" 2>/dev/null)" ]; then
    mkdir -p "$sc_dir/configs"
    cp -r "$sc_repo/configs/." "$sc_dir/configs/"
    ok "Seeded $sc_dir/configs from the repo registry"
  fi
  if VORNIK_DEPLOY_REVISION="$(git -C "$sc_repo" rev-parse HEAD 2>/dev/null)" \
       "$sc_repo/scripts/config-deploy.sh" "$sc_dir" >/dev/null; then
    ok "Deployed the release's config assets into $sc_dir/configs (existing files kept)"
  else
    warn "Deploying the release's config assets reported a problem; re-run: $sc_repo/scripts/config-deploy.sh $sc_dir"
  fi
}

# seed_config_yaml <template> <config.yaml> — only its owner may read it: the
# setup guide and the owner put keys in it, and `vornikctl doctor` warns when
# others can (#1825).
seed_config_yaml() {
  cp "$1" "$2" && chmod 600 "$2"
}

warn_auth_disabled() {
  if grep -Eq '^[[:space:]]*auth_enabled:[[:space:]]*false' "$1" 2>/dev/null; then
    warn "$1 has api.auth_enabled: false — the API and UI accept requests without a key."
    warn "  Set api.auth_enabled: true and api.api_keys: [\"\${VORNIK_API_KEY}\"] (the key is in secrets/api.env), then: systemctl --user restart vornik"
  fi
}

# --- Optional HTTPS front door (VORNIK_PUBLIC_HOSTNAME; GitHub #839 part A,
# quickstart design amendment 2026-11-19). Caddy terminates TLS; login stays
# Vornik's own, one session per person. No Python, no YAML rewrite, and a
# re-run never edits an existing config.

# https_hostname_ok <name> — a DNS name: letters, digits, dots and hyphens,
# no empty label, no label starting or ending with a hyphen. It is pasted
# into a Caddyfile, so nothing else may get through.
https_hostname_ok() {
  case "$1" in
    ''|*[!A-Za-z0-9.-]*|.*|*.|*..*|-*|*-.*|*.-*|*-) return 1 ;;
  esac
  return 0
}

# https_render_site <template> <hostname> <http-port> <out>
https_render_site() {
  sed -e "s/__VORNIK_HOSTNAME__/$2/g" -e "s/__VORNIK_HTTP_PORT__/$3/g" "$1" > "$4"
}

# https_config_block <hostname> — the server: lines Vornik needs behind the
# proxy, indented for the server block.
https_config_block() {
  printf '  public_base_url: "https://%s"\n' "$1"
  printf '  real_ip:\n'
  printf '    enabled: true\n'
  printf '    header: X-Real-IP\n'
  printf '    trusted_proxies: ["127.0.0.1/32", "::1/128"]\n'
}

# https_seed_config <config.yaml> <hostname> — on a FRESH seed only: insert
# the block right after the template's `server:` line (the file was just
# copied from our own template, so its layout is known).
https_seed_config() {
  _blk="$(https_config_block "$2")"
  # Fails when no `server:` line took the block (review 0db8 L1): a silent
  # miss would leave every proxied request keyed on 127.0.0.1.
  awk -v blk="$_blk" '{ print } /^server:[[:space:]]*$/ && !done { print blk; done = 1 }
    END { exit done ? 0 : 1 }' "$1" > "$1.tmp.$$" &&
    mv "$1.tmp.$$" "$1" || { rm -f "$1.tmp.$$"; warn "$1 has no server: block; add the HTTPS block by hand:"; https_config_block "$2" >&2; return 1; }
}

# https_port_ok <port> — digits only; it is pasted into the Caddyfile.
https_port_ok() {
  case "$1" in ''|*[!0-9]*) return 1 ;; esac
  return 0
}

# https_install_site <rendered> — validate, then install as
# $VORNIK_CADDY_ETC/vornik.caddy (default /etc/caddy). The site is live only
# when the Caddyfile imports it; this never takes over an existing Caddyfile.
# Returns 0 when Caddy was reloaded, 3 when HTTPS is not active yet, 1 on a
# file that does not validate.
https_install_site() {
  _etc="${VORNIK_CADDY_ETC:-/etc/caddy}"
  _site="$_etc/vornik.caddy"
  if ! caddy validate --adapter caddyfile --config "$1" >/dev/null 2>&1; then
    warn "The generated Caddy site did not validate; nothing was installed."
    return 1
  fi
  sudo install -m 0644 "$1" "$_site" || return 1
  if [ ! -e "$_etc/Caddyfile" ]; then
    # noclobber (review 0db8 L2): a Caddyfile someone else created since the
    # check above is never overwritten.
    printf '# vornik-https-site\nimport %s\n' "$_site" |
      sudo sh -c 'set -C; cat > "$1"' sh "$_etc/Caddyfile" 2>/dev/null || [ -e "$_etc/Caddyfile" ] || return 1
  fi
  if ! grep -Eq "^[[:space:]]*import[[:space:]]+$_site([[:space:]]|\$)" "$_etc/Caddyfile" 2>/dev/null; then
    warn "HTTPS is not active yet: $_etc/Caddyfile does not import the Vornik site."
    warn "  Add this line to it, then: sudo systemctl reload caddy"
    warn "    import $_site"
    return 3
  fi
  sudo systemctl reload caddy || return 1
  return 0
}

# https_probe <hostname> — one request to the login page; reports, decides
# nothing.
https_probe() {
  if curl -fsS -o /dev/null --max-time 20 "https://$1/ui/login"; then
    ok "https://$1/ answers (sign in with your own API key)"
  else
    warn "https://$1/ did not answer yet: DNS for $1 must point here and port 443 be open; Caddy's log: journalctl -u caddy -e"
  fi
}

# check_user_namespaces stops the install when rootless podman cannot set up
# a user namespace on this host (GitHub #943). Without one, the build
# container and every container the daemon starts fail ("newuidmap: write to
# uid_map failed"), and the build step's "Build failed ... build on a host
# with Go" sent people the wrong way. Usual inside an unprivileged LXC or
# OpenVZ container, or for a user with no subuid/subgid ranges.
check_user_namespaces() {
  local out
  if out="$(podman unshare true 2>&1)"; then
    return 0
  fi
  die "rootless podman cannot set up a user namespace on this host (\`podman unshare true\` failed), so Vornik cannot run here. This is usual inside an unprivileged LXC or OpenVZ container; on a VM or a normal host, check that your user has subuid and subgid ranges (grep \"\$USER\" /etc/subuid /etc/subgid). podman said: $(printf '%s' "$out" | sed -n 1p)"
}

# When sourced by quickstart_test.sh, stop here — expose the helpers above
# without running the install body (which calls sudo/podman/git/build).
if [ "${VORNIK_QUICKSTART_SOURCED:-}" = 1 ]; then return 0 2>/dev/null || exit 0; fi

# macOS handoff: this script is the get.vornik.io entry point for BOTH OSes
# (the redirect serves it for every path; the OS is differentiated HERE, not by
# URL). A native-mac daemon can't preserve zero-egress, so macOS runs the whole
# stack in a Lima Linux VM — hand off to that installer, which provisions the VM
# and runs THIS quickstart inside it (where uname=Linux, so the guard below is a
# no-op and the Linux install proceeds — no loop). See
# https://docs.vornik.io
if [ "$(uname -s)" = "Darwin" ]; then
  mac_base="${VORNIK_INSTALL_BASE:-https://raw.githubusercontent.com/EaseIT-cz/vornik/${REF}/deployments}"
  echo "vornik: macOS detected → handing off to the Lima-VM installer (${mac_base}/macos/install.sh)"
  curl -fsSL "${mac_base}/macos/install.sh" | VORNIK_REF="${REF}" bash
  exit "$?"
fi
[ "$(uname -s)" = "Linux" ] || die "This quickstart targets Linux or macOS (rootless podman / Lima VM). For Windows or k8s, see deployments/podman/README.md and docs/public/getting-started/index.md."
[ "$(id -u)" -ne 0 ] || die "Run as a normal (non-root) user: Vornik CE installs as a rootless 'systemctl --user' service and spawns agents via your rootless podman. (The Enterprise RPM/deb is the system-service path.)"

CONFIG_DIR="$HOME/.config/vornik"
DATA_DIR="$HOME/.local/share/vornik"
BIN_DIR="$HOME/.local/bin"
UNIT_DIR="$HOME/.config/systemd/user"

# ---------------------------------------------------------------------------
# 1. Prerequisites. Works across mutable distros (dnf/apt/zypper/pacman),
#    Homebrew, and immutable/ostree hosts (Bazzite, Silverblue, Kinoite,
#    …) where podman ships in the base image and there is no dnf. We never
#    assume a single package manager: each tool is installed only if it is
#    actually missing, and the compose provider prefers a no-root /
#    no-reboot path (pip --user) so immutable hosts don't need an
#    rpm-ostree layer + reboot just to get going.
# ---------------------------------------------------------------------------
# (detection helpers have_compose / is_immutable / install_sys /
#  ensure_compose live above the source-guard, so quickstart_test.sh can
#  exercise them in isolation.)

# Homebrew may be installed but not yet on PATH under `curl | bash`.
if ! command -v brew >/dev/null 2>&1; then
  for b in /home/linuxbrew/.linuxbrew/bin/brew "$HOME/.linuxbrew/bin/brew"; do
    [ -x "$b" ] && eval "$("$b" shellenv)" && break
  done
fi
# Optional HTTPS front door (GitHub #839): checked before anything changes.
if [ -n "${VORNIK_PUBLIC_HOSTNAME:-}" ]; then
  https_hostname_ok "$VORNIK_PUBLIC_HOSTNAME" || die "VORNIK_PUBLIC_HOSTNAME='$VORNIK_PUBLIC_HOSTNAME' is not a DNS name (letters, digits, dots and hyphens)."
  https_port_ok "$HTTP_PORT" || die "VORNIK_HTTP_PORT='$HTTP_PORT' is not a port number."
  command -v caddy >/dev/null 2>&1 || die "VORNIK_PUBLIC_HOSTNAME needs Caddy on this host; install its system package first (deployments/podman/README.md, Exposing beyond the host)."
  warn "HTTPS mode writes /etc/caddy/vornik.caddy with sudo and reloads Caddy; Vornik's own login stays the sign-in."
fi
# Core tools. On Bazzite/Silverblue these are already in the base image, so
# this loop usually no-ops — we never reinstall what's present.
missing=()
for t in podman git curl; do command -v "$t" >/dev/null 2>&1 || missing+=("$t"); done
if [ "${#missing[@]}" -gt 0 ]; then
  log "Installing: ${missing[*]}"
  compose_pkg=""
  have_compose || compose_pkg=podman-compose
  # shellcheck disable=SC2086 # empty means no extra package
  is_immutable || require_sudo_can_ask "${missing[@]}" $compose_pkg
  if ! install_sys "${missing[@]}"; then
    if is_immutable; then
      die "Immutable OS detected and these tools are missing: ${missing[*]}.
  Layer them, reboot, then re-run:
      sudo rpm-ostree install ${missing[*]} && systemctl reboot
  Or install Homebrew (https://brew.sh) — it needs no reboot — and re-run."
    fi
    die "Could not install: ${missing[*]}. Install them with your package manager and re-run."
  fi
fi
command -v podman >/dev/null 2>&1 || die "podman is required but still not available."
check_user_namespaces

ensure_compose || die "No podman compose provider available. Install one in a terminal, then re-run:
      $(sys_install_cmd podman-compose || echo 'python3 -m pip install --user podman-compose')"

compose=(podman compose)
podman compose version >/dev/null 2>&1 || compose=(podman-compose)
ok "Using compose provider: ${compose[*]}"

# Keep the user service running after logout so agents survive a closed SSH
# session. Linger is load-bearing (without it nothing autostarts), so verify
# it actually took and escalate to sudo if the unprivileged call was denied.
ensure_linger

# ---------------------------------------------------------------------------
# 2. Fetch the build context + config seed.
# ---------------------------------------------------------------------------
if [ "${VORNIK_SKIP_FETCH:-}" = "1" ]; then
  [ -f "$DIR/deployments/podman/deps.compose.yaml" ] || die "VORNIK_SKIP_FETCH=1 but $DIR is not a Vornik checkout."
  log "Using existing checkout (no fetch): $DIR"
elif [ -d "$DIR/.git" ]; then
  log "Updating existing checkout at $DIR"
  # Hard-reset to the remote ref rather than `pull --ff-only`. The CE publish
  # rewrites EaseIT-cz/vornik history, so a returning checkout can't fast-forward
  # — the old code then warned and continued on a STALE tree, and the curled
  # (latest) quickstart would reference files that tree lacks (e.g.
  # config/vornik.host.yaml) → a confusing `cp: cannot stat` later. $DIR is a
  # throwaway build/seed checkout (real config lives in ~/.config/vornik), so
  # discarding local state here is safe. Fall back to a clean re-clone.
  if ! git -C "$DIR" fetch --depth 1 origin "$REF" --quiet \
     || ! git -C "$DIR" reset --hard FETCH_HEAD --quiet; then
    warn "could not update $DIR cleanly — re-cloning"
    require_safe_checkout_dir "$DIR"
    rm -rf "$DIR"
    git clone --depth 1 --branch "$REF" "$REPO_URL" "$DIR" \
    || die "Could not check out '$REF' from $REPO_URL. If a release was just cut, its tag may not be published yet — retry in a moment, or set VORNIK_REF=main to install from latest source."
  fi
else
  log "Cloning $REPO_URL ($REF) -> $DIR"
  require_safe_checkout_dir "$DIR"
  git clone --depth 1 --branch "$REF" "$REPO_URL" "$DIR" \
    || die "Could not check out '$REF' from $REPO_URL. If a release was just cut, its tag may not be published yet — retry in a moment, or set VORNIK_REF=main to install from latest source."
fi

# ---------------------------------------------------------------------------
# 3. Build the daemon + CLI in an ephemeral golang container (no host Go).
#    Output to $DIR/.bin, then install to ~/.local/bin. Module + build
#    caches persist in named volumes so re-runs are fast. label=disable
#    avoids relabeling the whole checkout (same approach the daemon uses
#    for podman ops); harmless on non-SELinux hosts.
# ---------------------------------------------------------------------------
log "Building vornik + vornikctl (first run downloads modules, ~2-3 min)..."
mkdir -p "$DIR/.bin" "$BIN_DIR"
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
VERSION="${VORNIK_VERSION:-$(git -C "$DIR" describe --tags --always 2>/dev/null || echo dev)}"
LDFLAGS="-X main.Version=${VERSION} -X main.BuildDate=${BUILD_DATE}"
if podman run --rm \
     --security-opt label=disable \
     -v "$DIR":/src \
     -v "$DIR/.bin":/out \
     -v vornik-go-build-cache:/root/.cache/go-build \
     -v vornik-go-mod-cache:/go/pkg/mod \
     -w /src \
     -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
     "$GO_IMAGE" \
     sh -c "go build -ldflags=\"$LDFLAGS\" -o /out/vornik ./cmd/vornik && go build -ldflags=\"$LDFLAGS\" -o /out/vornikctl ./cmd/vornikctl"; then
  install -m 0755 "$DIR/.bin/vornik"    "$BIN_DIR/vornik"
  install -m 0755 "$DIR/.bin/vornikctl" "$BIN_DIR/vornikctl"
  ok "Installed vornik + vornikctl -> $BIN_DIR"
else
  die "Build failed. Retry, or build on a host with Go: (cd $DIR && go build -o ~/.local/bin/vornik ./cmd/vornik)."
fi
case ":$PATH:" in
  *":$BIN_DIR:"*) : ;;
  *) warn "$BIN_DIR is not on your PATH. Add it, then re-open your shell:"
     warn "  echo 'export PATH=\"\$HOME/.local/bin:\$PATH\"' >> ~/.bashrc" ;;
esac

# Operator shell fragment (T-1089). vornikctl runs the daemon's full config load
# and validation but resolves paths + secrets from the INVOKING SHELL, not from
# the systemd unit — so in a plain shell commands like `vornikctl backup` fail on
# unrelated rules purely for want of the daemon's environment. Generate the
# fragment; contains only non-secret paths plus a loop sourcing the 0600 secret
# files. We ADVISE rather than edit any rc: this script is curl|bash'd, and
# silently rewriting a user's shell rc is not ours to do.
if [ -x "$DIR/scripts/gen-shell-env.sh" ] || [ -r "$DIR/scripts/gen-shell-env.sh" ]; then
  if bash "$DIR/scripts/gen-shell-env.sh" "$CONFIG_DIR" "$DATA_DIR" "$CONFIG_DIR/shell-env.sh" >/dev/null 2>&1; then
    # vornikctl asks 8080 unless told otherwise (#1690).
    [ "$HTTP_PORT" = 8080 ] || printf 'export VORNIK_API_URL="http://localhost:%s"\n' "$HTTP_PORT" >> "$CONFIG_DIR/shell-env.sh"
    ok "Wrote $CONFIG_DIR/shell-env.sh (makes vornikctl resolve the same config as the daemon)"
    log "  To use it in every shell, add this line to your shell rc:"
    log "    [ -r \"$CONFIG_DIR/shell-env.sh\" ] && . \"$CONFIG_DIR/shell-env.sh\""
  else
    warn "Could not generate $CONFIG_DIR/shell-env.sh — vornikctl may need VORNIK_CONFIG set by hand."
  fi
fi

# ---------------------------------------------------------------------------
# 4. Build the agent image into the host's rootless podman storage. The
#    daemon spawns each task's agent as a sibling container from here. The
#    image's internal user is built with your uid/gid so bind-mounted
#    workspaces stay writable under rootless podman. The fully-qualified
#    localhost/ ref is required: podman refuses bare short-names
#    non-interactively, so an unqualified ref fails every job at start.
# ---------------------------------------------------------------------------
log "Building the agent image ghcr.io/easeit-cz/vornik-agent:latest (first run ~1-2 min)..."
# VORNIK_REVISION stamps the image with the commit it was built from. It is
# what makes staleness detectable later: `vornikctl doctor` compares this
# against the daemon's own build revision, and vornik-update.sh reads it to
# skip rebuilding an image that is already current.
QUICKSTART_REV="$(git -C "$DIR" rev-parse HEAD 2>/dev/null || echo unknown)"
QUICKSTART_VER="$(git -C "$DIR" describe --tags --always 2>/dev/null || echo dev)"
if podman build -f "$DIR/images/vornik-agent/Containerfile" \
     --build-arg VORNIK_UID="$(id -u)" \
     --build-arg VORNIK_GID="$(id -g)" \
     --build-arg VORNIK_REVISION="$QUICKSTART_REV" \
     --build-arg VORNIK_VERSION="$QUICKSTART_VER" \
     -t ghcr.io/easeit-cz/vornik-agent:latest "$DIR"; then
  ok "Agent image built: ghcr.io/easeit-cz/vornik-agent:latest"
else
  warn "Agent image build failed — jobs will fail at container start until it exists."
  warn "  retry: podman build -f $DIR/images/vornik-agent/Containerfile -t ghcr.io/easeit-cz/vornik-agent:latest $DIR"
fi

# ---------------------------------------------------------------------------
# 5. Seed host config (XDG) on first run. Never clobber existing files so a
#    re-run preserves operator edits and project/swarm changes.
# ---------------------------------------------------------------------------
make_data_dir "$DATA_DIR" || die "Could not create $DATA_DIR."
mkdir -p "$CONFIG_DIR/configs" "$DATA_DIR/artifacts" "$DATA_DIR/workspaces"

# Guard: the seed templates must exist in the checkout. If they don't, $DIR is
# a stale/partial checkout — fail with an actionable message instead of a raw
# `cp: cannot stat`.
for f in deployments/podman/config/vornik.host.yaml deployments/podman/vornik.env.example; do
  [ -f "$DIR/$f" ] || die "Missing $f in $DIR — the checkout looks stale/incomplete. Remove it and re-run: rm -rf '$DIR' && curl -fsSL https://get.vornik.io | bash"
done

new_install=""
if [ ! -f "$CONFIG_DIR/config.yaml" ]; then
  seed_config_yaml "$DIR/deployments/podman/config/vornik.host.yaml" "$CONFIG_DIR/config.yaml" || die "cannot write $CONFIG_DIR/config.yaml"
  new_install=1
  ok "Seeded $CONFIG_DIR/config.yaml"
  if [ -n "${VORNIK_PUBLIC_HOSTNAME:-}" ]; then
    https_seed_config "$CONFIG_DIR/config.yaml" "$VORNIK_PUBLIC_HOSTNAME" &&
      ok "config.yaml trusts the local proxy and names https://$VORNIK_PUBLIC_HOSTNAME"
  fi
  telemetry_interactive=0
  if [ -t 1 ] && [ -c /dev/tty ] && [ -r /dev/tty ] && [ -w /dev/tty ]; then
    telemetry_interactive=1
  fi
  configure_anonymous_telemetry "$CONFIG_DIR/config.yaml" "$telemetry_interactive"
fi

if [ ! -f "$CONFIG_DIR/vornik.env" ]; then
  cp "$DIR/deployments/podman/vornik.env.example" "$CONFIG_DIR/vornik.env"
  chmod 600 "$CONFIG_DIR/vornik.env"
  # Stamp host-specific values into the freshly seeded env only.
  stamp_host_values "$CONFIG_DIR/vornik.env" "$(id -u):$(id -g)" "$PG_PORT" "$HTTP_PORT" || die "cannot write $CONFIG_DIR/vornik.env"
  ok "Seeded $CONFIG_DIR/vornik.env (add your LLM key here)"
fi
# One database password in vornik.env and the deps .env, generated per install
# and never the shipped constant (GitHub #412, design §3.3). This owns the deps
# .env: it creates it from the example, so step 6 does not.
new_deps_env=""; [ -f "$DIR/deployments/podman/.env" ] || new_deps_env=1
seed_db_password "$CONFIG_DIR" "$DIR/deployments/podman/.env" "$DIR/deployments/podman/.env.example"
# Every later compose run reads the port here. A re-run without POSTGRES_PORT
# keeps the port that the service uses (#1690).
[ -n "${POSTGRES_PORT:-}" ] || PG_PORT="$(env_get "$CONFIG_DIR/vornik.env" VORNIK_DATABASE_PORT)"
PG_PORT="${PG_PORT:-5432}"
[ -z "$new_deps_env" ] || env_set "$DIR/deployments/podman/.env" POSTGRES_PORT "$PG_PORT" || die "cannot write $DIR/deployments/podman/.env"
ensure_api_key "$CONFIG_DIR"
[ -n "$new_install" ] || warn_auth_disabled "$CONFIG_DIR/config.yaml"
if [ -n "${VORNIK_PUBLIC_HOSTNAME:-}" ] && [ -z "$new_install" ] && ! grep -q 'header: X-Real-IP' "$CONFIG_DIR/config.yaml"; then
  # A re-run never edits an existing config (#839): it says what to add.
  warn "$CONFIG_DIR/config.yaml was not changed. For HTTPS behind Caddy, add under server:"
  https_config_block "$VORNIK_PUBLIC_HOSTNAME" | sed 's/^/      /' >&2
fi

# Seed the registry tree on first run; deploy what the release added on every run.
seed_configs "$DIR" "$CONFIG_DIR"

# ---------------------------------------------------------------------------
# 6. Bring up dependencies (PostgreSQL; scraper on Enterprise).
# ---------------------------------------------------------------------------
cd "$DIR/deployments/podman"

if ! db_image_guard "$DIR/deployments/podman"; then
  die "An existing database (the vornik-postgres-data volume) is not on the image this release pins, or its container is gone.
  The quickstart does not move a database to a new image: a newer glibc changes text sort order, and indexes must be rebuilt.
  Run the updater instead: $DIR/deployments/podman/vornik-update.sh
  If the vornik-postgres container is gone, start it on the image it was created with first:
    (cd $DIR/deployments/podman && VORNIK_PG_IMAGE=<that image> ${compose[*]} -f deps.compose.yaml up -d)
  If you know the volume was initialised on this release's image, set VORNIK_DB_IMAGE_OK=1."
fi
log "Starting PostgreSQL + pgvector..."
VORNIK_HTTP_PORT="$HTTP_PORT" POSTGRES_PORT="$PG_PORT" \
  "${compose[@]}" -f deps.compose.yaml up -d

enable_podman_restart

# scraper.compose.yaml is Enterprise-only (stripped from the CE tree).
if [ -f scraper.compose.yaml ]; then
  log "Starting the scraper (Enterprise)..."
  scraper_auth=()
  if ensure_scraper_token "$CONFIG_DIR" .env "${SCRAPER_PORT:-8787}"; then scraper_auth=(--bearer-secret SCRAPER_AUTH_TOKEN); fi
  if "${compose[@]}" -f scraper.compose.yaml up -d --build; then
    # Register it daemon-wide (#1216), unless config.yaml already names a
    # scraper: an operator's entry is never edited. Projects still subscribe.
    "$BIN_DIR/vornikctl" config mcp-server-ensure --config "$CONFIG_DIR/config.yaml" \
      --name scraper --transport sse --url "http://127.0.0.1:${SCRAPER_PORT:-8787}/sse" --timeout-seconds 90 \
      ${scraper_auth[@]+"${scraper_auth[@]}"} \
      || warn "could not register the scraper in $CONFIG_DIR/config.yaml; vornikctl doctor names the entry to add."
  else
    warn "scraper failed to start — research-via-browser features will be unavailable."
  fi
fi

# ---------------------------------------------------------------------------
# 7. Install + start the daemon user service.
# ---------------------------------------------------------------------------
log "Installing the vornik user service..."
mkdir -p "$UNIT_DIR"
install -m 0644 "$DIR/deployments/podman/systemd/vornik.service" "$UNIT_DIR/vornik.service"
systemctl --user daemon-reload
systemctl --user enable --now vornik.service || die "Failed to start vornik.service. Check: journalctl --user -u vornik -e"
# Daily scheduled backup (#1203); never replaces an existing unit, never fails.
bash "$DIR/deployments/podman/install-timer.sh" vornik-backup on "$UNIT_DIR" "$CONFIG_DIR" "$BIN_DIR" || true
# Project dependencies on a timer (#1365): installed, off until turned on.
bash "$DIR/deployments/podman/install-timer.sh" vornik-deps off "$UNIT_DIR" "$CONFIG_DIR" "$BIN_DIR" || true

# Optional HTTPS front door (#839): Caddy terminates TLS for the daemon.
if [ -n "${VORNIK_PUBLIC_HOSTNAME:-}" ]; then
  https_site_tmp="$(mktemp)"
  https_render_site "$DIR/deployments/podman/https/Caddyfile" "$VORNIK_PUBLIC_HOSTNAME" "$HTTP_PORT" "$https_site_tmp"
  https_rc=0; https_install_site "$https_site_tmp" || https_rc=$?
  rm -f "$https_site_tmp"
  [ "$https_rc" = 0 ] && https_probe "$VORNIK_PUBLIC_HOSTNAME"
  warn "Firewall port $HTTP_PORT from everything but this host: the agents reach it locally, everyone else through https://$VORNIK_PUBLIC_HOSTNAME."
fi

# ---------------------------------------------------------------------------
# 8. Wait for readiness and report.
# ---------------------------------------------------------------------------
log "Waiting for the daemon to become ready (schema migrates automatically)..."
ready=""
for _ in $(seq 1 120); do
  if curl -fsS "http://localhost:${HTTP_PORT}/readyz" >/dev/null 2>&1; then ready=1; break; fi
  sleep 2
done

echo
if [ -n "$ready" ]; then
  ok "Vornik is up and ready."
  if [ -n "$new_install" ]; then
    "$BIN_DIR/vornikctl" telemetry emit-install --source quickstart >/dev/null 2>&1 || true
  fi
else
  warn "Vornik did not report ready within the timeout. Check logs: journalctl --user -u vornik -e"
fi

cat <<EOF

  ${c_green}Connect${c_off}
    UI       http://localhost:${HTTP_PORT}/ui
             log in with the API key: grep VORNIK_API_KEY ${CONFIG_DIR}/secrets/api.env
    API      http://localhost:${HTTP_PORT}   (header: X-API-Key)
    CLI      vornikctl doctor
    Health   curl http://localhost:${HTTP_PORT}/readyz

  ${c_green}Run tasks${c_off} — connect an LLM:
    guided   open http://localhost:${HTTP_PORT}/ui — the first-run setup guide
             (/ui/setup) tests your endpoint + key and creates a first project
    manual   edit ${CONFIG_DIR}/vornik.env    # set VORNIK_CHAT_API_KEY (+ CHAT_ENDPOINT / CHAT_MODEL)
             and  ${CONFIG_DIR}/config.yaml   # chat: enabled: true
             then  systemctl --user restart vornik

  ${c_green}Control${c_off}
    check    vornikctl doctor
    list     vornikctl project list
    (If 'vornikctl' isn't found, add ~/.local/bin to your PATH — see the note above.)

  ${c_green}Manage${c_off}
    logs     journalctl --user -u vornik -f
    restart  systemctl --user restart vornik
    stop     systemctl --user stop vornik
    deps     (cd ${DIR}/deployments/podman && ${compose[*]} -f deps.compose.yaml down)   # the data stays; never add -v, see deployments/podman/README.md

EOF

print_success_footer
