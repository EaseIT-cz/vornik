#!/usr/bin/env bash
# pg-image-step.sh — move the bundled Postgres to the pinned image, safely
# (GitHub #1194; https://docs.vornik.io §2.2).
#
#   pg-image-step.sh <compose dir> <backup dir>
#   pg-image-step.sh --check <compose dir>
#
# --check runs before the service stops: it pulls the pin and renders the
# compose file, and changes no container (GitHub #1689). Exit 0: the step can
# run or has nothing to do. Exit 12: it cannot; the message says what to set.
#
# deployments/podman/.env holds the values the compose file needs. What an
# install does not set there or in the environment is taken from the running
# container (#1689).
#
# Called by vornik-update.sh inside the cutover, with the daemon stopped.
# 1. Resolve the pinned image (deps.compose.yaml's VORNIK_PG_IMAGE default);
#    equal to the running container's image: nothing to do.
# 2. Keep the old image (tag + STATE.txt) for the rollback.
# 3. Recreate only the postgres service on the pinned image.
# 4. In every database whose collation version moved: rebuild the indexes on
#    a libc collation other than C/POSIX with plain REINDEX, then refresh the
#    collation version; the templates too.
# 5. ALTER EXTENSION vector UPDATE where it exists.
#
# Exit 0: done or nothing to do (air-gapped: skipped, said so).
# Exit 10: failed before the rebuild; the old image is running again, or the
# message says that no database is and how to start it.
# Exit 11: failed during the rebuild; roll forward by running the updater again.
set -uo pipefail

check=0
if [ "${1:-}" = --check ]; then
	check=1
	shift
fi
compose_dir=${1:?compose dir}
backup_dir=${2:-}
[ "$check" = 1 ] || : "${backup_dir:?backup dir}"
container=${VORNIK_PG_CONTAINER:-vornik-postgres}
pg_user=${VORNIK_PG_USER:-vornik}
podman_bin=${PG_IMAGE_STEP_PODMAN:-podman} # test seam
compose_file="$compose_dir/deps.compose.yaml"

say() { printf '>> pg-image: %s\n' "$*"; }
warn() { printf '!! pg-image: %s\n' "$*" >&2; }

# The pin is the default in the compose file: one source of truth.
# shellcheck disable=SC2016 # the ${...} is compose text to match, not an expansion
pinned=$(sed -n 's/^[[:space:]]*image:[[:space:]]*\${VORNIK_PG_IMAGE:-\([^}]*\)}.*/\1/p' "$compose_file" | sed -n 1p) # sed reads all its input: no SIGPIPE under pipefail
if [ -z "$pinned" ]; then
	warn "no pinned Postgres image in $compose_file; skipped"
	exit 0
fi

psql_su() { # psql_su <db> <sql>: as the container's superuser, one value per line
	# Until the refresh, Postgres warns about the collation mismatch on every
	# connection, during startup, so client_min_messages cannot silence it.
	# Those three lines are dropped; every other message is kept.
	local errf rc
	errf=$(mktemp)
	"$podman_bin" exec "$container" \
		psql -U "$pg_user" -d "$1" -v ON_ERROR_STOP=1 -AtXq -c "$2" 2>"$errf"
	rc=$?
	grep -vE 'has a collation version mismatch$|^DETAIL:  The database was created using collation version|^HINT:  Rebuild all objects in this database' "$errf" >&2
	rm -f "$errf"
	return $rc
}

# 1. Resolve.
running=$("$podman_bin" inspect "$container" --format '{{.Image}}' 2>/dev/null)
if [ -z "$running" ]; then
	warn "container $container is not there; skipped (the updater's preflight requires it running)"
	exit 0
fi
want=$("$podman_bin" image inspect "$pinned" --format '{{.Id}}' 2>/dev/null)
if [ -z "$want" ]; then
	if ! "$podman_bin" pull -q "$pinned" >/dev/null 2>&1; then
		warn "cannot pull $pinned (offline?): the database stays on its current image; vornikctl doctor keeps reporting it"
		exit 0
	fi
	want=$("$podman_bin" image inspect "$pinned" --format '{{.Id}}' 2>/dev/null)
fi

# from_env_file prints a value the install's .env sets, without its quotes.
from_env_file() {
	sed -n "s/^[[:space:]]*\(export[[:space:]][[:space:]]*\)\{0,1\}$1[[:space:]]*=[[:space:]]*//p" "$compose_dir/.env" 2>/dev/null |
		sed -e '$!d' -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'\$/\1/"
}
taken=() # the names taken from the container
take() { # take <name> <value>: unless the install sets it
	[ -n "$2" ] || return 0
	[ -z "${!1:-}" ] || return 0
	[ -z "$(from_env_file "$1")" ] || return 0
	export "$1=$2"
	taken+=("$1")
}
take_from_container() {
	local line published
	while IFS= read -r line; do
		case "$line" in
		POSTGRES_PASSWORD=* | POSTGRES_USER=* | POSTGRES_DB=*) take "${line%%=*}" "${line#*=}" ;;
		esac
	done < <("$podman_bin" inspect "$container" --format '{{range .Config.Env}}{{println .}}{{end}}' 2>/dev/null)
	published=$("$podman_bin" port "$container" 5432/tcp 2>/dev/null | sed -n 1p)
	[ -n "$published" ] || return 0
	keep_address POSTGRES_BIND "${published%:*}"
	keep_address POSTGRES_PORT "${published##*:}"
}
# keep_address: a new image must not move the database, so the address it is
# published on wins. Installers before #1690 left the default port in .env.
keep_address() {
	local set_to
	set_to=$(from_env_file "$1")
	if [ -n "$set_to" ] && [ "$set_to" != "$2" ]; then
		warn "$compose_dir/.env says $1=$set_to, but $container uses $2. The database stays on $2; the file is not changed, so correct it"
	fi
	export "$1=$2"
	taken+=("$1")
}
# explain prints the end of compose's output without the password.
explain() {
	local out=$1 secret
	for secret in "${POSTGRES_PASSWORD:-}" "$(from_env_file POSTGRES_PASSWORD)"; do
		[ -z "$secret" ] || out=${out//"$secret"/***}
	done
	printf '%s\n' "$out" | sed -e 's/\(POSTGRES_PASSWORD[=:]\)[^ ]*/\1***/g' -e 's/^/   /' | tail -n 12 >&2
}
compose_pg() { # compose_pg <image> <arguments>: its output is kept in compose_out
	local image=$1
	shift
	compose_out=$(cd "$compose_dir" && VORNIK_PG_IMAGE="$image" "$podman_bin" compose -f deps.compose.yaml "$@" 2>&1)
}
# data_is_where_compose_looks: a recreate attaches the volume the compose file
# names and reads its PGDATA folder. Data anywhere else would be left behind,
# and the database would come up empty.
data_is_where_compose_looks() {
	local volume mounted folder pgdata
	volume=$(sed -n 's/^[[:space:]][[:space:]]*name:[[:space:]]*\([^[:space:]#]*\).*/\1/p' "$compose_file" | sed -n 1p)
	mounted=$("$podman_bin" inspect "$container" --format '{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{if .Name}}{{.Name}}{{else}}{{.Source}}{{end}}{{end}}{{end}}' 2>/dev/null)
	if [ "$mounted" != "$volume" ]; then
		warn "$container keeps its data in '$mounted', and $compose_file would start it on '$volume', without that data"
		return 1
	fi
	folder=$(sed -n 's/^[[:space:]][[:space:]]*PGDATA:[[:space:]]*\([^[:space:]#]*\).*/\1/p' "$compose_file" | sed -n 1p)
	pgdata=$("$podman_bin" inspect "$container" --format '{{range .Config.Env}}{{println .}}{{end}}' 2>/dev/null | sed -n 's/^PGDATA=//p')
	if [ "$pgdata" != "$folder" ]; then
		warn "$container keeps its data in the folder '$pgdata' (PGDATA), and $compose_file would start it on '$folder', without that data"
		return 1
	fi
}
if [ "$running" != "$want" ]; then
	take_from_container
fi

if [ "$check" = 1 ]; then
	[ "$running" != "$want" ] || exit 0
	data_is_where_compose_looks || exit 12
	if ! compose_pg "$pinned" config; then
		warn "podman compose cannot read $compose_file:"
		explain "$compose_out"
		warn "set what it names in $compose_dir/.env, then run the updater again"
		exit 12
	fi
	say "ready to move $container to $pinned"
	exit 0
fi

mismatch_sql="SELECT datname FROM pg_database WHERE datallowconn AND datcollversion IS NOT NULL AND datcollversion IS DISTINCT FROM pg_database_collation_actual_version(oid) ORDER BY 1"
if [ "$running" = "$want" ]; then
	# Already on the pin. A rebuild that failed part-way (exit 11) leaves
	# databases flagged: continue it here, without recreating anything
	# (code review 73e9 F1).
	still=$(psql_su postgres "$mismatch_sql") || {
		warn "on the pinned image, but the collation versions could not be checked; run the updater again (vornikctl doctor reports them)"
		exit 11
	}
	if [ -z "$still" ]; then
		say "already on the pinned image"
		exit 0
	fi
	say "on the pinned image, with collation versions still to rebuild in: $(echo "$still" | tr '\n' ' ')"
	prev="(the pg_image_previous_tag an earlier backup's STATE.txt records)"
	recreated=0
else
	data_is_where_compose_looks || exit 10
	# 2. Keep the old image.
	stamp=$(date -u +%Y%m%dT%H%M%SZ)
	prev="localhost/vornik-postgres-previous:$stamp"
	"$podman_bin" tag "$running" "$prev" >/dev/null 2>&1 || true
	printf 'pg_image_previous=%s\npg_image_previous_tag=%s\n' "$running" "$prev" >>"$backup_dir/STATE.txt"
	recreated=1
fi

rollback_cmd="cd $(printf %q "$compose_dir") && VORNIK_PG_IMAGE=$prev podman compose -f deps.compose.yaml up -d --no-deps --force-recreate postgres"
if [ "${#taken[@]}" -gt 0 ]; then
	# The rollback may have to run when the container, and its values, are gone.
	values="$backup_dir/postgres.env"
	(
		umask 077
		for name in "${taken[@]}"; do printf 'export %s=%q\n' "$name" "${!name}"; done >"$values"
	)
	rollback_cmd=". $(printf %q "$values") && $rollback_cmd"
	say "taken from $container: ${taken[*]}"
fi
runs() { [ "$("$podman_bin" inspect "$container" --format '{{.Image}}' 2>/dev/null)" = "$1" ]; }
recreate() { # recreate <image> <its id>
	local aside
	if compose_pg "$1" up -d --no-deps --force-recreate postgres && ! runs "$2"; then
		# podman-compose replaces only a container its own project created. It
		# starts any other one again, unchanged, and reports success (#1689).
		# That one is set aside, and comes back if compose cannot create its own.
		say "$container was not created by this compose project; replacing it"
		aside="$container-before-$stamp"
		trap '' INT TERM # an interrupt must not leave the database stopped
		if "$podman_bin" stop -t 60 "$container" >/dev/null 2>&1 && "$podman_bin" rename "$container" "$aside" >/dev/null 2>&1; then
			if compose_pg "$1" up -d --no-deps --force-recreate postgres && runs "$2" && wait_ready; then
				trap - INT TERM
				"$podman_bin" rm "$aside" >/dev/null 2>&1 || warn "could not remove the old container $aside; it is stopped"
				return 0
			fi
			"$podman_bin" rm -f "$container" >/dev/null 2>&1
			if ! "$podman_bin" rename "$aside" "$container" >/dev/null 2>&1; then
				warn "NO DATABASE IS RUNNING. The data is safe. Run: podman rm -f $container; podman rename $aside $container && podman start $container"
				explain "$compose_out"
				exit 10
			fi
		fi
		"$podman_bin" start "$container" >/dev/null 2>&1 || warn "NO DATABASE IS RUNNING. The data is safe. Run: podman start $container"
		trap - INT TERM
	fi
	runs "$2" && return 0
	warn "$container does not run $1; podman compose said:"
	explain "$compose_out"
	return 1
}
wait_ready() { # up to 10 minutes: crash recovery of a large database takes time
	for _ in $(seq 1 300); do
		"$podman_bin" exec "$container" pg_isready -U "$pg_user" >/dev/null 2>&1 && return 0
		sleep 2
	done
	return 1
}
fail_before_rebuild() {
	warn "$1; going back to the old image"
	if recreate "$prev" "$running" && wait_ready; then
		warn "the old image is running again; the data is unchanged"
	else
		warn "could not go back by itself; run: $rollback_cmd"
	fi
	exit 10
}

# 3. Recreate only postgres.
if [ "$recreated" = 1 ]; then
	say "recreating $container on $pinned (was ${running:0:12})"
	recreate "$pinned" "$want" || fail_before_rebuild "recreating $container on the pinned image failed"
	wait_ready || fail_before_rebuild "$container did not become ready on the pinned image within 10 minutes (crash recovery of a large database can take longer; check its log)"
fi

# 4. Rebuild what the collation change affects.
if ! dbs=$(psql_su postgres "$mismatch_sql"); then
	[ "$recreated" = 1 ] && fail_before_rebuild "listing databases on the new image failed"
	warn "listing the databases to rebuild failed; run the updater again"
	exit 11
fi
indexes_sql="SELECT format('%I.%I', n.nspname, c.relname)
  FROM pg_index i
  JOIN pg_class c ON c.oid = i.indexrelid
  JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname !~ '^pg_toast'
   AND EXISTS (SELECT 1 FROM unnest(i.indcollation::oid[]) AS k(coll)
                 JOIN pg_collation co ON co.oid = k.coll
                WHERE co.collprovider IN ('c','d')
                  AND COALESCE(NULLIF(co.collcollate, ''), (SELECT datcollate FROM pg_database WHERE datname = current_database())) NOT IN ('C','POSIX'))
 ORDER BY 1"
while IFS= read -r db; do
	[ -n "$db" ] || continue
	n=0
	idxs=$(psql_su "$db" "$indexes_sql") || {
		warn "listing the indexes of $db failed; $db stays flagged; run the updater again"
		exit 11
	}
	while IFS= read -r idx; do
		[ -n "$idx" ] || continue
		if ! psql_su "$db" "REINDEX INDEX $idx" >/dev/null; then
			warn "REINDEX of $idx in $db failed; $db keeps its old collation version and stays flagged"
			warn "roll forward: fix the cause and run the updater again (it continues with what is still mismatched)"
			warn "or go back: VORNIK_PG_IMAGE=$prev, then run this step again to rebuild under the old order"
			exit 11
		fi
		n=$((n + 1))
	done <<<"$idxs"
	# A double quote in a database name is doubled, so the name stays one
	# identifier (code review 73e9 F3).
	psql_su postgres "ALTER DATABASE \"${db//\"/\"\"}\" REFRESH COLLATION VERSION" >/dev/null || {
		warn "refreshing the collation version of $db failed after its rebuild; run the updater again"
		exit 11
	}
	say "$db: $n index(es) rebuilt; collation version refreshed"
done <<<"$dbs"
# template0 usually records no version (NULL): refreshing it then is an
# error ("invalid collation version change"), so only a recorded, moved
# version is refreshed (measured on pgvector 0.8.0-pg16 -> the pin).
t0=$(psql_su postgres "SELECT 1 FROM pg_database WHERE datname = 'template0' AND datcollversion IS NOT NULL AND datcollversion IS DISTINCT FROM pg_database_collation_actual_version(oid)") ||
	warn "checking template0's collation version failed; it was not refreshed"
[ -z "$t0" ] || psql_su postgres "ALTER DATABASE template0 REFRESH COLLATION VERSION" >/dev/null ||
	warn "refreshing template0's collation version failed; a database created from it later starts flagged (vornikctl doctor shows it)"

# 5. The extension.
alldbs=$(psql_su postgres "SELECT datname FROM pg_database WHERE datallowconn ORDER BY 1") || {
	warn "listing databases for the vector extension update failed; run ALTER EXTENSION vector UPDATE by hand where it is installed"
	alldbs=""
}
while IFS= read -r db; do
	[ -n "$db" ] || continue
	if [ -n "$(psql_su "$db" "SELECT 1 FROM pg_extension WHERE extname = 'vector'")" ]; then
		psql_su "$db" "ALTER EXTENSION vector UPDATE" >/dev/null || warn "ALTER EXTENSION vector UPDATE failed in $db (the old version keeps working)"
	fi
done <<<"$alldbs"
say "done: $container runs $pinned"
exit 0
