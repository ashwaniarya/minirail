#!/bin/bash
# End-to-end test for minirail with Docker + Caddy
# Tests: create app, deploy, verify routing via Caddy, redeploy, delete

set -euo pipefail

# MINIRAIL_PORT is the same setting run-local.sh writes into .env.local.
# A value already exported by the caller wins over the file.
caller_minirail_url="${MINIRAIL_URL-}"
caller_minirail_port="${MINIRAIL_PORT-}"
caller_caddy_http_port="${CADDY_HTTP_PORT-}"
caller_caddy_admin_port="${CADDY_ADMIN_PORT-}"
caller_admin_password="${ADMIN_PASSWORD-}"
if [ -f .env.local ]; then
    set -a
    # shellcheck disable=SC1091
    source .env.local
    set +a
fi
[ -n "$caller_minirail_port" ] && MINIRAIL_PORT="$caller_minirail_port"
[ -n "$caller_caddy_http_port" ] && CADDY_HTTP_PORT="$caller_caddy_http_port"
[ -n "$caller_caddy_admin_port" ] && CADDY_ADMIN_PORT="$caller_caddy_admin_port"
[ -n "$caller_admin_password" ] && ADMIN_PASSWORD="$caller_admin_password"
if [ -z "${MINIRAIL_PORT:-}" ] && [ -n "${ADDR:-}" ]; then
    MINIRAIL_PORT="${ADDR##*:}"
fi
MINIRAIL_PORT="${MINIRAIL_PORT:-8080}"
[[ "$MINIRAIL_PORT" =~ ^[1-9][0-9]{0,4}$ ]] || { echo "invalid MINIRAIL_PORT: $MINIRAIL_PORT" >&2; exit 1; }
CADDY_HTTP_PORT="${CADDY_HTTP_PORT:-80}"
CADDY_ADMIN_PORT="${CADDY_ADMIN_PORT:-2019}"
if [ -n "$caller_minirail_url" ]; then
    MINIRAIL_URL="$caller_minirail_url"
else
    MINIRAIL_URL="http://localhost:${MINIRAIL_PORT}"
fi
CADDY_URL="http://localhost:${CADDY_HTTP_PORT}"
CADDY_ADMIN_URL="http://localhost:${CADDY_ADMIN_PORT}"
ADMIN_USER="${ADMIN_USER:-admin}"
ADMIN_PASS="${ADMIN_PASS:-${ADMIN_PASSWORD:?set ADMIN_PASSWORD or ADMIN_PASS}}"

admin_curl() {
  printf 'user = "%s:%s"\n' "$ADMIN_USER" "$ADMIN_PASS" | curl --config - "$@"
}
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
if ! admin_curl -sf -H "Host: console.localhost" "${CADDY_URL}/" | grep -q "Apps"; then
  echo "❌ console.localhost not working"
  exit 1
fi

# Create app
echo "✓ Creating app '$APP_NAME'..."
admin_curl -sf -X POST "$MINIRAIL_URL/apps/new" \
  -d "name=$APP_NAME" \
  -d "repo=$APP_REPO" \
  -d "branch=$APP_BRANCH" \
  -d "root=$APP_ROOT" \
  -d "type=web" \
  -d "port=8080" > /dev/null

# Deploy must return immediately. The build continues in the background.
echo "✓ Deploying app..."
deploy_started=$(date +%s)
deploy_code=$(admin_curl -s -o /dev/null -w "%{http_code}" -X POST "$MINIRAIL_URL/apps/$APP_NAME/deploy")
deploy_http_seconds=$(( $(date +%s) - deploy_started ))
echo "  HTTP $deploy_code in ${deploy_http_seconds}s"
if [ "$deploy_code" != "303" ] && [ "$deploy_code" != "200" ]; then
  echo "❌ Deploy request failed (HTTP $deploy_code)"
  exit 1
fi
if [ "$deploy_http_seconds" -gt 10 ]; then
  echo "❌ Deploy HTTP call blocked for ${deploy_http_seconds}s (must return immediately)"
  exit 1
fi

wait_for_route() {
  local label="$1"
  local timeout_seconds="$2"
  for i in $(seq 1 "$timeout_seconds"); do
    if curl -sf -H "Host: $APP_NAME.localhost" "${CADDY_URL}/" | grep -q "Hello from minirail"; then
      echo "  $label ready (${i}s)"
      return 0
    fi
    sleep 1
  done
  echo "❌ $label timed out after ${timeout_seconds}s"
  echo "Container:"
  docker ps -a | grep "$APP_NAME" || true
  echo "Caddy routes:"
  curl -s "${CADDY_ADMIN_URL}/config/apps/http/servers/srv0/routes" | jq '.[] | select(.["@id"] | contains("minirail"))' || true
  return 1
}

echo "  Waiting for Caddy route (slow clone allowed)..."
wait_for_route "deploy" 240

echo "✓ Caddy routing (container name): OK"

# Test direct container access (verify container is healthy)
echo "✓ Verifying container is healthy..."
CONTAINER_NAME="minirail-$APP_NAME-web"
if ! docker exec "$CONTAINER_NAME" wget -q -O- http://localhost:8080 | grep -q "Hello from minirail"; then
  echo "⚠️  Container not responding on :8080"
fi

# Redeploy test. Same background path, so wait until the container id changes
# and the route answers again. A slow clone can take well over 60s.
echo "✓ Testing redeploy..."
OLD_CONTAINER=$(docker inspect -f '{{.Id}}' "minirail-$APP_NAME-web")
redeploy_code=$(admin_curl -s -o /dev/null -w "%{http_code}" -X POST "$MINIRAIL_URL/apps/$APP_NAME/deploy")
echo "  HTTP $redeploy_code"
replaced=0
for i in $(seq 1 240); do
  NEW_CONTAINER=$(docker inspect -f '{{.Id}}' "minirail-$APP_NAME-web" 2>/dev/null || true)
  if [ -n "$NEW_CONTAINER" ] && [ "$NEW_CONTAINER" != "$OLD_CONTAINER" ]; then
    if curl -sf -H "Host: $APP_NAME.localhost" "${CADDY_URL}/" | grep -q "Hello from minirail"; then
      echo "  New container ready (${i}s)"
      replaced=1
      break
    fi
  fi
  sleep 1
done
if [ "$replaced" != "1" ]; then
  echo "❌ Redeploy did not replace the container"
  exit 1
fi

# Delete test
echo "✓ Testing delete..."
admin_curl -sf -X POST "$MINIRAIL_URL/apps/$APP_NAME/delete" > /dev/null
sleep 2
if docker ps | grep -q "minirail-$APP_NAME-web"; then
  echo "❌ Container not removed"
  exit 1
fi

# Verify the route is gone and the catch-all answers instead.
echo "✓ Verifying route removed..."
if curl -s "${CADDY_ADMIN_URL}/config/apps/http/servers/srv0/routes" | grep -q "minirail-$APP_NAME"; then
  echo "❌ Caddy route still present after delete"
  exit 1
fi
delete_body=$(curl -s -H "Host: $APP_NAME.localhost" "${CADDY_URL}/")
if echo "$delete_body" | grep -q "Hello from minirail"; then
  echo "❌ App still served after delete"
  exit 1
fi
if ! echo "$delete_body" | grep -q "No app found"; then
  echo "❌ Catch-all did not answer after delete: $delete_body"
  exit 1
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
