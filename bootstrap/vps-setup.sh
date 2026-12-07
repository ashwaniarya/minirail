#!/usr/bin/env bash
# VPS Bootstrap Script for minirail
# Target: Ubuntu 22.04+ (OVHcloud VPS-2, Oracle Cloud A1, or similar)
# Supports: x86_64 (amd64) and ARM64 (aarch64)
# Run as root on a fresh VPS

set -euo pipefail

MINIRAIL_USER="${MINIRAIL_USER:-minirail}"
SSH_PORT="${SSH_PORT:-22}"

main() {
    echo "🚀 Starting minirail VPS bootstrap..."
    
    check_prerequisites
    detect_architecture
    update_system
    create_user
    setup_firewall
    install_docker
    install_caddy
    setup_postgres
    setup_fail2ban
    configure_journald
    create_directories
    
    echo "✅ Bootstrap complete!"
    echo ""
    echo "Next steps:"
    echo "1. Build minirail for $ARCH_NAME: GOOS=linux GOARCH=$GO_ARCH go build -o minirail ./cmd/minirail"
    echo "2. Copy binary to /opt/minirail/bin/"
    echo "3. Create /opt/minirail/.env with required variables"
    echo "4. Set up systemd service: sudo systemctl enable --now minirail"
    echo "5. Configure DNS A records for your domain and *.domain"
    echo "6. Caddy will automatically obtain HTTPS certificates"
}

check_prerequisites() {
    if [[ $EUID -ne 0 ]]; then
        echo "❌ This script must be run as root"
        exit 1
    fi
    
    if ! grep -qi ubuntu /etc/os-release; then
        echo "⚠️  Warning: This script is tested on Ubuntu. Proceed? (y/N)"
        read -r response
        [[ "$response" =~ ^[Yy]$ ]] || exit 1
    fi
}

detect_architecture() {
    local arch=$(uname -m)
    
    case "$arch" in
        x86_64)
            ARCH_NAME="x86_64 (amd64)"
            GO_ARCH="amd64"
            DOCKER_ARCH="amd64"
            ;;
        aarch64|arm64)
            ARCH_NAME="ARM64 (aarch64)"
            GO_ARCH="arm64"
            DOCKER_ARCH="arm64"
            ;;
        *)
            echo "❌ Unsupported architecture: $arch"
            echo "   minirail supports: x86_64, aarch64/arm64"
            exit 1
            ;;
    esac
    
    echo "📐 Detected architecture: $ARCH_NAME"
    echo "   Docker platform: linux/$DOCKER_ARCH"
    echo "   Go build: GOARCH=$GO_ARCH"
}

update_system() {
    echo "📦 Updating system packages..."
    apt-get update
    apt-get upgrade -y
    apt-get install -y \
        ca-certificates \
        curl \
        gnupg \
        lsb-release \
        git \
        jq \
        htop \
        vim \
        ufw \
        fail2ban
}

create_user() {
    echo "👤 Creating minirail user..."
    
    if id "$MINIRAIL_USER" &>/dev/null; then
        echo "   User $MINIRAIL_USER already exists"
    else
        useradd -m -s /bin/bash -G docker "$MINIRAIL_USER"
        echo "   User $MINIRAIL_USER created"
    fi
}

setup_firewall() {
    echo "🔥 Configuring UFW firewall..."
    
    ufw --force reset
    ufw default deny incoming
    ufw default allow outgoing
    
    ufw allow "$SSH_PORT"/tcp comment 'SSH'
    ufw allow 80/tcp comment 'HTTP'
    ufw allow 443/tcp comment 'HTTPS'
    
    ufw --force enable
    
    echo "   Firewall configured (SSH:$SSH_PORT, HTTP:80, HTTPS:443)"
}

install_docker() {
    echo "🐋 Installing Docker Engine..."
    
    if command -v docker &>/dev/null; then
        echo "   Docker already installed: $(docker --version)"
        return
    fi
    
    # Add Docker's official GPG key
    install -m 0755 -d /etc/apt/keyrings
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
    chmod a+r /etc/apt/keyrings/docker.asc
    
    # Add Docker repository
    echo \
      "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu \
      $(. /etc/os-release && echo "$VERSION_CODENAME") stable" | \
      tee /etc/apt/sources.list.d/docker.list > /dev/null
    
    apt-get update
    apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
    
    # Enable and start Docker
    systemctl enable docker
    systemctl start docker
    
    # Add minirail user to docker group
    usermod -aG docker "$MINIRAIL_USER"
    
    echo "   Docker installed: $(docker --version)"
}

install_caddy() {
    echo "🌐 Installing Caddy..."
    
    if command -v caddy &>/dev/null; then
        echo "   Caddy already installed: $(caddy version)"
        return
    fi
    
    # Add Caddy's official repository
    apt-get install -y debian-keyring debian-archive-keyring apt-transport-https
    curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
    curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' | tee /etc/apt/sources.list.d/caddy-stable.list
    
    apt-get update
    apt-get install -y caddy
    
    # Create Caddyfile directory
    mkdir -p /etc/caddy/conf.d
    
    # Create initial Caddyfile
    cat > /etc/caddy/Caddyfile <<'EOF'
{
    admin localhost:2019
    email admin@example.com
}

# Import app-specific configs
import /etc/caddy/conf.d/*.caddy

# Catch-all for unmapped domains. minirail's admin API rewrites the route
# list so each app route is placed before this one. A route appended after
# it would never match.
:80, :443 {
    respond "minirail - no app mapped to this domain" 404
}
EOF
    
    systemctl enable caddy
    systemctl restart caddy
    
    echo "   Caddy installed and running"
}

setup_postgres() {
    echo "🗄️  Setting up PostgreSQL container..."
    
    # Create postgres data directory
    mkdir -p /var/lib/minirail/postgres
    chown -R 999:999 /var/lib/minirail/postgres
    
    # Pull postgres image for correct architecture
    echo "   Pulling postgres:17-alpine for linux/$DOCKER_ARCH..."
    docker pull --platform linux/$DOCKER_ARCH postgres:17-alpine
    
    # Generate random password
    PG_PASSWORD=$(openssl rand -base64 32)
    
    # Create postgres container
    docker run -d \
        --name minirail-postgres \
        --restart unless-stopped \
        --platform linux/$DOCKER_ARCH \
        -e POSTGRES_PASSWORD="$PG_PASSWORD" \
        -e POSTGRES_DB=postgres \
        -v /var/lib/minirail/postgres:/var/lib/postgresql/data \
        -p 127.0.0.1:5432:5432 \
        postgres:17-alpine
    
    echo "   PostgreSQL container created"
    echo "   Platform: linux/$DOCKER_ARCH"
    echo "   Connection: postgresql://postgres:$PG_PASSWORD@localhost:5432/postgres"
    echo "   ⚠️  Save this password! It's also in: /opt/minirail/postgres-password.txt"
    
    mkdir -p /opt/minirail
    echo "$PG_PASSWORD" > /opt/minirail/postgres-password.txt
    chmod 600 /opt/minirail/postgres-password.txt
}

setup_fail2ban() {
    echo "🛡️  Configuring fail2ban..."
    
    # Create SSH jail
    cat > /etc/fail2ban/jail.local <<EOF
[DEFAULT]
bantime = 3600
findtime = 600
maxretry = 5

[sshd]
enabled = true
port = $SSH_PORT
logpath = /var/log/auth.log
EOF
    
    systemctl enable fail2ban
    systemctl restart fail2ban
    
    echo "   fail2ban configured"
}

configure_journald() {
    echo "📝 Configuring journald limits..."
    
    mkdir -p /etc/systemd/journald.conf.d
    cat > /etc/systemd/journald.conf.d/minirail.conf <<EOF
[Journal]
SystemMaxUse=500M
SystemMaxFileSize=50M
EOF
    
    systemctl restart systemd-journald
    
    echo "   journald limits set"
}

create_directories() {
    echo "📁 Creating minirail directories..."
    
    mkdir -p /opt/minirail/{bin,data,logs,backups}
    mkdir -p /var/lib/minirail/{builds,volumes}
    mkdir -p /etc/caddy/conf.d
    
    chown -R "$MINIRAIL_USER":"$MINIRAIL_USER" /opt/minirail
    chown -R "$MINIRAIL_USER":"$MINIRAIL_USER" /var/lib/minirail
    
    echo "   Directories created"
}

main "$@"
