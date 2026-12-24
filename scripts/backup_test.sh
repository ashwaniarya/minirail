#!/usr/bin/env bash
# Runs backup.sh and restore.sh against stub docker, pg_dumpall and psql commands.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin" "$work/backups"
export PATH="$work/bin:$PATH" WORK="$work"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

# exec runs the container's command on this machine, so the stubs below answer it.
cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
case "$1" in
ps) printf '%s\n' minirail-shop-web minirail-bad-worker minirail-db-worker minirail-db-worker-pending ;;
inspect) echo "image-of-${*: -1}" ;;
image) [[ "${*: -1}" == *-worker* ]] && echo PGDATA=/var/lib/postgresql/data; echo PATH=/bin ;;
exec)
    shift
    [[ "$1" == -i ]] && shift
    export CONTAINER="$1"
    shift
    if [[ " ${STOPPED:-} " == *" $CONTAINER "* ]]; then
        echo "container $CONTAINER is not running" >&2
        exit 1
    fi
    [[ "$CONTAINER" == minirail-db-worker ]] && export POSTGRES_USER=owner
    if [[ "$CONTAINER" == minirail-bad-worker ]]; then
        ls "$WORK/backups" > "$WORK/published_before_apps"
        case "${BAD_DUMP:-}" in
        hanging) exec sleep 30 ;;
        oversized) exec head -c 3000000 /dev/urandom ;;
        failing) echo "half a dump"; exit 1 ;;
        esac
    fi
    exec "$@"
    ;;
esac
STUB
cat > "$work/bin/pg_dumpall" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "-- dump of $CONTAINER as ${*: -1}" \
    "DROP ROLE IF EXISTS ${*: -1};" "CREATE ROLE ${*: -1};" "ALTER ROLE ${*: -1} WITH SUPERUSER;" "CREATE ROLE shop;" \
    '\connect shop' "CREATE ROLE ${*: -1};" '-- PostgreSQL database cluster dump complete'
STUB
cat > "$work/bin/psql" <<'STUB'
#!/usr/bin/env bash
case "$*" in
*pg_stat_activity*) echo "${CLIENTS:-0}" ;;
*pg_database*) printf 'postgres\nshop\n' ;;
*"-d shop "*pg_class*) echo "${SHOP_TABLES:-0}" ;;
*pg_class*) echo 0 ;;
*) cat > "$WORK/restored.sql" ;;
esac
STUB
chmod +x "$work/bin/"*

# A separate process, because "if run_backup" would switch off set -e in a function.
sed '/^main "\$@"$/d' "$root/bootstrap/backup.sh" > "$work/backup.sh"
cat >> "$work/backup.sh" <<'STUB'
backup_caddy_data() { echo certificates | gzip > "$STAGING_DIR/caddy-data-$TIMESTAMP.tar.gz"; }
backup_env() { :; }
backup_app_data() { :; }
main
STUB
export BACKUP_DIR="$work/backups"
run_backup() { bash "$work/backup.sh" > "$work/out" 2>&1; }
old_and_new() { sed -E 's/-20200101-000000/ old/; s/-[0-9]{8}-[0-9]{6}/ new/; s/\.(sql|tar)\.gz//' | sort | paste -s -d , -; }
backups() { ls "$work/backups" | old_and_new; }
expect_backups() { [[ "$(backups)" == "$2" ]] || fail "$1: wanted '$2', got '$(backups)'. $(cat "$work/out")"; }
start_with_old_backups() {
    rm -f "$work/backups/"*
    touch -t 202001010000 "$work/backups/"{postgres,bad-worker,db-worker}-20200101-000000.sql.gz \
        "$work/backups/caddy-data-20200101-000000.tar.gz"
}

for bad_dump in hanging oversized failing; do
    start_with_old_backups
    if BAD_DUMP=$bad_dump BACKUP_DUMP_TIMEOUT=3 BACKUP_APP_DUMP_MAX_MB=1 run_backup; then
        fail "a $bad_dump dump did not fail the backup"
    fi
    grep -q 'no dump of: minirail-bad-worker\.' "$work/out" || fail "the $bad_dump database is not named: $(cat "$work/out")"
    expect_backups "$bad_dump dump" "bad-worker old,caddy-data new,db-worker new,postgres new"
    [[ "$(old_and_new < "$work/published_before_apps")" == *"caddy-data new"*"postgres new"* ]] \
        || fail "app dumps started before the platform archives were published"
    gunzip -c "$work/backups/"db-worker-* | grep -q 'cluster dump complete' || fail "$bad_dump dump damaged the next one"
done

start_with_old_backups
if STOPPED="minirail-postgres minirail-db-worker" run_backup; then
    fail "stopped databases did not fail the backup"
fi
grep -q 'no dump of: minirail-postgres minirail-db-worker\.' "$work/out" || fail "the stopped databases are not named: $(cat "$work/out")"
expect_backups "stopped databases" "bad-worker new,caddy-data new,db-worker old,postgres old"

start_with_old_backups
run_backup || fail "backup failed: $(cat "$work/out")"
expect_backups "healthy run" "bad-worker new,caddy-data new,db-worker new,postgres new"
dump="$(ls "$work/backups/"db-worker-*)"
gunzip -c "$dump" | grep -q 'dump of minirail-db-worker as owner' || fail "dump did not use the container's own superuser"

restore() { bash "$root/bootstrap/restore.sh" "$@" > "$work/out" 2>&1; }
expect_refusal() {
    local reason="$1"
    shift
    if restore "$@"; then
        fail "restore went ahead: $reason"
    fi
    grep -q "$reason" "$work/out" || fail "wanted '$reason', got: $(cat "$work/out")"
    [[ ! -e "$work/restored.sql" ]] || fail "refused restore still sent SQL: $reason"
}

SHOP_TABLES=3 expect_refusal "shop in minirail-db-worker is not empty" minirail-db-worker "$dump"
CLIENTS=2 expect_refusal "2 client(s) are connected" --force minirail-db-worker "$dump"
STOPPED=minirail-db-worker expect_refusal "Is it running" --force minirail-db-worker "$dump"
gunzip -c "$dump" | sed '$d' | gzip > "$work/cut.sql.gz"
expect_refusal "not a complete" --force minirail-db-worker "$work/cut.sql.gz"

restore minirail-db-worker "$dump" || fail "restore into an empty server failed: $(cat "$work/out")"
expected='-- dump of minirail-db-worker as owner
ALTER ROLE owner WITH SUPERUSER;
CREATE ROLE shop;
\connect shop
CREATE ROLE owner;
-- PostgreSQL database cluster dump complete'
[[ "$(cat "$work/restored.sql")" == "$expected" ]] || fail "unexpected SQL: $(cat "$work/restored.sql")"
rm "$work/restored.sql"
SHOP_TABLES=3 restore --force minirail-db-worker "$dump" || fail "--force was refused: $(cat "$work/out")"
rm "$work/restored.sql"

start_with_old_backups
mkdir "$work/broken"
printf '#!/bin/sh\necho half > "$4"\nexit 1\n' > "$work/broken/age"
chmod +x "$work/broken/age"
if PATH="$work/broken:$PATH" BACKUP_AGE_RECIPIENT=age1test run_backup; then
    fail "a failed encryption did not fail the backup"
fi
expect_backups "failed encryption" "bad-worker old,caddy-data old,db-worker old,postgres old"

if command -v age >/dev/null 2>&1 && command -v age-keygen >/dev/null 2>&1; then
    age-keygen -o "$work/key" 2>/dev/null
    BACKUP_AGE_RECIPIENT="$(age-keygen -y "$work/key")" run_backup || fail "encrypted backup failed: $(cat "$work/out")"
    expect_backups "encrypted run" "bad-worker new.age,caddy-data new.age,db-worker new.age,postgres new.age"
    dump="$(ls "$work/backups/"db-worker-*)"
    expect_refusal "BACKUP_AGE_IDENTITY" minirail-db-worker "$dump"
    BACKUP_AGE_IDENTITY="$work/key" restore minirail-db-worker "$dump" || fail "encrypted restore failed: $(cat "$work/out")"
    [[ "$(cat "$work/restored.sql")" == "$expected" ]] || fail "encrypted restore sent other SQL"
else
    echo "age is not installed: encrypted restore not tested"
fi

echo "backup checks passed"
