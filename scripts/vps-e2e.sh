#!/usr/bin/env bash
# Prove the production topology on this machine, without a public DNS name.
# Caddy and Postgres come from bootstrap/platform.compose.yml. The HTTP
# Caddyfile turns off Let's Encrypt. The script never prints secrets.
#
# Usage (from the repo root, after the branch is on GitHub):
#   bash scripts/vps-e2e.sh

set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

app_name="${APP_NAME:-vpsok}"
app_repo="${APP_REPO:-https://github.com/ashwaniarya/minirail}"
app_branch="${APP_BRANCH:-$(git rev-parse --abbrev-ref HEAD)}"
app_root="${APP_ROOT:-examples/hello-node}"
admin_user="${ADMIN_USER:-admin}"
admin_pass="${ADMIN_PASS:?set ADMIN_PASS}"
caddy_admin_ip="${CADDY_ADMIN_IP:-172.30.255.2}"
minirail_port="${MINIRAIL_PORT:-8080}"
postgres_port="${POSTGRES_PORT:-5432}"
work="${VPS_E2E_WORK:-/tmp/minirail-vps-e2e}"
evidence="${VPS_E2E_EVIDENCE:-/opt/cursor/artifacts/vps-e2e.txt}"

say() { printf '%s\n' "$*"; }

port_is_busy() {
    python3 "$root/scripts/port_is_busy.py" "$1"
}

wait_until() {
    local label="$1"
    local attempts="$2"
    shift 2
    local try
    for ((try = 1; try <= attempts; try++)); do
        if "$@"; then
            return 0
        fi
        sleep 2
    done
    say "FAIL: ${label}"
    if [[ -f "${work:-}/pg-password" && -f "${work:-}/minirail.log" ]]; then
        say "--- minirail log (password redacted) ---"
        sed "s/$(cat "$work/pg-password")/[redacted]/g" "$work/minirail.log" | tail -40
    fi
    return 1
}

cleanup_note() {
    if [[ -f "$work/minirail.pid" ]]; then
        kill "$(cat "$work/minirail.pid")" 2>/dev/null || true
    fi
}

trap cleanup_note EXIT

say "Stopping a previous local stack so ports 80 and ${postgres_port} are free"
docker compose -f "$root/docker-compose.local.yml" down --remove-orphans >/dev/null 2>&1 || true
# Leftover app containers keep the minirail network alive and block compose.
mapfile -t stale < <(docker ps -aq --filter network=minirail)
if ((${#stale[@]})); then
    docker rm -f "${stale[@]}" >/dev/null
fi
docker rm -f minirail-caddy minirail-postgres minirail-caddy-local minirail-postgres-local >/dev/null 2>&1 || true
# A reused Postgres volume keeps the first password. This run generates a new one.
docker volume rm minirail-platform_pg_data minirail-platform_caddy_data minirail-platform_caddy_config >/dev/null 2>&1 || true
if [[ -f "$work/minirail.pid" ]]; then
    kill "$(cat "$work/minirail.pid")" 2>/dev/null || true
fi
# A leftover console from an earlier run answers /healthz and hides a failed start.
if port_is_busy "$minirail_port"; then
    say "Port ${minirail_port} is in use. Stop the other minirail (or set MINIRAIL_PORT) and run again."
    exit 1
fi
if port_is_busy 80; then
    say "Port 80 is in use. Free it and run again."
    exit 1
fi
if port_is_busy "$postgres_port"; then
    say "Port ${postgres_port} is in use. Set POSTGRES_PORT and run again."
    exit 1
fi

rm -rf "$work"
mkdir -p "$work/data" "$work/builds" "$(dirname "$evidence")"
umask 077
openssl rand -hex 24 > "$work/pg-password"
chmod 600 "$work/pg-password"

cat > "$work/compose.env" <<EOF
DOMAIN=localhost
ACME_EMAIL=ci@localhost
MINIRAIL_PORT=${minirail_port}
CADDY_ADMIN_IP=${caddy_admin_ip}
CADDY_ADMIN_SUBNET=172.30.255.0/29
POSTGRES_PORT=${postgres_port}
PG_PASSWORD_FILE=${work}/pg-password
CADDYFILE=${root}/bootstrap/Caddyfile.http
CADDY_HTTP_PORT=80
CADDY_HTTPS_PORT=443
EOF

# An old plain "minirail" network (not created by this compose file) makes
# compose refuse to attach. Drop it only when nothing is still using it.
if docker network inspect minirail >/dev/null 2>&1; then
    docker network rm minirail >/dev/null 2>&1 || true
fi
docker network rm minirail-caddy-admin >/dev/null 2>&1 || true

say "Starting Caddy and Postgres from bootstrap/platform.compose.yml"
docker compose --env-file "$work/compose.env" -f "$root/bootstrap/platform.compose.yml" up -d

postgres_healthy() {
    [[ "$(docker inspect -f '{{.State.Health.Status}}' minirail-postgres 2>/dev/null || true)" == "healthy" ]]
}
wait_until "postgres healthy" 30 postgres_healthy
wait_until "caddy admin" 30 \
    curl -sf "http://${caddy_admin_ip}:2019/config/" -o /dev/null

say "Building minirail"
go build -o "$work/minirail" ./cmd/minirail

# The admin URL is a loopback publish. Apps must be rewritten to postgres:5432.
# The password stays in this file and is not echoed.
{
    printf 'DOMAIN=localhost\n'
    printf 'ADMIN_PASSWORD=%s\n' "$admin_pass"
    printf 'WEBHOOK_SECRET=vps-e2e-webhook\n'
    printf 'SCHEME=http\n'
    printf 'ADDR=:%s\n' "$minirail_port"
    printf 'APP_CPU_LIMIT=1\n'
    printf 'DATA_DIR=%s/data\n' "$work"
    printf 'BUILD_DIR=%s/builds\n' "$work"
    printf 'REGISTRY=localhost:5000\n'
    printf 'CADDY_ADMIN_URL=http://%s:2019\n' "$caddy_admin_ip"
    printf 'PG_ADMIN_URL=postgresql://postgres:%s@127.0.0.1:%s/postgres\n' \
        "$(cat "$work/pg-password")" "$postgres_port"
} > "$work/minirail.env"
chmod 600 "$work/minirail.env"

set -a
# shellcheck disable=SC1091
source "$work/minirail.env"
set +a
"$work/minirail" > "$work/minirail.log" 2>&1 &
echo $! > "$work/minirail.pid"

wait_until "minirail health" 20 \
    curl -sf -u "${admin_user}:${admin_pass}" "http://127.0.0.1:${minirail_port}/healthz" -o /dev/null

say "Creating and deploying ${app_name} from ${app_branch}"
curl -sf -u "${admin_user}:${admin_pass}" \
    -d "name=${app_name}" \
    -d "repo=${app_repo}" \
    -d "branch=${app_branch}" \
    -d "root=${app_root}" \
    -d "type=web" \
    -d "port=8080" \
    -o /dev/null \
    "http://127.0.0.1:${minirail_port}/apps/new"
curl -sf -o /dev/null -w '%{http_code}\n' -u "${admin_user}:${admin_pass}" \
    -X POST "http://127.0.0.1:${minirail_port}/apps/${app_name}/deploy" \
    | grep -qx 303

route_ok() {
    curl -sf -H "Host: ${app_name}.localhost" http://127.0.0.1/ | grep -q "Hello from minirail"
}
wait_until "app route" 150 route_ok
say "OK: route returned Hello from minirail"

say "Attaching Postgres"
attach_code="$(curl -s -o /dev/null -w '%{http_code}' -u "${admin_user}:${admin_pass}" \
    -X POST "http://127.0.0.1:${minirail_port}/apps/${app_name}/attach/postgres")"
if [[ "$attach_code" != "303" ]]; then
    say "FAIL: attach postgres returned HTTP ${attach_code}"
    if [[ -f "$work/minirail.log" ]]; then
        sed "s/$(cat "$work/pg-password")/[redacted]/g" "$work/minirail.log" | tail -20
    fi
    exit 1
fi

db_ok() {
    curl -sf -H "Host: ${app_name}.localhost" http://127.0.0.1/db | grep -qx "DATABASE_URL set"
}
wait_until "database from the app" 30 db_ok
say "OK: app reached postgres:5432 and did not print the URL"

docker exec "minirail-${app_name}-web" node -e '
const url = new URL(process.env.DATABASE_URL);
if (url.hostname !== "postgres") process.exit(1);
if (url.port && url.port !== "5432") process.exit(1);
'
say "OK: DATABASE_URL host is postgres:5432"

cpus="$(docker inspect -f '{{.HostConfig.NanoCpus}}' "minirail-${app_name}-web")"
if [[ "$cpus" != "1000000000" ]]; then
    say "FAIL: expected 1 CPU (1000000000 nanos), got ${cpus}"
    exit 1
fi
say "OK: app CPU limit is 1"

# Exit 0 means the admin port was not reachable. Exit 2 means it connected.
set +e
docker exec "minirail-${app_name}-web" node -e '
const net = require("net");
const socket = net.connect(2019, "172.30.255.2");
socket.setTimeout(1500);
socket.on("connect", () => process.exit(2));
socket.on("timeout", () => process.exit(0));
socket.on("error", () => process.exit(0));
'
admin_from_app=$?
set -e
if [[ "$admin_from_app" -eq 2 ]]; then
    say "FAIL: app container reached the Caddy admin API"
    exit 1
fi
say "OK: app container cannot reach the Caddy admin API"

say "Restarting Caddy (routes must survive via --resume)"
docker restart minirail-caddy >/dev/null
wait_until "caddy admin after restart" 30 \
    curl -sf "http://${caddy_admin_ip}:2019/config/" -o /dev/null
wait_until "route after caddy restart" 20 route_ok
wait_until "database after caddy restart" 20 db_ok
say "OK: route and database still work after Caddy restart"

{
    echo "vps-e2e passed"
    echo "app=${app_name} branch=${app_branch}"
    echo "route=hello postgres=reachable admin_from_app=blocked caddy_restart=routes_kept cpu_nanos=${cpus}"
} | tee "$evidence"

say "Evidence: ${evidence}"
