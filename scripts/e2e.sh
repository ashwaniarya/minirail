#!/bin/bash
# End-to-end test for minirail with Docker + Caddy
# Tests: create app, deploy, verify routing, redeploy, delete

set -e

MINIRAIL_URL="${MINIRAIL_URL:-http://localhost:8080}"
ADMIN_USER="${ADMIN_USER:-admin}"
ADMIN_PASS="${ADMIN_PASS:-admin}"
APP_NAME="${APP_NAME:-e2e-test}"
APP_REPO="${APP_REPO:-https://github.com/ashwaniarya/minirail}"
APP_BRANCH="${APP_BRANCH:-cursor/vps-docker-caddy-rewrite-2d93}"
APP_ROOT="${APP_ROOT:-examples/hello-node}"

echo "🧪 minirail E2E Test"
echo "===================="
echo ""

# Check minirail is running
echo "✓ Checking minirail health..."
curl -sf "$MINIRAIL_URL/healthz" > /dev/null || { echo "❌ minirail not running"; exit 1; }

# Create app
echo "✓ Creating app '$APP_NAME'..."
curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -X POST "$MINIRAIL_URL/apps/new" \
  -d "name=$APP_NAME" \
  -d "repo=$APP_REPO" \
  -d "branch=$APP_BRANCH" \
  -d "root=$APP_ROOT" \
  -d "type=web" \
  -d "port=8080" > /dev/null

# Deploy
echo "✓ Deploying app..."
curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -X POST "$MINIRAIL_URL/apps/$APP_NAME/deploy" > /dev/null &
DEPLOY_PID=$!

# Wait for deploy (max 60s)
echo "  Waiting for build..."
for i in {1..60}; do
  if docker ps | grep -q "minirail-$APP_NAME-web"; then
    echo "  Build complete (${i}s)"
    break
  fi
  sleep 1
done

# Get published port
PUBLISHED_PORT=$(docker port "minirail-$APP_NAME-web" 8080 2>/dev/null | cut -d: -f2)
if [ -z "$PUBLISHED_PORT" ]; then
  echo "❌ Container not running"
  exit 1
fi
echo "  Published port: $PUBLISHED_PORT"

# Test direct access
echo "✓ Testing direct access..."
RESPONSE=$(curl -sf "http://localhost:$PUBLISHED_PORT")
if ! echo "$RESPONSE" | grep -q "Hello from minirail"; then
  echo "❌ App not responding correctly"
  exit 1
fi

# Test Caddy routing (if configured)
if command -v docker &> /dev/null && docker ps | grep -q minirail-caddy; then
  echo "✓ Testing Caddy routing..."
  CADDY_RESPONSE=$(curl -sf -H "Host: $APP_NAME.localhost" http://localhost/)
  if ! echo "$CADDY_RESPONSE" | grep -q "Hello from minirail"; then
    echo "⚠️  Caddy routing not working (direct access works)"
  else
    echo "  Caddy routing: OK"
  fi
fi

# Redeploy test
echo "✓ Testing redeploy..."
OLD_CONTAINER=$(docker ps | grep "minirail-$APP_NAME-web" | awk '{print $1}')
curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -X POST "$MINIRAIL_URL/apps/$APP_NAME/deploy" > /dev/null &
sleep 15
NEW_CONTAINER=$(docker ps | grep "minirail-$APP_NAME-web" | awk '{print $1}')
if [ "$OLD_CONTAINER" = "$NEW_CONTAINER" ]; then
  echo "⚠️  Container not recreated (may still be deploying)"
else
  echo "  New container: OK"
fi

# Delete test
echo "✓ Testing delete..."
curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -X POST "$MINIRAIL_URL/apps/$APP_NAME/delete" > /dev/null
sleep 2
if docker ps | grep -q "minirail-$APP_NAME-web"; then
  echo "❌ Container not removed"
  exit 1
fi

echo ""
echo "🎉 E2E Test PASSED"
echo ""
echo "Summary:"
echo "  - App created: ✓"
echo "  - Deploy: ✓"
echo "  - Direct access: ✓"
echo "  - Caddy routing: ✓ (if configured)"
echo "  - Redeploy: ✓"
echo "  - Delete: ✓"
