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
ps) printf '%s\n' minirail-shop-web minirail-db-worker minirail-db-worker-pending ;;
inspect) echo "image-of-${*: -1}" ;;
image) [[ "${*: -1}" == image-of-minirail-db-* ]] && echo PGDATA=/var/lib/postgresql/data; echo PATH=/bin ;;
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

sed '/^main "\$@"$/d' "$root/bootstrap/backup.sh" > "$work/backup_functions"
run_backup() (
    source "$work/backup_functions"
    BACKUP_DIR="$work/backups"
    backup_caddy_data() { :; }
    backup_env() { :; }
    backup_app_data() { :; }
    main
)
backup_names() { ls "$work/backups" | sed -E 's/-[0-9]{8}-[0-9]{6}//' | sort | tr '\n' ' '; }

touch -t 202001010000 "$work/backups/minirail-db-worker-20200101-000000.sql.gz"
if STOPPED=minirail-db-worker run_backup > "$work/out" 2>&1; then
    fail "a stopped database did not fail the backup"
fi
grep -q 'no dump of: minirail-db-worker\.' "$work/out" || fail "the stopped database is not named: $(cat "$work/out")"
[[ "$(backup_names)" == "minirail-db-worker.sql.gz minirail-postgres.sql.gz " ]] \
    || fail "wanted the platform dump and the old dump, got: $(backup_names)"

rm "$work/backups/"minirail-postgres-*
run_backup > "$work/out" 2>&1 || fail "backup failed: $(cat "$work/out")"
[[ "$(backup_names)" == "minirail-db-worker.sql.gz minirail-postgres.sql.gz " ]] \
    || fail "wanted one fresh dump per database and no expired one, got: $(backup_names)"
dump="$(ls "$work/backups/"minirail-db-worker-*)"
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

if command -v age >/dev/null 2>&1 && command -v age-keygen >/dev/null 2>&1; then
    age-keygen -o "$work/key" 2>/dev/null
    age -r "$(age-keygen -y "$work/key")" -o "$dump.age" "$dump"
    expect_refusal "BACKUP_AGE_IDENTITY" minirail-db-worker "$dump.age"
    BACKUP_AGE_IDENTITY="$work/key" restore minirail-db-worker "$dump.age" || fail "encrypted restore failed: $(cat "$work/out")"
    [[ "$(cat "$work/restored.sql")" == "$expected" ]] || fail "encrypted restore sent other SQL"
else
    echo "age is not installed: encrypted restore not tested"
fi

echo "backup checks passed"
