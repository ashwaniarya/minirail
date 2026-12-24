#!/usr/bin/env bash
# Load a dump made by backup.sh into a running Postgres container.
#
#   restore.sh [--force] <container> <dump.sql.gz | dump.sql.gz.age>
#
# An .age file needs BACKUP_AGE_IDENTITY=<path to the age key file>.
# --force restores over existing tables: databases in the dump are replaced.
# Stop the apps that use the database first. Roles and passwords, the
# superuser's included, become the ones in the dump.

set -euo pipefail

FORCE=""
CONTAINER=""
DUMP_FILE=""

main() {
    if [[ "${1:-}" == "--force" ]]; then
        FORCE=1
        shift
    fi
    if [[ $# -ne 2 || "$1" == -* ]]; then
        die "Usage: restore.sh [--force] <container> <dump.sql.gz | dump.sql.gz.age>"
    fi
    CONTAINER="$1"
    DUMP_FILE="$2"

    require_complete_dump
    require_no_other_clients
    if [[ -z "$FORCE" ]]; then
        require_empty_server
    fi

    echo "🔄 Restoring $DUMP_FILE into $CONTAINER..."
    if ! restorable_sql | docker exec -i "$CONTAINER" sh -c \
        'exec psql -X -q -v ON_ERROR_STOP=1 -U "${POSTGRES_USER:-postgres}" -d postgres' >/dev/null; then
        die "Restore stopped halfway, see the error above. Fix it, then run again with --force."
    fi
    echo "✅ Restored. Roles and passwords in $CONTAINER are now the ones in the dump."
}

die() {
    echo "$1" >&2
    exit 1
}

read_dump() {
    case "$DUMP_FILE" in
        *.age) age -d -i "${BACKUP_AGE_IDENTITY:?set it to the path of the age key file}" "$DUMP_FILE" | gunzip ;;
        *) gunzip -c "$DUMP_FILE" ;;
    esac
}

require_complete_dump() {
    local ending
    ending="$(read_dump | tail -n 10)" || die "Cannot read $DUMP_FILE."
    [[ "$ending" == *"PostgreSQL database cluster dump complete"* ]] \
        || die "$DUMP_FILE is not a complete pg_dumpall dump."
}

query() {
    docker exec "$CONTAINER" sh -c \
        'exec psql -X -At -v ON_ERROR_STOP=1 -U "${POSTGRES_USER:-postgres}" -d "$1" -c "$2"' _ "$1" "$2"
}

# A connected client would block the drop of its database halfway through the restore.
require_no_other_clients() {
    local client_count
    client_count="$(query postgres "SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()")" \
        || die "Cannot query $CONTAINER. Is it running?"
    [[ "$client_count" == 0 ]] || die "$client_count client(s) are connected to $CONTAINER. Stop the apps that use it first."
}

require_empty_server() {
    local databases database table_count
    databases="$(query postgres "SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate")" \
        || die "Cannot list the databases in $CONTAINER."
    while IFS= read -r database; do
        table_count="$(query "$database" "SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p', 'm', 'v', 'S', 'f') AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'" </dev/null)" \
            || die "Cannot check whether database $database is empty."
        [[ "$table_count" == 0 ]] || die "Database $database in $CONTAINER is not empty. Use --force to replace it."
    done <<<"$databases"
}

# The dump also drops and creates the superuser that runs the restore, which
# Postgres refuses. Those lines come before the first \connect; table data after it.
restorable_sql() {
    local superuser
    superuser="$(docker exec "$CONTAINER" sh -c 'echo "${POSTGRES_USER:-postgres}"')"
    [[ "$superuser" =~ ^[A-Za-z0-9_-]+$ ]] || die "Unsupported superuser name: $superuser"
    read_dump | LC_ALL=C sed -E "1,/^\\\\connect /{/^(DROP ROLE IF EXISTS|CREATE ROLE) \"?$superuser\"?;\$/d;}"
}

main "$@"
