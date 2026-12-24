#!/usr/bin/env bash
# Nightly backup script for minirail
# Run by minirail-backup.timer (installed by vps-setup.sh), as the minirail user.
# Settings come from /etc/minirail/backup.env (root-owned 0600, loaded by
# systemd), so the minirail user cannot change them.
# BACKUP_AGE_RECIPIENT encrypts every archive with age.
# BACKUP_SYNC_COMMAND copies backups off the box and needs the recipient. It runs
# twice: before the app dumps, which can use up the service's time, and at the end.
# BACKUP_SYNC_TIMEOUT (1h) limits the time of each of these two runs.
# BACKUP_DUMP_TIMEOUT (30m) limits the time of each database dump.
# BACKUP_APP_DUMP_MAX_MB (2048) limits the compressed size of each app's dump.

set -euo pipefail

BACKUP_DIR="${BACKUP_DIR:-/opt/minirail/backups}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-7}"
BACKUP_SYNC_COMMAND="${BACKUP_SYNC_COMMAND:-}"
BACKUP_SYNC_TIMEOUT="${BACKUP_SYNC_TIMEOUT:-1h}"
BACKUP_AGE_RECIPIENT="${BACKUP_AGE_RECIPIENT:-}"
BACKUP_DUMP_TIMEOUT="${BACKUP_DUMP_TIMEOUT:-30m}"
BACKUP_APP_DUMP_MAX_MB="${BACKUP_APP_DUMP_MAX_MB:-2048}"
TIMESTAMP=$(date +%Y%m%d-%H%M%S)
# Plaintext is written here, a sibling of BACKUP_DIR, so a sync of BACKUP_DIR never sees it.
STAGING_DIR=""
FAILED_DUMPS=""
OTHER_FAILURE=""

main() {
    require_encryption_for_sync
    echo "🔄 Starting backup: $TIMESTAMP"

    umask 077
    mkdir -p "$BACKUP_DIR"
    rm -rf "$(dirname "$BACKUP_DIR")"/.backup-staging.*
    STAGING_DIR="$(mktemp -d "$(dirname "$BACKUP_DIR")/.backup-staging.XXXXXX")"
    trap 'rm -rf "$STAGING_DIR"' EXIT
    
    echo "📦 Backing up PostgreSQL..."
    dump_database minirail-postgres unlimited
    backup_caddy_data
    backup_env
    backup_app_data
    publish_archives
    encrypt_old_archives || OTHER_FAILURE=1
    sync_to_remote || OTHER_FAILURE=1
    backup_app_databases
    cleanup_old_backups
    sync_to_remote || OTHER_FAILURE=1

    if [[ -n "$FAILED_DUMPS" ]]; then
        echo "❌ Backup incomplete, no dump of:$FAILED_DUMPS. Their old dumps are kept until this is fixed." >&2
    fi
    if [[ -n "$FAILED_DUMPS$OTHER_FAILURE" ]]; then
        exit 1
    fi

    echo "✅ Backup complete: $TIMESTAMP"
}

require_encryption_for_sync() {
    if [[ -n "$BACKUP_SYNC_COMMAND" && -z "$BACKUP_AGE_RECIPIENT" ]]; then
        echo "Refusing off-box sync: set BACKUP_AGE_RECIPIENT so archives are encrypted." >&2
        exit 1
    fi
    if [[ -n "$BACKUP_AGE_RECIPIENT" ]] && ! command -v age >/dev/null 2>&1; then
        echo "BACKUP_AGE_RECIPIENT is set but age is not installed." >&2
        exit 1
    fi
}

# Archives are finished in STAGING_DIR and then moved, so BACKUP_DIR never holds a partial one.
publish_archives() {
    local archive
    for archive in "$STAGING_DIR"/*.gz; do
        [[ -f "$archive" ]] || continue
        if [[ -n "$BACKUP_AGE_RECIPIENT" ]]; then
            age -r "$BACKUP_AGE_RECIPIENT" -o "$archive.age" "$archive" || return
            rm "$archive" || return
            archive+=".age"
        fi
        mv "$archive" "$BACKUP_DIR/" || return
    done
}

# Plaintext from before the key was set would block every sync, and a failing
# database keeps its old dump for as long as it fails.
encrypt_old_archives() {
    [[ -n "$BACKUP_AGE_RECIPIENT" ]] || return 0

    local plaintext encrypted
    for plaintext in "$BACKUP_DIR"/*.sql.gz "$BACKUP_DIR"/*.tar.gz; do
        [[ -f "$plaintext" ]] || continue
        encrypted="$STAGING_DIR/$(basename "$plaintext").age"
        # The old date stays, because cleanup_old_backups goes by it.
        if ! { age -r "$BACKUP_AGE_RECIPIENT" -o "$encrypted" "$plaintext" \
            && touch -r "$plaintext" "$encrypted" \
            && mv "$encrypted" "$BACKUP_DIR/" \
            && rm "$plaintext"; }; then
            echo "❌ $plaintext could not be encrypted, so it stays as it is." >&2
            return 1
        fi
    done
}

backup_app_databases() {
    echo "📦 Backing up app databases..."

    local app_containers container image_env
    app_containers="$(docker ps -a --filter label=minirail.managed=true --format '{{.Names}}')"
    for container in $app_containers; do
        [[ "$container" != *-pending ]] || continue # left by an interrupted deploy, never started
        if ! image_env="$(image_env_of "$container")"; then
            FAILED_DUMPS+=" $container"
            continue
        fi
        grep -q '^PGDATA=' <<<"$image_env" || continue
        dump_database "$container" "$((BACKUP_APP_DUMP_MAX_MB * 1024))"
    done
}

# Dumps and publishes one database server. A failure is recorded and the run goes on,
# so one broken database cannot stop the backup of the others.
dump_database() {
    local container="$1" max_size_kb="$2"
    local archive_name="${container#minirail-}-$TIMESTAMP.sql.gz"

    # An app controls its container, so the limits that count are set out here. The
    # inner timeout ends the dump in the container, which outlives a killed docker exec.
    if (
        ulimit -f "$max_size_kb" && timeout -k 10 "$BACKUP_DUMP_TIMEOUT" docker exec "$container" \
            sh -c 'exec timeout "$1" pg_dumpall --clean --if-exists -U "${POSTGRES_USER:-postgres}"' _ "$BACKUP_DUMP_TIMEOUT" \
            | gzip > "$STAGING_DIR/$archive_name"
    ) && publish_archives; then
        echo "   $container: $(du -h "$BACKUP_DIR/$archive_name"* | cut -f1)"
    else
        rm -f "$STAGING_DIR/$archive_name"*
        FAILED_DUMPS+=" $container"
        echo "❌ $container was not backed up: stopped, failing, slower than $BACKUP_DUMP_TIMEOUT or too big." >&2
    fi
}

image_env_of() {
    local image_id
    image_id="$(docker inspect -f '{{.Image}}' "$1")" || return
    docker image inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$image_id"
}

backup_caddy_data() {
    echo "📦 Backing up Caddy data (certificates, ACME account)..."

    local backup_file="caddy-data-$TIMESTAMP.tar.gz"
    local caddy_image
    caddy_image="$(docker inspect -f '{{.Config.Image}}' minirail-caddy)"

    # Caddy's files are root-owned and private, so tar runs as root in the
    # container and hands the archive back to the invoking user.
    docker run --rm --volumes-from minirail-caddy:ro -v "$STAGING_DIR:/backup" \
        "$caddy_image" sh -c 'tar czf "/backup/$1" -C /data . && chown "$2" "/backup/$1"' \
        _ "$backup_file" "$(id -u):$(id -g)"
    echo "   Caddy data backup: $(du -h "$STAGING_DIR/$backup_file" | cut -f1)"
}

backup_env() {
    echo "📦 Backing up .env and Postgres password..."

    local backup_file="$STAGING_DIR/env-$TIMESTAMP.tar.gz"

    tar czf "$backup_file" -C /opt/minirail .env postgres-password.txt
    echo "   Env backup: $(du -h "$backup_file" | cut -f1) → $backup_file"
}

backup_app_data() {
    echo "📦 Backing up app data..."
    
    local backup_file="$STAGING_DIR/app-data-$TIMESTAMP.tar.gz"
    
    if [[ -d /opt/minirail/data ]]; then
        tar czf "$backup_file" -C /opt/minirail data
        local size=$(du -h "$backup_file" | cut -f1)
        echo "   App data backup: $size → $backup_file"
    else
        echo "   No app data to backup"
    fi
}

cleanup_old_backups() {
    echo "🧹 Cleaning up old backups (retention: $BACKUP_RETENTION_DAYS days)..."
    
    local container
    local expired=(-mtime "+$BACKUP_RETENTION_DAYS")
    for container in $FAILED_DUMPS; do
        expired+=(! -name "${container#minirail-}-????????-??????.sql.gz*")
    done
    find "$BACKUP_DIR" \( -name "*.sql.gz" -o -name "*.tar.gz" -o -name "*.age" \) "${expired[@]}" -delete
    
    echo "   Cleanup complete"
}

# BACKUP_SYNC_COMMAND is any shell command that copies "$BACKUP_DIR" off
# this box (rclone, rsync, restic, ...). It sees BACKUP_DIR and TIMESTAMP.
sync_to_remote() {
    [[ -n "$BACKUP_SYNC_COMMAND" ]] || return 0

    local leftover
    leftover="$(find "$BACKUP_DIR" -type f \( -name '*.gz' -o -name '*.sql' -o -name '*.tar' \) -print -quit)"
    if [[ -n "$leftover" ]]; then
        echo "Refusing off-box sync: plaintext archive in $BACKUP_DIR ($leftover). Encrypt or remove it." >&2
        return 1
    fi
    echo "☁️  Running BACKUP_SYNC_COMMAND..."
    if ! BACKUP_DIR="$BACKUP_DIR" TIMESTAMP="$TIMESTAMP" \
        timeout -k 10 "$BACKUP_SYNC_TIMEOUT" bash -c "$BACKUP_SYNC_COMMAND"; then
        echo "❌ Off-box sync failed or took longer than $BACKUP_SYNC_TIMEOUT." >&2
        return 1
    fi
    echo "   Remote sync complete"
}

main "$@"
