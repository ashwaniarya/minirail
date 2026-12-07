#!/bin/bash
# Run minirail locally with Docker Compose
# Works on: Mac Docker Desktop, Linux with Docker

set -e

echo "🚀 Starting minirail locally..."

# Check Docker
if ! command -v docker &>/dev/null; then
    echo "❌ Docker not found. Please install Docker Desktop or Docker Engine."
    exit 1
fi

# Check Docker Compose
if ! docker compose version &>/dev/null; then
    echo "❌ Docker Compose not found. Please install Docker Compose v2."
    exit 1
fi

# Build minirail
echo "📦 Building minirail..."
go build -o minirail ./cmd/minirail

# Create .env.local
if [ ! -f .env.local ]; then
    echo "📝 Creating .env.local..."
    cat > .env.local <<EOF
DOMAIN=localhost
ADMIN_PASSWORD=admin
WEBHOOK_SECRET=local-webhook-secret
GITHUB_TOKEN=
POSTGRES_PORT=54320
PG_ADMIN_URL=postgresql://postgres:minirail_dev_password@localhost:54320/postgres
REGISTRY=localhost:5000
DATA_DIR=./data-local
BUILD_DIR=./builds-local
CADDY_ADMIN_URL=http://localhost:2019
ADDR=:8080
SCHEME=http
EOF
fi

# Start Docker Compose
echo "🐋 Starting Docker Compose (Postgres + Caddy)..."
docker compose -f docker-compose.local.yml up -d

# Wait for services
echo "⏳ Waiting for services..."
sleep 5

# Create data directory
mkdir -p ./data-local

# Start minirail
echo "🎯 Starting minirail..."
echo ""
echo "✅ minirail is starting!"
echo ""
echo "📍 Access points:"
echo "   Dashboard: http://console.localhost"
echo "   Username: admin"
echo "   Password: admin"
echo ""
echo "   Apps will be at: http://<app-name>.localhost"
echo ""
echo "🛑 To stop:"
echo "   Press Ctrl+C to stop minirail"
echo "   Run: docker compose -f docker-compose.local.yml down"
echo ""

# Load env and run. A caller-set MINIRAIL_CLONE_DELAY wins over the file
# so a slow-clone test does not require editing .env.local.
cloneDelay="${MINIRAIL_CLONE_DELAY:-}"
set -a
source .env.local
set +a
if [ -n "$cloneDelay" ]; then
    export MINIRAIL_CLONE_DELAY="$cloneDelay"
fi

./minirail
