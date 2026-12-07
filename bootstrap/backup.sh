#!/usr/bin/env bash
# Nightly backup script for minirail
# Run as cron: 0 2 * * * /opt/minirail/bin/backup.sh

set -euo pipefail

BACKUP_DIR="${BACKUP_DIR:-/opt/minirail/backups}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-7}"
REMOTE_BACKUP_ENABLED="${REMOTE_BACKUP_ENABLED:-false}"
S3_BUCKET="${S3_BUCKET:-}"
TIMESTAMP=$(date +%Y%m%d-%H%M%S)

main() {
    echo "🔄 Starting backup: $TIMESTAMP"
    
    mkdir -p "$BACKUP_DIR"
    
    backup_postgres
    backup_volumes
    backup_app_data
    cleanup_old_backups
    
    if [[ "$REMOTE_BACKUP_ENABLED" == "true" ]]; then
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

backup_volumes() {
    echo "📦 Backing up Docker volumes..."
    
    local backup_file="$BACKUP_DIR/volumes-$TIMESTAMP.tar.gz"
    
    if [[ -d /var/lib/minirail/volumes ]]; then
        tar czf "$backup_file" -C /var/lib/minirail volumes
        local size=$(du -h "$backup_file" | cut -f1)
        echo "   Volumes backup: $size → $backup_file"
    else
        echo "   No volumes to backup"
    fi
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

sync_to_remote() {
    if [[ -z "$S3_BUCKET" ]]; then
        echo "⚠️  S3_BUCKET not set, skipping remote sync"
        return
    fi
    
    echo "☁️  Syncing to S3: $S3_BUCKET..."
    
    if ! command -v aws &>/dev/null; then
        echo "   ⚠️  AWS CLI not installed, skipping remote sync"
        return
    fi
    
    aws s3 sync "$BACKUP_DIR" "s3://$S3_BUCKET/minirail-backups/" \
        --exclude "*" \
        --include "postgres-$TIMESTAMP.sql.gz" \
        --include "volumes-$TIMESTAMP.tar.gz" \
        --include "app-data-$TIMESTAMP.tar.gz"
    
    echo "   Remote sync complete"
}

main "$@"
