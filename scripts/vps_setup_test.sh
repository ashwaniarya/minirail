#!/usr/bin/env bash
# Behaviour checks for bootstrap/vps-setup.sh. No root, no apt, no secrets printed.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$root/bootstrap/vps-setup.sh"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

# Docker is installed before the user is created, and ufw is not the default.
python3 - "$root/bootstrap/vps-setup.sh" <<'PY'
import re
import sys

text = open(sys.argv[1]).read()
if "admin@example.com" in text:
    raise SystemExit("script still hard-codes admin@example.com")
match = re.search(r"\nmain\(\) \{\n(.*?)\n\}", text, re.S)
body = match.group(1)
calls = []
for line in body.splitlines():
    line = line.strip()
    if not line or line.startswith("#") or line.startswith("echo") or line.startswith("export"):
        continue
    calls.append(line.split()[0])
docker_at = calls.index("install_docker")
user_at = calls.index("ensure_user")
if docker_at > user_at:
    raise SystemExit("ensure_user runs before install_docker: %s" % calls)
if "apply_ufw_rules" in body:
    raise SystemExit("main calls ufw directly")
print("order ok:", ", ".join(calls))
PY

if grep -q '^ProtectHome=true' "$root/bootstrap/minirail.service"; then
    fail "systemd unit still sets ProtectHome=true"
fi
if ! grep -q 'DOCKER_CONFIG=/var/lib/minirail/docker' "$root/bootstrap/minirail.service"; then
    fail "systemd unit does not set DOCKER_CONFIG"
fi

hosts="$(mktemp)"
printf '127.0.0.1 localhost\n' > "$hosts"
ensure_hosts_alias "$hosts" postgres
ensure_hosts_alias "$hosts" postgres
count="$(grep -c 'postgres' "$hosts")"
if [[ "$count" -ne 1 ]]; then
    fail "hosts alias written ${count} times"
fi
rm -f "$hosts"

workdir="$(mktemp -d)"
password_file="$workdir/pg-password"
env_file="$workdir/env"
printf 'abc123hexpassword' > "$password_file"
DOMAIN=apps.example.com
ACME_EMAIL=owner@example.com
MINIRAIL_PASSWORD_FILE="$password_file"
MINIRAIL_ENV_FILE="$env_file"
output="$(write_env)"
if printf '%s' "$output" | grep -q 'abc123hexpassword'; then
    fail "write_env printed the postgres password"
fi
if ! grep -q 'PG_ADMIN_URL=postgresql://postgres:abc123hexpassword@127.0.0.1:5432/postgres' "$env_file"; then
    fail "env file missing the admin URL"
fi
admin_first="$(grep '^ADMIN_PASSWORD=' "$env_file")"
DOMAIN=other.example.com
write_env >/dev/null
admin_second="$(grep '^ADMIN_PASSWORD=' "$env_file")"
if [[ "$admin_first" != "$admin_second" ]]; then
    fail "second write_env rotated ADMIN_PASSWORD"
fi
if ! grep -q '^DOMAIN=other.example.com$' "$env_file"; then
    fail "second write_env did not update DOMAIN"
fi
rm -rf "$workdir"

bin="$(mktemp -d)"
log="$workdir-calls"
: > "$log"
cat > "$bin/iptables" <<EOF
#!/bin/sh
echo "iptables \$*" >> "$log"
if [ "\$1" = "-C" ]; then
    exit 1
fi
exit 0
EOF
cat > "$bin/ufw" <<EOF
#!/bin/sh
echo "ufw \$*" >> "$log"
exit 99
EOF
chmod +x "$bin/iptables" "$bin/ufw"
PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables apply_iptables_rules
if grep -q '^ufw ' "$log"; then
    fail "iptables mode called ufw"
fi
if ! grep -q 'iptables -I INPUT 1 -p tcp --dport 80 -j ACCEPT' "$log"; then
    fail "iptables mode did not open port 80"
fi
# A second run sees the rule and must not insert it again.
cat > "$bin/iptables" <<EOF
#!/bin/sh
echo "iptables \$*" >> "$log"
exit 0
EOF
chmod +x "$bin/iptables"
before="$(wc -l < "$log")"
PATH="$bin:$PATH" apply_iptables_rules
after="$(wc -l < "$log")"
if grep -q -- '-I INPUT' <(tail -n +"$((before + 1))" "$log"); then
    fail "second apply_iptables_rules inserted duplicate rules"
fi
if [[ "$after" -le "$before" ]]; then
    fail "second apply did not check existing rules"
fi

# Console port: old rules deleted, Caddy accepted, rest dropped, v4 and v6.
for tool in iptables ip6tables; do
    cat > "$bin/$tool" <<STUB
#!/bin/sh
echo "$tool \$*" >> "$log"
if [ "\$1" = "-S" ]; then
    echo "-A INPUT -s 172.16.0.0/12 -p tcp -m tcp --dport 8080 -j ACCEPT"
    echo "-A INPUT -p tcp -m tcp --dport 443 -j ACCEPT"
fi
exit 0
STUB
    chmod +x "$bin/$tool"
done
printf '#!/bin/sh\nexit 0\n' > "$bin/netfilter-persistent"
chmod +x "$bin/netfilter-persistent"
mark="$(wc -l < "$log")"
PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables MINIRAIL_PORT=8080 restrict_console_port
console_calls="$(tail -n +"$((mark + 1))" "$log")"
for expected in \
    'iptables -D INPUT -s 172.16.0.0/12 -p tcp -m tcp --dport 8080 -j ACCEPT' \
    'iptables -I INPUT 1 -p tcp --dport 8080 -j DROP' \
    "iptables -I INPUT 1 -s $CADDY_NET_IP -p tcp --dport 8080 -j ACCEPT" \
    'ip6tables -I INPUT 1 -p tcp --dport 8080 -j DROP'; do
    grep -qxF "$expected" <<<"$console_calls" || fail "console port rules missing: $expected"
done
if grep -q -- '-D INPUT.*dport 443' <<<"$console_calls"; then
    fail "restrict_console_port touched another port"
fi
drop_line="$(grep -nxF 'iptables -I INPUT 1 -p tcp --dport 8080 -j DROP' <<<"$console_calls" | cut -d: -f1)"
accept_line="$(grep -n -- "-s $CADDY_NET_IP" <<<"$console_calls" | cut -d: -f1)"
if [[ "$drop_line" -ge "$accept_line" ]]; then
    fail "Caddy ACCEPT must be inserted after DROP so it sits above it"
fi

if (DOMAIN="apps.example.com; rm -rf /" ACME_EMAIL=a@example.com; validate_inputs) >/dev/null 2>&1; then
    fail "validate_inputs accepted a bad DOMAIN"
fi
if (DOMAIN=apps.example.com ACME_EMAIL=$'a@example.com\nX=1'; validate_inputs) >/dev/null 2>&1; then
    fail "validate_inputs accepted a bad ACME_EMAIL"
fi
(DOMAIN=apps.example.com ACME_EMAIL=owner@example.com; validate_inputs) || fail "validate_inputs rejected valid input"

mark="$(wc -l < "$log")"
PATH="$bin:$PATH" MINIRAIL_FIREWALL=none setup_firewall
if tail -n +"$((mark + 1))" "$log" | grep -q iptables; then
    fail "firewall=none still called iptables"
fi

getent() { return 1; }
export -f getent
if ensure_user 2>"$log.err"; then
    fail "ensure_user succeeded without a docker group"
fi
unset -f getent

echo "vps setup checks passed"
rm -rf "$bin" "$log" "$log.err"
