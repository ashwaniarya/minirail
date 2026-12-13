#!/usr/bin/env bash
# Nightly backup script for minirail
# Run by minirail-backup.timer (installed by vps-setup.sh), as the minirail user.
# Set BACKUP_SYNC_COMMAND in /opt/minirail/.env to copy backups off the box.

set -euo pipefail

BACKUP_DIR="${BACKUP_DIR:-/opt/minirail/backups}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-7}"
BACKUP_SYNC_COMMAND="${BACKUP_SYNC_COMMAND:-}"
TIMESTAMP=$(date +%Y%m%d-%H%M%S)

main() {
    echo "🔄 Starting backup: $TIMESTAMP"
    
    umask 077
    mkdir -p "$BACKUP_DIR"
    
    backup_postgres
    backup_caddy_data
    backup_env
    backup_app_data
    cleanup_old_backups
    
    if [[ -n "$BACKUP_SYNC_COMMAND" ]]; then
        sync_to_remote
    fi
    
    echo "✅ Backup complete: $TIMESTAMP"
}

backup_postgres() {
    echo "📦 Backing up PostgreSQL..."
    
    local backup_file="$BACKUP_DIR/postgres-$TIMESTAMP.sql.gz"
    
    docker exec minirail-postgres pg_dumpall -U postgres | gzip > "$backup_file"
    
    local size=$(du -h "$backup_file" | cut -f1)
    echo "   PostgreSQL backup: $size → $backup_file"
}

backup_caddy_data() {
    echo "📦 Backing up Caddy data (certificates, ACME account)..."

    local backup_file="caddy-data-$TIMESTAMP.tar.gz"
    local caddy_image
    caddy_image="$(docker inspect -f '{{.Config.Image}}' minirail-caddy)"

    # Caddy's files are root-owned and private, so tar runs as root in the
    # container and hands the archive back to the invoking user.
    docker run --rm --volumes-from minirail-caddy:ro -v "$BACKUP_DIR:/backup" \
        "$caddy_image" sh -c 'tar czf "/backup/$1" -C /data . && chown "$2" "/backup/$1"' \
        _ "$backup_file" "$(id -u):$(id -g)"
    echo "   Caddy data backup: $(du -h "$BACKUP_DIR/$backup_file" | cut -f1) → $BACKUP_DIR/$backup_file"
}

backup_env() {
    echo "📦 Backing up .env and Postgres password..."

    local backup_file="$BACKUP_DIR/env-$TIMESTAMP.tar.gz"

    tar czf "$backup_file" -C /opt/minirail .env postgres-password.txt
    echo "   Env backup: $(du -h "$backup_file" | cut -f1) → $backup_file"
}

backup_app_data() {
    echo "📦 Backing up app data..."
    
    local backup_file="$BACKUP_DIR/app-data-$TIMESTAMP.tar.gz"
    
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
    
    echo "   Cleanup complete"
}

# BACKUP_SYNC_COMMAND is any shell command that copies "$BACKUP_DIR" off
# this box (rclone, rsync, restic, ...). It sees BACKUP_DIR and TIMESTAMP.
sync_to_remote() {
    echo "☁️  Running BACKUP_SYNC_COMMAND..."
    BACKUP_DIR="$BACKUP_DIR" TIMESTAMP="$TIMESTAMP" bash -c "$BACKUP_SYNC_COMMAND"
    echo "   Remote sync complete"
}

main "$@"
