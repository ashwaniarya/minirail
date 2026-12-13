#!/bin/bash
# Run minirail locally with Docker Compose.
# Works on Mac Docker Desktop and Linux Docker Engine.
#
# One setting, MINIRAIL_PORT, is the console port. It is written to
# .env.local as ADDR, passed into Caddy as the console upstream, and
# read by scripts/e2e.sh. POSTGRES_PORT, CADDY_HTTP_PORT, and
# CADDY_ADMIN_PORT are the other host ports.

set -euo pipefail

default_minirail_port=8080
default_postgres_port=54320
default_caddy_http_port=80
default_caddy_admin_port=2019

# port_is_busy reports whether something is already listening on 127.0.0.1.
# Cursor on a Mac binds 127.0.0.1 only, so a 0.0.0.0 probe can miss it.
# A non-root bind of port 80 raises EACCES on macOS. That is not "in use".
script_dir="$(cd "$(dirname "$0")" && pwd)"
port_is_busy() {
    python3 "$script_dir/scripts/port_is_busy.py" "$1"
}

# require_free_port stops the script when a host port is taken.
# The message names that port and the variable that moves it.
require_free_port() {
    local port="$1"
    local variable="$2"
    if port_is_busy "$port"; then
        echo "❌ Port ${port} is already in use."
        echo "   Change ${variable} and run this script again."
        echo "   Example: ${variable}=<free-port> ./run-local.sh"
        exit 1
    fi
}

# upsert_env writes key=value lines into .env.local without dropping the
# other settings the user may have added.
upsert_env() {
    python3 - "$@" <<'PY'
import sys

path = sys.argv[1]
updates = {}
for item in sys.argv[2:]:
    key, value = item.split("=", 1)
    updates[key] = value

try:
    lines = open(path).read().splitlines()
except FileNotFoundError:
    lines = []

seen = set()
output = []
for line in lines:
    if not line or line.startswith("#") or "=" not in line:
        output.append(line)
        continue
    key = line.split("=", 1)[0]
    if key in updates:
        output.append(f"{key}={updates[key]}")
        seen.add(key)
    else:
        output.append(line)
for key, value in updates.items():
    if key not in seen:
        output.append(f"{key}={value}")
with open(path, "w") as handle:
    handle.write("\n".join(output) + "\n")
PY
}

echo "🚀 Starting minirail locally..."

if ! command -v docker >/dev/null 2>&1; then
    echo "❌ Docker not found. Install Docker Desktop or Docker Engine."
    exit 1
fi

if ! docker compose version >/dev/null 2>&1; then
    echo "❌ Docker Compose v2 not found. Install the docker compose plugin."
    exit 1
fi

if ! command -v python3 >/dev/null 2>&1; then
    echo "❌ python3 is required to check local ports."
    exit 1
fi

# Caller exports win over .env.local. Remember them before sourcing.
caller_minirail_port="${MINIRAIL_PORT-}"
caller_postgres_port="${POSTGRES_PORT-}"
caller_caddy_http_port="${CADDY_HTTP_PORT-}"
caller_caddy_admin_port="${CADDY_ADMIN_PORT-}"

if [ -f .env.local ]; then
    set -a
    # shellcheck disable=SC1091
    source .env.local
    set +a
fi

[ -n "$caller_minirail_port" ] && MINIRAIL_PORT="$caller_minirail_port"
[ -n "$caller_postgres_port" ] && POSTGRES_PORT="$caller_postgres_port"
[ -n "$caller_caddy_http_port" ] && CADDY_HTTP_PORT="$caller_caddy_http_port"
[ -n "$caller_caddy_admin_port" ] && CADDY_ADMIN_PORT="$caller_caddy_admin_port"

# ADDR is not a second knob. An older .env.local may only have ADDR.
if [ -z "${MINIRAIL_PORT:-}" ] && [ -n "${ADDR:-}" ]; then
    MINIRAIL_PORT="${ADDR##*:}"
fi

MINIRAIL_PORT="${MINIRAIL_PORT:-$default_minirail_port}"
[[ "$MINIRAIL_PORT" =~ ^[1-9][0-9]{0,4}$ ]] || { echo "invalid MINIRAIL_PORT: $MINIRAIL_PORT" >&2; exit 1; }
POSTGRES_PORT="${POSTGRES_PORT:-$default_postgres_port}"
CADDY_HTTP_PORT="${CADDY_HTTP_PORT:-$default_caddy_http_port}"
CADDY_ADMIN_PORT="${CADDY_ADMIN_PORT:-$default_caddy_admin_port}"
# shortcut: Linux binds all interfaces so Caddy can reach host-gateway, restrict with a firewall or bind the docker0 IP when this leaves dev.
if [ "$(uname)" = "Darwin" ]; then console_bind_host=127.0.0.1; else console_bind_host=; fi
ADDR="${console_bind_host}:${MINIRAIL_PORT}"
if [ -z "${POSTGRES_PASSWORD:-}" ]; then
    POSTGRES_PASSWORD="$(openssl rand -hex 24)"
fi
PG_ADMIN_URL="${PG_ADMIN_URL:-postgresql://postgres:${POSTGRES_PASSWORD}@localhost:${POSTGRES_PORT}/postgres}"
# Keep the database URL on the same host port as POSTGRES_PORT.
case "$PG_ADMIN_URL" in
    *"@localhost:"*)
        PG_ADMIN_URL="$(printf '%s\n' "$PG_ADMIN_URL" | sed -E "s/@localhost:[0-9]+/@localhost:${POSTGRES_PORT}/")"
        ;;
esac
CADDY_ADMIN_URL="http://localhost:${CADDY_ADMIN_PORT}"

export POSTGRES_PASSWORD MINIRAIL_PORT POSTGRES_PORT CADDY_HTTP_PORT CADDY_ADMIN_PORT
export ADDR PG_ADMIN_URL CADDY_ADMIN_URL

if [ ! -f .env.local ]; then
    echo "📝 Creating .env.local..."
    (umask 077; : > .env.local)
    cat > .env.local <<EOF
DOMAIN=localhost
ADMIN_PASSWORD=$(openssl rand -hex 12)
WEBHOOK_SECRET=$(openssl rand -hex 32)
GITHUB_TOKEN=
REGISTRY=localhost:5000
DATA_DIR=./data-local
BUILD_DIR=./builds-local
SCHEME=http
EOF
fi

upsert_env .env.local \
    "MINIRAIL_PORT=${MINIRAIL_PORT}" \
    "ADDR=${ADDR}" \
    "POSTGRES_PORT=${POSTGRES_PORT}" \
    "POSTGRES_PASSWORD=${POSTGRES_PASSWORD}" \
    "PG_ADMIN_URL=${PG_ADMIN_URL}" \
    "CADDY_HTTP_PORT=${CADDY_HTTP_PORT}" \
    "CADDY_ADMIN_PORT=${CADDY_ADMIN_PORT}" \
    "CADDY_ADMIN_URL=${CADDY_ADMIN_URL}"
chmod 600 .env.local

echo "🔌 Checking host ports..."
require_free_port "$MINIRAIL_PORT" MINIRAIL_PORT
require_free_port "$POSTGRES_PORT" POSTGRES_PORT
require_free_port "$CADDY_HTTP_PORT" CADDY_HTTP_PORT
require_free_port "$CADDY_ADMIN_PORT" CADDY_ADMIN_PORT

echo "📦 Building minirail..."
go build -o minirail ./cmd/minirail

echo "🐋 Starting Docker Compose (Postgres + Caddy)..."
# set -e is not enough. docker compose up -d can print "port is already
# allocated" and still exit 0, leaving the container created but not running.
if ! docker compose -f docker-compose.local.yml up -d; then
    echo "❌ docker compose failed. Fix the error above and run again."
    exit 1
fi

for container in minirail-postgres-local minirail-caddy-local; do
    state="$(docker inspect -f '{{.State.Status}}' "$container" 2>/dev/null || echo missing)"
    if [ "$state" != "running" ]; then
        echo "❌ ${container} is ${state}, not running."
        echo "   Docker Compose can print a bind error and still exit 0."
        echo "   Free that port, or change MINIRAIL_PORT, POSTGRES_PORT, CADDY_HTTP_PORT, or CADDY_ADMIN_PORT."
        docker logs "$container" 2>&1 | tail -20 || true
        exit 1
    fi
done

mkdir -p ./data-local ./builds-local

echo ""
echo "✅ minirail is starting on port ${MINIRAIL_PORT}"
echo ""
echo "📍 Access points:"
echo "   Dashboard: http://console.localhost"
echo "   Username: admin"
echo "   Password: ADMIN_PASSWORD in .env.local"
echo ""
echo "   Apps will be at: http://<app-name>.localhost"
echo ""
echo "🛑 To stop:"
echo "   Press Ctrl+C to stop minirail"
echo "   Run: docker compose -f docker-compose.local.yml down"
echo ""

clone_delay="${MINIRAIL_CLONE_DELAY-}"
set -a
# shellcheck disable=SC1091
source .env.local
set +a
ADDR="${console_bind_host}:${MINIRAIL_PORT}"
export ADDR MINIRAIL_PORT
if [ -n "$clone_delay" ]; then
    export MINIRAIL_CLONE_DELAY="$clone_delay"
fi

./minirail
