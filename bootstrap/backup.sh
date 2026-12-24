#!/usr/bin/env bash
# Nightly backup script for minirail
# Run by minirail-backup.timer (installed by vps-setup.sh), as the minirail user.
# Settings come from /etc/minirail/backup.env (root-owned 0600, loaded by
# systemd), so the minirail user cannot change them.
# BACKUP_AGE_RECIPIENT encrypts every archive with age.
# BACKUP_SYNC_COMMAND copies backups off the box and needs the recipient.

set -euo pipefail

BACKUP_DIR="${BACKUP_DIR:-/opt/minirail/backups}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-7}"
BACKUP_SYNC_COMMAND="${BACKUP_SYNC_COMMAND:-}"
BACKUP_AGE_RECIPIENT="${BACKUP_AGE_RECIPIENT:-}"
TIMESTAMP=$(date +%Y%m%d-%H%M%S)
# Plaintext is written here, a sibling of BACKUP_DIR, so a sync of BACKUP_DIR never sees it.
STAGING_DIR=""
FAILED_DUMPS=""

main() {
    require_encryption_for_sync
    echo "🔄 Starting backup: $TIMESTAMP"

    umask 077
    mkdir -p "$BACKUP_DIR"
    rm -rf "$(dirname "$BACKUP_DIR")"/.backup-staging.*
    STAGING_DIR="$(mktemp -d "$(dirname "$BACKUP_DIR")/.backup-staging.XXXXXX")"
    trap 'rm -rf "$STAGING_DIR"' EXIT
    
    backup_postgres
    backup_caddy_data
    backup_env
    backup_app_data
    publish_archives
    if [[ -z "$FAILED_DUMPS" ]]; then
        cleanup_old_backups
    fi

    if [[ -n "$BACKUP_SYNC_COMMAND" ]]; then
        sync_to_remote
    fi

    if [[ -n "$FAILED_DUMPS" ]]; then
        echo "❌ Backup incomplete, no dump of:$FAILED_DUMPS. Old backups are kept until this is fixed." >&2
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

publish_archives() {
    local plain_file
    for plain_file in "$STAGING_DIR"/*.gz; do
        [[ -f "$plain_file" ]] || continue
        if [[ -n "$BACKUP_AGE_RECIPIENT" ]]; then
            age -r "$BACKUP_AGE_RECIPIENT" -o "$BACKUP_DIR/$(basename "$plain_file").age" "$plain_file"
        else
            mv "$plain_file" "$BACKUP_DIR/"
        fi
    done
}

backup_postgres() {
    echo "📦 Backing up PostgreSQL..."

    local app_containers container image_env backup_file
    app_containers="$(docker ps -a --filter label=minirail.managed=true --format '{{.Names}}')"
    for container in minirail-postgres $app_containers; do
        if [[ "$container" != minirail-postgres ]]; then
            [[ "$container" != *-pending ]] || continue # left by an interrupted deploy, never started
            if ! image_env="$(image_env_of "$container")"; then
                FAILED_DUMPS+=" $container"
                continue
            fi
            grep -q '^PGDATA=' <<<"$image_env" || continue
        fi

        backup_file="$STAGING_DIR/$container-$TIMESTAMP.sql.gz"
        if docker exec "$container" sh -c 'pg_dumpall --clean --if-exists -U "${POSTGRES_USER:-postgres}"' | gzip > "$backup_file"; then
            echo "   $container: $(du -h "$backup_file" | cut -f1)"
        else
            rm -f "$backup_file"
            FAILED_DUMPS+=" $container"
            echo "❌ $container was not backed up. Is it running?" >&2
        fi
    done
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
    
    find "$BACKUP_DIR" -name "*.sql.gz" -mtime "+$BACKUP_RETENTION_DAYS" -delete
    find "$BACKUP_DIR" -name "*.tar.gz" -mtime "+$BACKUP_RETENTION_DAYS" -delete
    find "$BACKUP_DIR" -name "*.age" -mtime "+$BACKUP_RETENTION_DAYS" -delete
    
    echo "   Cleanup complete"
}

# BACKUP_SYNC_COMMAND is any shell command that copies "$BACKUP_DIR" off
# this box (rclone, rsync, restic, ...). It sees BACKUP_DIR and TIMESTAMP.
sync_to_remote() {
    local leftover
    leftover="$(find "$BACKUP_DIR" -type f \( -name '*.gz' -o -name '*.sql' -o -name '*.tar' \) -print -quit)"
    if [[ -n "$leftover" ]]; then
        echo "Refusing off-box sync: plaintext archive in $BACKUP_DIR ($leftover). Encrypt or remove it." >&2
        exit 1
    fi
    echo "☁️  Running BACKUP_SYNC_COMMAND..."
    BACKUP_DIR="$BACKUP_DIR" TIMESTAMP="$TIMESTAMP" bash -c "$BACKUP_SYNC_COMMAND"
    echo "   Remote sync complete"
}

main "$@"
