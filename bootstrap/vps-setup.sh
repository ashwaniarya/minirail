#!/usr/bin/env bash
# Bootstrap one Ubuntu VPS for minirail.
#
# Caddy and Postgres run as containers on the Docker network "minirail".
# The minirail console runs on the host under systemd and talks to Caddy's
# admin API on a private address that app containers cannot reach.
#
# Usage, from a checkout of this repo:
#   sudo ./bootstrap/vps-setup.sh <domain> <acme-email>
#
# MINIRAIL_FIREWALL=iptables (default) opens 22, 80, and 443 with iptables.
# Oracle Ubuntu images should keep that default. ufw can stop those VMs
# from booting. MINIRAIL_FIREWALL=ufw is the explicit alternative.
# MINIRAIL_FIREWALL=none leaves the host firewall alone (cloud firewall).
#
# GO_SHA256 defaults to the published sha256 of go${GO_VERSION}.linux-<arch>
# .tar.gz (amd64 and arm64, from https://go.dev/dl/). Override it when you
# change GO_VERSION. The script fails before installing Go on a mismatch.
# SSH hardening (no root login, no passwords) only runs when the sudo
# invoking user has an authorized_keys file, so it cannot lock you out.
# Backup settings live in /etc/minirail/backup.env (root-owned, 0600, read
# by systemd, not writable by the minirail user): BACKUP_AGE_RECIPIENT
# encrypts archives with age; BACKUP_SYNC_COMMAND copies them off-box and
# is refused unless BACKUP_AGE_RECIPIENT is set.

set -euo pipefail

GO_VERSION=1.26.0
CADDY_ADMIN_IP="${CADDY_ADMIN_IP:-172.30.255.2}"
CADDY_ADMIN_SUBNET="${CADDY_ADMIN_SUBNET:-172.30.255.0/29}"
CADDY_NET_IP="${CADDY_NET_IP:-172.30.254.2}"
MINIRAIL_NET_SUBNET="${MINIRAIL_NET_SUBNET:-172.30.254.0/24}"
MINIRAIL_NET_IP_RANGE="${MINIRAIL_NET_IP_RANGE:-172.30.254.128/25}"
RULES_V4_FILE="${RULES_V4_FILE:-/etc/iptables/rules.v4}"
RULES_V6_FILE="${RULES_V6_FILE:-/etc/iptables/rules.v6}"
SSH_SOCKET_DROPIN_DIR="${SSH_SOCKET_DROPIN_DIR:-/etc/systemd/system/ssh.socket.d}"
MINIRAIL_PORT="${MINIRAIL_PORT:-8080}"
POSTGRES_HOST_PORT="${POSTGRES_PORT:-5432}"
MINIRAIL_USER="${MINIRAIL_USER:-minirail}"
MINIRAIL_FIREWALL="${MINIRAIL_FIREWALL:-iptables}"
SSH_PORT="${SSH_PORT:-22}"
APP_CPU_LIMIT="${APP_CPU_LIMIT:-1}"
MINIRAIL_ENV_FILE="${MINIRAIL_ENV_FILE:-/opt/minirail/.env}"
MINIRAIL_PASSWORD_FILE="${MINIRAIL_PASSWORD_FILE:-/opt/minirail/postgres-password.txt}"
MINIRAIL_PLATFORM_DIR="${MINIRAIL_PLATFORM_DIR:-/opt/minirail/platform}"
MINIRAIL_BACKUP_CONFIG="${MINIRAIL_BACKUP_CONFIG:-/etc/minirail/backup.env}"
DOCKER_KEY_FINGERPRINT=9DC858229FC7DD38854AE2D88D81803C0EBFCD88

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

main() {
    export DEBIAN_FRONTEND=noninteractive
    require_root
    require_args "$@"
    require_checkout
    detect_architecture
    update_system
    install_docker
    ensure_user
    setup_firewall
    harden_ssh
    configure_fail2ban
    enable_unattended_upgrades
    install_go
    prepare_dirs
    ensure_hosts_alias /etc/hosts postgres
    ensure_postgres_password
    write_env
    install_platform_files
    install_binary
    compose_up
    restrict_console_port
    block_tenant_metadata_access
    install_systemd
    install_backup_timer
    echo "Bootstrap finished."
    echo "Secrets are only in ${MINIRAIL_ENV_FILE} and ${MINIRAIL_PASSWORD_FILE}."
    echo "Dashboard: https://console.${DOMAIN}"
    echo "Also open TCP 80, TCP 443, and UDP 443 in the cloud firewall."
}

require_root() {
    if [[ "${EUID}" -ne 0 ]]; then
        echo "Run this script as root."
        exit 1
    fi
}

require_args() {
    DOMAIN="${1:-}"
    ACME_EMAIL="${2:-}"
    if [[ -z "$DOMAIN" || -z "$ACME_EMAIL" ]]; then
        echo "Usage: sudo ./bootstrap/vps-setup.sh <domain> <acme-email>"
        exit 1
    fi
    validate_inputs
}

validate_inputs() {
    local label_pattern='[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?'
    if ! [[ "$DOMAIN" =~ ^${label_pattern}(\.${label_pattern})+$ ]]; then
        echo "DOMAIN must be a hostname such as apps.example.com."
        exit 1
    fi
    if ! [[ "$ACME_EMAIL" =~ ^[A-Za-z0-9._+-]+@${label_pattern}(\.${label_pattern})+$ ]]; then
        echo "ACME_EMAIL must look like name@example.com."
        exit 1
    fi
    if ! [[ "$SSH_PORT" =~ ^[0-9]{1,5}$ ]] || (( SSH_PORT < 1 || SSH_PORT > 65535 )); then
        echo "SSH_PORT must be a number from 1 to 65535."
        exit 1
    fi
}

require_checkout() {
    if [[ ! -f "$REPO_ROOT/go.mod" ]]; then
        echo "Run bootstrap/vps-setup.sh from a minirail git checkout."
        exit 1
    fi
}

detect_architecture() {
    local arch
    arch="$(uname -m)"
    case "$arch" in
        x86_64)
            GO_ARCH="amd64"
            ;;
        aarch64|arm64)
            GO_ARCH="arm64"
            ;;
        *)
            echo "Unsupported architecture: $arch"
            exit 1
            ;;
    esac
    echo "Architecture: ${arch} (linux/${GO_ARCH})"
}

update_system() {
    if ! grep -qi ubuntu /etc/os-release; then
        if [[ "${MINIRAIL_ALLOW_NON_UBUNTU:-}" != "1" ]]; then
            echo "This script is for Ubuntu. Set MINIRAIL_ALLOW_NON_UBUNTU=1 to continue."
            exit 1
        fi
    fi
    apt-get update
    apt-get upgrade -y
    apt-get install -y ca-certificates curl gnupg git jq openssl python3 fail2ban unattended-upgrades age
}

# install_docker runs before ensure_user. useradd -G docker fails when the
# docker group does not exist yet.
install_docker() {
    if ! command -v docker >/dev/null 2>&1; then
        install -m 0755 -d /etc/apt/keyrings
        local key_file key_listing primary_key_count actual_fingerprint
        key_file="$(mktemp)"
        curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o "$key_file"
        key_listing="$(gpg --show-keys --with-colons "$key_file")"
        primary_key_count="$(awk -F: '/^pub:/ {count++} END {print count+0}' <<<"$key_listing")"
        actual_fingerprint="$(awk -F: '/^fpr:/ {print $10; exit}' <<<"$key_listing")"
        if [[ "$primary_key_count" -ne 1 || "$actual_fingerprint" != "$DOCKER_KEY_FINGERPRINT" ]]; then
            rm -f "$key_file"
            echo "Docker apt key must be exactly one primary key ${DOCKER_KEY_FINGERPRINT}; got ${primary_key_count} key(s), first ${actual_fingerprint:-none}."
            exit 1
        fi
        install -m 0644 "$key_file" /etc/apt/keyrings/docker.asc
        rm -f "$key_file"
        echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
            > /etc/apt/sources.list.d/docker.list
        apt-get update
        apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
    fi
    systemctl enable docker
    systemctl start docker
}

ensure_user() {
    if ! getent group docker >/dev/null; then
        echo "The docker group does not exist yet. Install Docker first."
        return 1
    fi
    if id "$MINIRAIL_USER" >/dev/null 2>&1; then
        usermod -aG docker "$MINIRAIL_USER"
        echo "User ${MINIRAIL_USER} already exists"
        return 0
    fi
    useradd -m -s /bin/bash -G docker "$MINIRAIL_USER"
    echo "Created user ${MINIRAIL_USER}"
}

setup_firewall() {
    case "$MINIRAIL_FIREWALL" in
        iptables)
            echo "Opening ports with iptables. ufw is not used."
            apt-get install -y iptables-persistent
            apply_iptables_rules
            save_firewall_rules
            ;;
        ufw)
            echo "ufw requested. Skip this on Oracle Ubuntu images."
            apply_ufw_rules
            ;;
        none)
            echo "Host firewall unchanged."
            ;;
        *)
            echo "MINIRAIL_FIREWALL must be iptables, ufw, or none"
            return 1
            ;;
    esac
}

# apply_iptables_rules inserts ACCEPTs at the top of INPUT so they win
# against a later REJECT. Re-running does not duplicate rules.
apply_iptables_rules() {
    allow_port tcp "$SSH_PORT"
    allow_port tcp 80
    allow_port tcp 443
    allow_port udp 443
}

allow_port() {
    local proto="$1"
    local port="$2"
    if iptables -C INPUT -p "$proto" --dport "$port" -j ACCEPT 2>/dev/null; then
        return 0
    fi
    iptables -I INPUT 1 -p "$proto" --dport "$port" -j ACCEPT
}

# restrict_console_port makes the console port default-deny on the host:
# every existing rule for it is removed, then only the Caddy container
# address (fixed by platform.compose.yml) is accepted and the rest is
# dropped, for IPv4 and IPv6. App containers share the minirail network
# but not Caddy's address.
restrict_console_port() {
    case "$MINIRAIL_FIREWALL" in
        iptables) ;;
        ufw)
            ufw allow from "$CADDY_NET_IP" to any port "$MINIRAIL_PORT" proto tcp
            return 0
            ;;
        *)
            echo "WARNING: MINIRAIL_FIREWALL=${MINIRAIL_FIREWALL}: console port ${MINIRAIL_PORT} is NOT restricted on the host."
            echo "WARNING: app containers can reach it. Block it from the minirail network yourself."
            return 0
            ;;
    esac
    delete_console_port_rules iptables
    iptables -I INPUT 1 -p tcp --dport "$MINIRAIL_PORT" -j DROP
    iptables -I INPUT 1 -s "$CADDY_NET_IP" -p tcp --dport "$MINIRAIL_PORT" -j ACCEPT
    iptables -I INPUT 1 -i lo -p tcp --dport "$MINIRAIL_PORT" -j ACCEPT
    if command -v ip6tables >/dev/null 2>&1; then
        delete_console_port_rules ip6tables
        ip6tables -I INPUT 1 -p tcp --dport "$MINIRAIL_PORT" -j DROP
        ip6tables -I INPUT 1 -i lo -p tcp --dport "$MINIRAIL_PORT" -j ACCEPT
    fi
    save_firewall_rules
}

# block_tenant_metadata_access drops container traffic to the cloud metadata
# address (instance credentials). DOCKER-USER is checked before Docker's own
# forwarding rules and survives Docker restarts.
block_tenant_metadata_access() {
    if [[ "$MINIRAIL_FIREWALL" == "none" ]]; then
        echo "WARNING: MINIRAIL_FIREWALL=none: containers can reach 169.254.169.254. Block it in your own firewall."
        return 0
    fi
    if ! iptables -C DOCKER-USER -d 169.254.169.254 -j DROP 2>/dev/null; then
        iptables -I DOCKER-USER 1 -d 169.254.169.254 -j DROP
    fi
    if [[ "$MINIRAIL_FIREWALL" == "iptables" ]]; then
        save_firewall_rules
    fi
}

# save_firewall_rules persists only plain INPUT and DOCKER-USER rules. A full
# netfilter-persistent save would also freeze Docker's own NAT and forward
# rules and fail2ban's chains, which are recreated at boot.
save_firewall_rules() {
    save_filter_rules iptables-save "$RULES_V4_FILE"
    if command -v ip6tables-save >/dev/null 2>&1; then
        save_filter_rules ip6tables-save "$RULES_V6_FILE"
    fi
}

save_filter_rules() {
    local save_command="$1"
    local target_file="$2"
    local live_rules
    live_rules="$("$save_command" -t filter)"
    {
        echo '*filter'
        grep -E '^:INPUT ' <<<"$live_rules" || echo ':INPUT ACCEPT [0:0]'
        echo ':DOCKER-USER - [0:0]'
        grep -E '^-A (INPUT|DOCKER-USER) .* -j (ACCEPT|DROP|REJECT)( |$)' <<<"$live_rules" || true
        echo 'COMMIT'
    } > "$target_file.tmp"
    mv "$target_file.tmp" "$target_file"
}

delete_console_port_rules() {
    local firewall_command="$1"
    local rule
    while read -r rule; do
        if [[ "$rule" == "-A INPUT "*" --dport ${MINIRAIL_PORT} "* ]]; then
            # shellcheck disable=SC2086
            "$firewall_command" ${rule/-A/-D}
        fi
    done < <("$firewall_command" -S INPUT)
}

# Under socket activation (Ubuntu 24.04) sshd ignores its Port line, so the
# socket must listen on the new port too.
set_ssh_socket_port() {
    [[ "$SSH_PORT" != "22" ]] || return 0
    systemctl is-active --quiet ssh.socket || return 0
    mkdir -p "$SSH_SOCKET_DROPIN_DIR"
    printf '[Socket]\nListenStream=\nListenStream=%s\n' "$SSH_PORT" > "$SSH_SOCKET_DROPIN_DIR/minirail.conf"
    systemctl daemon-reload
    systemctl restart ssh.socket
}

harden_ssh() {
    local operator="${SUDO_USER:-}"
    local keys_file
    if [[ -z "$operator" || "$operator" == "root" ]]; then
        echo "Skipping SSH hardening: run with sudo from a non-root user."
        return 0
    fi
    keys_file="$(getent passwd "$operator" | cut -d: -f6)/.ssh/authorized_keys"
    if [[ ! -s "$keys_file" ]]; then
        echo "Skipping SSH hardening: ${keys_file} is missing or empty."
        return 0
    fi
    printf 'Port %s\nPermitRootLogin no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n' "$SSH_PORT" \
        > /etc/ssh/sshd_config.d/00-minirail.conf
    if sshd -t && set_ssh_socket_port; then
        systemctl reload ssh
    else
        rm -f /etc/ssh/sshd_config.d/00-minirail.conf
        echo "sshd rejected the hardening drop-in; removed it."
        return 1
    fi
}

configure_fail2ban() {
    cat > /etc/fail2ban/jail.local <<EOF
[sshd]
enabled = true
port = ${SSH_PORT}
backend = systemd
maxretry = 5
findtime = 10m
bantime = 1h
EOF
    systemctl enable fail2ban
    systemctl restart fail2ban
}

enable_unattended_upgrades() {
    printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' \
        > /etc/apt/apt.conf.d/20auto-upgrades
    systemctl enable --now unattended-upgrades
}

apply_ufw_rules() {
    ufw --force reset
    ufw default deny incoming
    ufw default allow outgoing
    ufw allow "${SSH_PORT}/tcp"
    ufw allow 80/tcp
    ufw allow 443/tcp
    ufw --force enable
}

install_go() {
    if [[ -x /usr/local/go/bin/go ]] && /usr/local/go/bin/go version | grep -q "go${GO_VERSION} "; then
        return 0
    fi
    case "$GO_ARCH" in
        amd64) GO_SHA256="${GO_SHA256:-aac1b08a0fb0c4e0a7c1555beb7b59180b05dfc5a3d62e40e9de90cd42f88235}" ;;
        arm64) GO_SHA256="${GO_SHA256:-bd03b743eb6eb4193ea3c3fd3956546bf0e3ca5b7076c8226334afe6b75704cd}" ;;
    esac
    if [[ -z "${GO_SHA256:-}" ]]; then
        echo "Set GO_SHA256 to the sha256 of go${GO_VERSION}.linux-${GO_ARCH}.tar.gz (https://go.dev/dl/)."
        exit 1
    fi
    local download_dir tarball
    download_dir="$(mktemp -d)"
    tarball="${download_dir}/go${GO_VERSION}.linux-${GO_ARCH}.tar.gz"
    curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${GO_ARCH}.tar.gz" -o "$tarball"
    if ! echo "${GO_SHA256}  ${tarball}" | sha256sum -c - >/dev/null; then
        rm -rf "$download_dir"
        echo "Go tarball sha256 does not match GO_SHA256."
        exit 1
    fi
    rm -rf /usr/local/go
    tar -C /usr/local -xzf "$tarball"
    rm -rf "$download_dir"
}

prepare_dirs() {
    mkdir -p \
        /opt/minirail/bin \
        /opt/minirail/data \
        "$MINIRAIL_PLATFORM_DIR" \
        /var/lib/minirail/builds \
        /var/lib/minirail/docker
    chown -R "$MINIRAIL_USER:$MINIRAIL_USER" /opt/minirail /var/lib/minirail
}

# ensure_hosts_alias adds "127.0.0.1 <name>" once. The host then resolves
# the Docker DNS name postgres to the published port. Containers still use
# Docker DNS and reach the real container address.
ensure_hosts_alias() {
    local file="$1"
    local name="$2"
    if grep -Eq "(^|[[:space:]])${name}([[:space:]]|$)" "$file"; then
        return 0
    fi
    printf '127.0.0.1 %s\n' "$name" >> "$file"
}

ensure_postgres_password() {
    if [[ -s "$MINIRAIL_PASSWORD_FILE" ]]; then
        return 0
    fi
    umask 077
    openssl rand -hex 24 > "$MINIRAIL_PASSWORD_FILE"
    chown "$MINIRAIL_USER:$MINIRAIL_USER" "$MINIRAIL_PASSWORD_FILE"
    chmod 600 "$MINIRAIL_PASSWORD_FILE"
}

# write_env creates the service environment once. A second run updates the
# domain and email and leaves the generated secrets in place. Nothing here
# is printed.
write_env() {
    local password
    password="$(cat "$MINIRAIL_PASSWORD_FILE")"
    if [[ -f "$MINIRAIL_ENV_FILE" ]]; then
        upsert_env_keys "$MINIRAIL_ENV_FILE" \
            "DOMAIN=${DOMAIN}" \
            "ACME_EMAIL=${ACME_EMAIL}" \
            "CADDY_ADMIN_IP=${CADDY_ADMIN_IP}" \
            "CADDY_ADMIN_SUBNET=${CADDY_ADMIN_SUBNET}" \
            "CADDY_NET_IP=${CADDY_NET_IP}" \
            "TRUSTED_PROXIES=${CADDY_NET_IP}" \
            "MINIRAIL_NET_SUBNET=${MINIRAIL_NET_SUBNET}" \
            "MINIRAIL_NET_IP_RANGE=${MINIRAIL_NET_IP_RANGE}" \
            "CADDY_ADMIN_URL=http://${CADDY_ADMIN_IP}:2019" \
            "APP_CPU_LIMIT=${APP_CPU_LIMIT}"
        echo "Keeping secrets already in ${MINIRAIL_ENV_FILE}"
        return 0
    fi
    local admin_password webhook_secret
    admin_password="$(openssl rand -base64 24)"
    webhook_secret="$(openssl rand -base64 32)"
    umask 077
    cat > "$MINIRAIL_ENV_FILE" <<EOF
DOMAIN=${DOMAIN}
ACME_EMAIL=${ACME_EMAIL}
ADMIN_PASSWORD=${admin_password}
WEBHOOK_SECRET=${webhook_secret}
GITHUB_TOKEN=
REGISTRY=localhost:5000
DATA_DIR=/opt/minirail/data
BUILD_DIR=/var/lib/minirail/builds
SCHEME=https
ADDR=:${MINIRAIL_PORT}
APP_CPU_LIMIT=${APP_CPU_LIMIT}
POSTGRES_PORT=${POSTGRES_HOST_PORT}
PG_PASSWORD_FILE=${MINIRAIL_PASSWORD_FILE}
PG_ADMIN_URL=postgresql://postgres:${password}@127.0.0.1:${POSTGRES_HOST_PORT}/postgres
CADDY_ADMIN_IP=${CADDY_ADMIN_IP}
CADDY_ADMIN_SUBNET=${CADDY_ADMIN_SUBNET}
CADDY_NET_IP=${CADDY_NET_IP}
TRUSTED_PROXIES=${CADDY_NET_IP}
MINIRAIL_NET_SUBNET=${MINIRAIL_NET_SUBNET}
MINIRAIL_NET_IP_RANGE=${MINIRAIL_NET_IP_RANGE}
CADDY_ADMIN_URL=http://${CADDY_ADMIN_IP}:2019
MINIRAIL_PORT=${MINIRAIL_PORT}
DOCKER_CONFIG=/var/lib/minirail/docker
EOF
    if [[ "${EUID}" -eq 0 ]]; then
        chown "$MINIRAIL_USER:$MINIRAIL_USER" "$MINIRAIL_ENV_FILE"
    fi
    chmod 600 "$MINIRAIL_ENV_FILE"
    echo "Wrote ${MINIRAIL_ENV_FILE}"
}

upsert_env_keys() {
    python3 - "$@" <<'PY'
import sys

path = sys.argv[1]
updates = {}
for item in sys.argv[2:]:
    key, value = item.split("=", 1)
    updates[key] = value
lines = open(path).read().splitlines()
seen = set()
output = []
for line in lines:
    if not line or line.startswith("#") or "=" not in line:
        output.append(line)
        continue
    key = line.split("=", 1)[0]
    if key in updates:
        output.append("%s=%s" % (key, updates[key]))
        seen.add(key)
    else:
        output.append(line)
for key, value in updates.items():
    if key not in seen:
        output.append("%s=%s" % (key, value))
with open(path, "w") as handle:
    handle.write("\n".join(output) + "\n")
PY
}

install_platform_files() {
    cp "$SCRIPT_DIR/platform.compose.yml" "$MINIRAIL_PLATFORM_DIR/platform.compose.yml"
    cp "$SCRIPT_DIR/Caddyfile" "$MINIRAIL_PLATFORM_DIR/Caddyfile"
    cp "$SCRIPT_DIR/Caddyfile.http" "$MINIRAIL_PLATFORM_DIR/Caddyfile.http"
    chown -R "$MINIRAIL_USER:$MINIRAIL_USER" "$MINIRAIL_PLATFORM_DIR"
}

install_binary() {
    local built
    built="$(mktemp)"
    (
        cd "$REPO_ROOT"
        CGO_ENABLED=0 /usr/local/go/bin/go build -trimpath -ldflags="-s -w" -o "$built" ./cmd/minirail
    )
    install -o "$MINIRAIL_USER" -g "$MINIRAIL_USER" -m 0755 "$built" /opt/minirail/bin/minirail
    install -o "$MINIRAIL_USER" -g "$MINIRAIL_USER" -m 0755 "$SCRIPT_DIR/backup.sh" /opt/minirail/bin/backup.sh
    rm -f "$built"
}

# require_expected_network stops before compose tries to recreate a network
# that still has containers attached. It never deletes anything.
require_expected_network() {
    local layout
    layout="$(docker network inspect minirail -f '{{range .IPAM.Config}}{{.Subnet}}|{{.IPRange}} {{end}}' 2>/dev/null)" || return 0
    if [[ "$layout" == *"${MINIRAIL_NET_SUBNET}|${MINIRAIL_NET_IP_RANGE} "* ]]; then
        return 0
    fi
    echo "The Docker network 'minirail' exists but is not ${MINIRAIL_NET_SUBNET} with ip_range ${MINIRAIL_NET_IP_RANGE} (found: ${layout:-none})."
    echo "Migrate by hand, then re-run this script:"
    echo '  1. Remove app containers:  docker rm -f $(docker ps -aq --filter network=minirail)'
    echo "  2. Remove the network:     docker network rm minirail"
    echo "  3. Re-run vps-setup.sh. Caddy and Postgres are recreated; their volumes are kept."
    echo "Apps stay down until the minirail console redeploys them."
    return 1
}

compose_up() {
    require_expected_network
    docker compose --env-file "$MINIRAIL_ENV_FILE" \
        -f "$MINIRAIL_PLATFORM_DIR/platform.compose.yml" up -d
    local container state
    for container in minirail-postgres minirail-caddy; do
        state="$(docker inspect -f '{{.State.Status}}' "$container" 2>/dev/null || echo missing)"
        if [[ "$state" != "running" ]]; then
            echo "${container} is ${state}. docker compose up can exit 0 when a container is not running."
            exit 1
        fi
    done
}

install_systemd() {
    install -m 0644 "$SCRIPT_DIR/minirail.service" /etc/systemd/system/minirail.service
    systemctl daemon-reload
    systemctl enable minirail
    systemctl restart minirail
}

install_backup_timer() {
    install -d -m 0755 -o root -g root "$(dirname "$MINIRAIL_BACKUP_CONFIG")"
    if [[ ! -e "$MINIRAIL_BACKUP_CONFIG" ]]; then
        install -m 0600 -o root -g root /dev/null "$MINIRAIL_BACKUP_CONFIG"
        printf '# BACKUP_AGE_RECIPIENT=age1...\n# BACKUP_SYNC_COMMAND=rclone copy "$BACKUP_DIR" remote:minirail\n' > "$MINIRAIL_BACKUP_CONFIG"
    fi
    cat > /etc/systemd/system/minirail-backup.service <<EOF
[Unit]
Description=minirail backup
After=docker.service

[Service]
Type=oneshot
User=${MINIRAIL_USER}
Group=${MINIRAIL_USER}
SupplementaryGroups=docker
EnvironmentFile=-${MINIRAIL_BACKUP_CONFIG}
ExecStart=/opt/minirail/bin/backup.sh
EOF
    cat > /etc/systemd/system/minirail-backup.timer <<EOF
[Unit]
Description=Nightly minirail backup

[Timer]
OnCalendar=*-*-* 02:00:00
Persistent=true
RandomizedDelaySec=15m

[Install]
WantedBy=timers.target
EOF
    systemctl daemon-reload
    systemctl enable --now minirail-backup.timer
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    main "$@"
fi
