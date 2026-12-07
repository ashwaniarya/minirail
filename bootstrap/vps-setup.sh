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

set -euo pipefail

GO_VERSION=1.26.0
CADDY_ADMIN_IP="${CADDY_ADMIN_IP:-172.30.255.2}"
CADDY_ADMIN_SUBNET="${CADDY_ADMIN_SUBNET:-172.30.255.0/29}"
MINIRAIL_PORT="${MINIRAIL_PORT:-8080}"
POSTGRES_HOST_PORT="${POSTGRES_PORT:-5432}"
MINIRAIL_USER="${MINIRAIL_USER:-minirail}"
MINIRAIL_FIREWALL="${MINIRAIL_FIREWALL:-iptables}"
SSH_PORT="${SSH_PORT:-22}"
APP_CPU_LIMIT="${APP_CPU_LIMIT:-1}"
MINIRAIL_ENV_FILE="${MINIRAIL_ENV_FILE:-/opt/minirail/.env}"
MINIRAIL_PASSWORD_FILE="${MINIRAIL_PASSWORD_FILE:-/opt/minirail/postgres-password.txt}"
MINIRAIL_PLATFORM_DIR="${MINIRAIL_PLATFORM_DIR:-/opt/minirail/platform}"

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
    install_go
    prepare_dirs
    ensure_hosts_alias /etc/hosts postgres
    ensure_postgres_password
    write_env
    install_platform_files
    install_binary
    compose_up
    install_systemd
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
    apt-get install -y ca-certificates curl gnupg git jq openssl python3 fail2ban
}

# install_docker runs before ensure_user. useradd -G docker fails when the
# docker group does not exist yet.
install_docker() {
    if ! command -v docker >/dev/null 2>&1; then
        install -m 0755 -d /etc/apt/keyrings
        curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
        chmod a+r /etc/apt/keyrings/docker.asc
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
            netfilter-persistent save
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
    allow_docker_to_port "$MINIRAIL_PORT"
}

allow_port() {
    local proto="$1"
    local port="$2"
    if iptables -C INPUT -p "$proto" --dport "$port" -j ACCEPT 2>/dev/null; then
        return 0
    fi
    iptables -I INPUT 1 -p "$proto" --dport "$port" -j ACCEPT
}

allow_docker_to_port() {
    local port="$1"
    if iptables -C INPUT -s 172.16.0.0/12 -p tcp --dport "$port" -j ACCEPT 2>/dev/null; then
        return 0
    fi
    iptables -I INPUT 1 -s 172.16.0.0/12 -p tcp --dport "$port" -j ACCEPT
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
    local tarball="/tmp/go${GO_VERSION}.linux-${GO_ARCH}.tar.gz"
    curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${GO_ARCH}.tar.gz" -o "$tarball"
    rm -rf /usr/local/go
    tar -C /usr/local -xzf "$tarball"
    rm -f "$tarball"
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
    rm -f "$built"
}

compose_up() {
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

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    main "$@"
fi
