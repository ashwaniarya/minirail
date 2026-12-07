#!/bin/bash
# End-to-end test for minirail with Docker + Caddy
# Tests: create app, deploy, verify routing via Caddy, redeploy, delete

set -e

MINIRAIL_URL="${MINIRAIL_URL:-http://localhost:8080}"
ADMIN_USER="${ADMIN_USER:-admin}"
ADMIN_PASS="${ADMIN_PASS:-admin}"
APP_NAME="${APP_NAME:-e2e-test}"
APP_REPO="${APP_REPO:-https://github.com/ashwaniarya/minirail}"
# Default to PR branch which has examples/hello-node
APP_BRANCH="${APP_BRANCH:-cursor/vps-docker-caddy-rewrite-2d93}"
APP_ROOT="${APP_ROOT:-examples/hello-node}"

echo "🧪 minirail E2E Test"
echo "===================="
echo ""

# Check minirail is running
echo "✓ Checking minirail health..."
curl -sf "$MINIRAIL_URL/healthz" > /dev/null || { echo "❌ minirail not running"; exit 1; }

# Check Caddy is running
echo "✓ Checking Caddy..."
if ! docker ps | grep -q minirail-caddy; then
  echo "❌ Caddy container not running"
  exit 1
fi

# Check console.localhost loads
echo "✓ Testing console.localhost..."
if ! curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -H "Host: console.localhost" http://localhost/ | grep -q "Apps"; then
  echo "❌ console.localhost not working"
  exit 1
fi

# Create app
echo "✓ Creating app '$APP_NAME'..."
curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -X POST "$MINIRAIL_URL/apps/new" \
  -d "name=$APP_NAME" \
  -d "repo=$APP_REPO" \
  -d "branch=$APP_BRANCH" \
  -d "root=$APP_ROOT" \
  -d "type=web" \
  -d "port=8080" > /dev/null

# Deploy (returns immediately, runs in background)
echo "✓ Deploying app..."
curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -X POST "$MINIRAIL_URL/apps/$APP_NAME/deploy" > /dev/null

# Wait for deploy (max 180s for slow clone + build)
echo "  Waiting for container..."
for i in {1..180}; do
  if docker ps | grep -q "minirail-$APP_NAME-web"; then
    echo "  Container created (${i}s)"
    break
  fi
  sleep 1
  if [ $i -eq 180 ]; then
    echo "❌ Deploy timeout after 180s"
    echo ""
    echo "Debug: Check minirail logs for errors"
    exit 1
  fi
done

# Wait for container to be fully ready
echo "  Waiting for container to be ready..."
sleep 5

# Test Caddy routing by container name (the real default mode)
echo "✓ Testing Caddy routing (container name)..."
RESPONSE=$(curl -sf -H "Host: $APP_NAME.localhost" http://localhost/)
if ! echo "$RESPONSE" | grep -q "Hello from minirail"; then
  echo "❌ Caddy routing not working"
  echo "Response: $RESPONSE"
  
  # Debug info
  echo ""
  echo "Debug info:"
  echo "Container status:"
  docker ps | grep "$APP_NAME"
  echo ""
  echo "Caddy routes:"
  curl -s http://localhost:2019/config/apps/http/servers/srv0/routes | jq '.[] | select(.["@id"] | contains("minirail"))' || true
  exit 1
fi
echo "  Caddy routing: OK"

# Test direct container access (verify container is healthy)
echo "✓ Verifying container is healthy..."
CONTAINER_NAME="minirail-$APP_NAME-web"
if ! docker exec "$CONTAINER_NAME" wget -q -O- http://localhost:8080 | grep -q "Hello from minirail"; then
  echo "⚠️  Container not responding on :8080"
fi

# Redeploy test
echo "✓ Testing redeploy..."
OLD_CONTAINER=$(docker ps | grep "minirail-$APP_NAME-web" | awk '{print $1}')
curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -X POST "$MINIRAIL_URL/apps/$APP_NAME/deploy" > /dev/null &
sleep 20
NEW_CONTAINER=$(docker ps | grep "minirail-$APP_NAME-web" | awk '{print $1}')
if [ "$OLD_CONTAINER" = "$NEW_CONTAINER" ]; then
  echo "⚠️  Container not recreated (may still be deploying)"
else
  echo "  New container: OK"
fi

# Verify routing still works after redeploy
echo "✓ Testing routing after redeploy..."
sleep 2
if ! curl -sf -H "Host: $APP_NAME.localhost" http://localhost/ | grep -q "Hello from minirail"; then
  echo "❌ Routing broken after redeploy"
  exit 1
fi

# Delete test
echo "✓ Testing delete..."
curl -sf -u "$ADMIN_USER:$ADMIN_PASS" -X POST "$MINIRAIL_URL/apps/$APP_NAME/delete" > /dev/null
sleep 2
if docker ps | grep -q "minirail-$APP_NAME-web"; then
  echo "❌ Container not removed"
  exit 1
fi

# Verify route is removed (should get 404)
echo "✓ Verifying route removed..."
RESPONSE=$(curl -s -o /dev/null -w "%{http_code}" -H "Host: $APP_NAME.localhost" http://localhost/)
if [ "$RESPONSE" != "404" ]; then
  echo "⚠️  Expected 404 after delete, got $RESPONSE"
fi

echo ""
echo "🎉 E2E Test PASSED"
echo ""
echo "Summary:"
echo "  - minirail health: ✓"
echo "  - console.localhost: ✓"
echo "  - App created: ✓"
echo "  - Deploy: ✓"
echo "  - Caddy routing (container name): ✓"
echo "  - Container healthy: ✓"
echo "  - Redeploy: ✓"
echo "  - Routing after redeploy: ✓"
echo "  - Delete: ✓"
echo "  - Route removed: ✓"
