#!/usr/bin/env bash
# Behaviour checks for bootstrap/vps-setup.sh. No root, no apt, no secrets printed.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$root/bootstrap/vps-setup.sh"
# shellcheck disable=SC1091
source "$root/bootstrap/minirail-firewall.sh"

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
for setting in KillMode=mixed TimeoutStopSec=2min; do
    grep -qx "$setting" "$root/bootstrap/minirail.service" || fail "systemd unit can cut a container restart short: no $setting"
done

unit_text="$(declare -f install_firewall_service)"
grep -qF 'Before=docker.service fail2ban.service' <<<"$unit_text" || fail "firewall unit not ordered Before docker and fail2ban"
if grep -qF 'After=docker.service' <<<"$unit_text"; then fail "firewall unit still After=docker.service"; fi
grep -qF 'After=netfilter-persistent.service' <<<"$unit_text" || fail "firewall unit not ordered After netfilter-persistent"
grep -qF 'PartOf=docker.service' <<<"$unit_text" || fail "firewall unit lost PartOf=docker.service"
grep -qF 'Restart=on-failure' <<<"$unit_text" || fail "firewall unit has no Restart=on-failure"
if grep -E '^\s*(ip6?tables) ' "$root/bootstrap/minirail-firewall.sh" | grep -vqE '(ip6?tables) -w '; then
    fail "firewall script has an iptables call without -w"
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
if ! grep -qx 'TRUSTED_PROXIES=172.30.254.2' "$env_file"; then
    fail "write_env did not set TRUSTED_PROXIES to the Caddy IP"
fi
rm -rf "$workdir"

bin="$(mktemp -d)"
log="$workdir-calls"
: > "$log"
cat > "$bin/iptables" <<EOF
#!/bin/sh
echo "iptables \$*" >> "$log"
if [ "\$2" = "-C" ]; then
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
if ! grep -q 'iptables -w -I INPUT 1 -p tcp --dport 80 -j ACCEPT' "$log"; then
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
if [ "\$2" = "-S" ]; then
    echo "-A INPUT -s 172.16.0.0/12 -p tcp -m tcp --dport 8080 -j ACCEPT"
    echo "-A INPUT -p tcp -m tcp --dport 443 -j ACCEPT"
fi
exit 0
STUB
    chmod +x "$bin/$tool"
done
for tool in iptables-save ip6tables-save; do
    cat > "$bin/$tool" <<'STUB'
#!/bin/sh
cat <<'RULES'
*filter
:INPUT ACCEPT [0:0]
:FORWARD DROP [0:0]
:DOCKER-USER - [0:0]
:f2b-sshd - [0:0]
-A INPUT -p tcp -m multiport --dports 22 -j f2b-sshd
-A INPUT -p tcp -m tcp --dport 8080 -j DROP
-A DOCKER-USER -d 169.254.169.254/32 -j DROP
-A FORWARD -j DOCKER-USER
COMMIT
RULES
STUB
    chmod +x "$bin/$tool"
done
ipv6_proc="$bin/if_inet6"
touch "$ipv6_proc"
export MINIRAIL_IPV6_PROC="$ipv6_proc"
mark="$(wc -l < "$log")"
PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables MINIRAIL_PORT=8080 restrict_console_port
console_calls="$(tail -n +"$((mark + 1))" "$log")"
for expected in \
    'iptables -w -D INPUT -s 172.16.0.0/12 -p tcp -m tcp --dport 8080 -j ACCEPT' \
    'iptables -w -I INPUT 1 -p tcp --dport 8080 -j DROP' \
    "iptables -w -I INPUT 1 -s $CADDY_NET_IP -p tcp --dport 8080 -j ACCEPT" \
    'iptables -w -I INPUT 1 -i lo -p tcp --dport 8080 -j ACCEPT' \
    'ip6tables -w -I INPUT 1 -p tcp --dport 8080 -j DROP' \
    'ip6tables -w -I INPUT 1 -i lo -p tcp --dport 8080 -j ACCEPT'; do
    grep -qxF "$expected" <<<"$console_calls" || fail "console port rules missing: $expected"
done
if grep -q -- '-D INPUT.*dport 443' <<<"$console_calls"; then
    fail "restrict_console_port touched another port"
fi
drop_line="$(grep -nxF 'iptables -w -I INPUT 1 -p tcp --dport 8080 -j DROP' <<<"$console_calls" | cut -d: -f1)"
accept_line="$(grep -n -- "-s $CADDY_NET_IP" <<<"$console_calls" | cut -d: -f1)"
if [[ "$drop_line" -ge "$accept_line" ]]; then
    fail "Caddy ACCEPT must be inserted after DROP so it sits above it"
fi
loopback_line="$(grep -nxF 'iptables -w -I INPUT 1 -i lo -p tcp --dport 8080 -j ACCEPT' <<<"$console_calls" | cut -d: -f1)"
if [[ "$loopback_line" -le "$drop_line" ]]; then
    fail "loopback ACCEPT must be inserted after DROP so it sits above it"
fi

# Metadata block: link-local range inserted once into DOCKER-USER when missing.
cat > "$bin/iptables" <<STUB
#!/bin/sh
echo "iptables \$*" >> "$log"
[ "\$2" = "-C" ] && exit 1
exit 0
STUB
mark="$(wc -l < "$log")"
PATH="$bin:$PATH" block_tenant_metadata_access
grep -qxF 'iptables -w -I DOCKER-USER 1 -d 169.254.0.0/16 -j DROP' <(tail -n +"$((mark + 1))" "$log") \
    || fail "metadata block not inserted into DOCKER-USER"
grep -qxF 'iptables -w -N DOCKER-USER' <(tail -n +"$((mark + 1))" "$log") \
    || fail "DOCKER-USER chain not created when missing"

# DNS to the Oracle resolver is accepted above the DROP; only port 53 is opened.
metadata_calls="$(tail -n +"$((mark + 1))" "$log")"
for proto in tcp udp; do
    dns_line="$(grep -nxF "iptables -w -I DOCKER-USER 1 -d 169.254.169.254 -p $proto --dport 53 -j ACCEPT" <<<"$metadata_calls" | cut -d: -f1)"
    drop_line="$(grep -nxF 'iptables -w -I DOCKER-USER 1 -d 169.254.0.0/16 -j DROP' <<<"$metadata_calls" | cut -d: -f1)"
    [[ -n "$dns_line" && -n "$drop_line" && "$dns_line" -gt "$drop_line" ]] \
        || fail "$proto DNS ACCEPT must be inserted after the DROP so it sits above it"
done
if grep -E 'DOCKER-USER.*-j ACCEPT' <<<"$metadata_calls" | grep -vq -- '--dport 53'; then
    fail "DOCKER-USER ACCEPT opens more than port 53"
fi

# Bad console ports are rejected before any iptables call.
cat > "$bin/iptables" <<STUB
#!/bin/sh
echo "iptables \$*" >> "$log"
exit 0
STUB
for bad_port in 80 1023 65536 abc 8080x 08080 02222; do
    mark="$(wc -l < "$log")"
    if PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables MINIRAIL_PORT="$bad_port" bash "$root/bootstrap/minirail-firewall.sh" >/dev/null 2>&1; then
        fail "firewall script accepted MINIRAIL_PORT='$bad_port'"
    fi
    [[ "$(wc -l < "$log")" -eq "$mark" ]] || fail "iptables called with MINIRAIL_PORT='$bad_port'"
    if (DOMAIN=apps.example.com ACME_EMAIL=a@example.com SSH_PORT=22 MINIRAIL_PORT="$bad_port" validate_inputs) >/dev/null 2>&1; then
        fail "vps-setup accepted MINIRAIL_PORT='$bad_port'"
    fi
done
mark="$(wc -l < "$log")"
if PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables MINIRAIL_PORT=2222 SSH_PORT=2222 bash "$root/bootstrap/minirail-firewall.sh" >/dev/null 2>&1; then
    fail "firewall script accepted MINIRAIL_PORT equal to SSH_PORT"
fi
[[ "$(wc -l < "$log")" -eq "$mark" ]] || fail "iptables called when MINIRAIL_PORT equals SSH_PORT"
if (DOMAIN=apps.example.com ACME_EMAIL=a@example.com SSH_PORT=2222 MINIRAIL_PORT=2222 validate_inputs) >/dev/null 2>&1; then
    fail "vps-setup accepted MINIRAIL_PORT equal to SSH_PORT"
fi
cat > "$bin/iptables" <<STUB
#!/bin/sh
echo "iptables \$*" >> "$log"
[ "\$2" = "-C" ] && exit 1
exit 0
STUB

# main applies the metadata block before any INPUT rule.
mark="$(wc -l < "$log")"
PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables main >/dev/null 2>&1 || true
first_call="$(tail -n +"$((mark + 1))" "$log" | grep -v ' -w -N ' | head -n 1)"
[[ "$first_call" == *DOCKER-USER* ]] || fail "metadata rule not applied first: $first_call"

# Mode none applies the container isolation rules and no host INPUT rule.
mark="$(wc -l < "$log")"
PATH="$bin:$PATH" MINIRAIL_FIREWALL=none bash "$root/bootstrap/minirail-firewall.sh" >/dev/null 2>&1 || fail "mode none failed"
none_calls="$(tail -n +"$((mark + 1))" "$log")"
grep -qxF 'iptables -w -I DOCKER-USER 1 -d 169.254.0.0/16 -j DROP' <<<"$none_calls" \
    || fail "mode none did not block metadata in DOCKER-USER"
for proto in tcp udp; do
    grep -qxF "iptables -w -I DOCKER-USER 1 -d 169.254.169.254 -p $proto --dport 53 -j ACCEPT" <<<"$none_calls" \
        || fail "mode none lost the $proto DNS exception"
done
if grep -q 'INPUT' <<<"$none_calls"; then
    fail "mode none touched host INPUT"
fi

# An ip6tables failure still applies every IPv4 rule, then fails the script.
cat > "$bin/ip6tables" <<STUB
#!/bin/sh
echo "ip6tables \$*" >> "$log"
exit 1
STUB
cat > "$bin/iptables" <<STUB
#!/bin/sh
echo "iptables \$*" >> "$log"
[ "\$2" = "-C" ] && exit 1
exit 0
STUB
mark="$(wc -l < "$log")"
if PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables bash "$root/bootstrap/minirail-firewall.sh" >/dev/null 2>&1; then
    fail "main exited zero although ip6tables failed"
fi
v6_failure_calls="$(tail -n +"$((mark + 1))" "$log")"
grep -qxF 'iptables -w -I DOCKER-USER 1 -d 169.254.0.0/16 -j DROP' <<<"$v6_failure_calls" \
    || fail "metadata rule skipped after ip6tables failure"
grep -qxF 'iptables -w -I INPUT 1 -p tcp --dport 8080 -j DROP' <<<"$v6_failure_calls" \
    || fail "IPv4 console DROP skipped after ip6tables failure"
cat > "$bin/ip6tables" <<STUB
#!/bin/sh
[ "\$2" = "-S" ] && exit 1
exit 0
STUB
if PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables bash "$root/bootstrap/minirail-firewall.sh" >/dev/null 2>&1; then
    fail "main exited zero although listing ip6tables rules failed"
fi
rm "$ipv6_proc"
mark="$(wc -l < "$log")"
PATH="$bin:$PATH" MINIRAIL_FIREWALL=iptables bash "$root/bootstrap/minirail-firewall.sh" >/dev/null 2>&1 || fail "main failed on a kernel without IPv6"
if tail -n +"$((mark + 1))" "$log" | grep -q '^ip6tables'; then
    fail "ip6tables called on a kernel without IPv6"
fi
touch "$ipv6_proc"

# The firewall runs from a root script and a systemd unit; rules.v4 is never touched.
fw_dir="$(mktemp -d)"
printf 'distro rules\n' > "$fw_dir/rules.v4"
printf '#!/bin/sh\necho "systemctl $*" >> "%s"\n' "$log" > "$bin/systemctl"
chmod +x "$bin/systemctl"
mark="$(wc -l < "$log")"
(
    MINIRAIL_FIREWALL_BIN="$fw_dir/minirail-firewall"
    MINIRAIL_FIREWALL_ENV="$fw_dir/etc/firewall.env"
    MINIRAIL_FIREWALL_UNIT="$fw_dir/minirail-firewall.service"
    DOCKER_DROPIN_DIR="$fw_dir/docker.service.d"
    PATH="$bin:$PATH"
    MINIRAIL_FIREWALL=iptables
    install_firewall_service
) >/dev/null
[[ -x "$fw_dir/minirail-firewall" ]] || fail "firewall script not installed executable"
grep -qx 'MINIRAIL_PORT=8080' "$fw_dir/etc/firewall.env" || fail "firewall env missing MINIRAIL_PORT"
for expected in 'Before=docker.service fail2ban.service' 'After=netfilter-persistent.service' 'PartOf=docker.service' 'Type=oneshot' \
    'RestartSec=5' "ExecStart=$fw_dir/minirail-firewall" 'WantedBy=multi-user.target'; do
    grep -qxF "$expected" "$fw_dir/minirail-firewall.service" || fail "firewall unit missing: $expected"
done
for expected in '[Service]' "EnvironmentFile=$fw_dir/etc/firewall.env" "ExecStartPre=$fw_dir/minirail-firewall"; do
    grep -qxF "$expected" "$fw_dir/docker.service.d/minirail-firewall.conf" || fail "docker drop-in missing: $expected"
done
grep -q 'enable minirail-firewall' <(tail -n +"$((mark + 1))" "$log") || fail "firewall unit not enabled"
[[ "$(cat "$fw_dir/rules.v4")" == "distro rules" ]] || fail "rules.v4 was modified"
if grep -rn 'rules\.v[46]\|iptables-save' "$root/bootstrap/vps-setup.sh" "$root/bootstrap/minirail-firewall.sh" \
    | grep -v '^[^:]*:[0-9]*:#' | grep -q .; then
    fail "setup scripts still reference rules.v4/rules.v6 or iptables-save outside comments"
fi
rm -rf "$fw_dir"

# A plain re-run keeps the console port of the first run; an explicit port updates app and firewall.
if (DOMAIN=apps.example.com ACME_EMAIL=a@example.com SSH_PORT=02222 MINIRAIL_PORT=2222 validate_inputs) >/dev/null 2>&1; then
    fail "vps-setup accepted SSH_PORT='02222'"
fi
port_dir="$(mktemp -d)"
port_env_file="$port_dir/.env"
install_with_port() {
    (
        MINIRAIL_PORT="$1"
        MINIRAIL_ENV_FILE="$port_env_file"
        MINIRAIL_FIREWALL_BIN="$port_dir/minirail-firewall"
        MINIRAIL_FIREWALL_ENV="$port_dir/firewall.env"
        MINIRAIL_FIREWALL_UNIT="$port_dir/minirail-firewall.service"
        DOCKER_DROPIN_DIR="$port_dir/docker.service.d"
        MINIRAIL_PASSWORD_FILE="$port_dir/password"
        PATH="$bin:$PATH"
        MINIRAIL_FIREWALL=iptables
        DOMAIN=apps.example.com
        ACME_EMAIL=a@example.com
        SSH_PORT=22
        printf 'secret\n' > "$MINIRAIL_PASSWORD_FILE"
        validate_inputs
        install_firewall_service
        write_env
    ) >/dev/null
}
install_with_port 9000
grep -qx 'MINIRAIL_PORT=9000' "$port_dir/firewall.env" || fail "first run did not write custom port to firewall env"
install_with_port ""
grep -qx 'MINIRAIL_PORT=9000' "$port_dir/firewall.env" || fail "re-run without MINIRAIL_PORT lost the custom port in firewall env"
grep -qx 'MINIRAIL_PORT=9000' "$port_env_file" || fail "re-run without MINIRAIL_PORT changed the service env"
install_with_port 9100
for file in "$port_dir/firewall.env" "$port_env_file"; do
    grep -qx 'MINIRAIL_PORT=9100' "$file" || fail "explicit port not written to $file"
done
grep -qx 'ADDR=:9100' "$port_env_file" || fail "explicit port not written to ADDR"
printf 'ADDR=127.0.0.1:9100\nMINIRAIL_PORT=9100\n' > "$port_env_file"
install_with_port 9200
grep -qx 'ADDR=127.0.0.1:9200' "$port_env_file" || fail "re-run dropped the ADDR host or did not update its port"
printf 'ADDR=[::1]:9200\nMINIRAIL_PORT=9200\n' > "$port_env_file"
install_with_port 9300
grep -qx 'ADDR=\[::1\]:9300' "$port_env_file" || fail "re-run dropped the IPv6 ADDR host"
rm -rf "$port_dir"

# Platform files must be world-readable (Caddy runs with cap_drop ALL) even under umask 077.
platform_dir="$(mktemp -d)"
printf '#!/bin/sh\nexit 0\n' > "$bin/chown"
chmod +x "$bin/chown"
(
    umask 077
    MINIRAIL_PLATFORM_DIR="$platform_dir"
    PATH="$bin:$PATH"
    install_platform_files
)
for file in platform.compose.yml Caddyfile Caddyfile.http; do
    [[ "$(stat -c %a "$platform_dir/$file" 2>/dev/null || stat -f %Lp "$platform_dir/$file")" == "644" ]] \
        || fail "$file is not mode 0644"
done
rm -rf "$platform_dir"

if (DOMAIN="apps.example.com; rm -rf /" ACME_EMAIL=a@example.com; validate_inputs) >/dev/null 2>&1; then
    fail "validate_inputs accepted a bad DOMAIN"
fi
if (DOMAIN=apps.example.com ACME_EMAIL=$'a@example.com\nX=1'; validate_inputs) >/dev/null 2>&1; then
    fail "validate_inputs accepted a bad ACME_EMAIL"
fi
(DOMAIN=apps.example.com ACME_EMAIL=owner@example.com; validate_inputs) || fail "validate_inputs rejected valid input"

mark="$(wc -l < "$log")"
warning_output="$(PATH="$bin:$PATH" MINIRAIL_FIREWALL=none main)"
[[ "$(grep -c WARNING <<<"$warning_output")" -ge 2 ]] || fail "firewall=none did not warn about console port and metadata"
if tail -n +"$((mark + 1))" "$log" | grep -q 'iptables.* INPUT'; then
    fail "firewall script in none mode touched host INPUT"
fi

ssh_dropin="$(mktemp -d)"
printf '#!/bin/sh\nexit 0\n' > "$bin/systemctl"
chmod +x "$bin/systemctl"
PATH="$bin:$PATH" SSH_PORT=22 SSH_SOCKET_DROPIN_DIR="$ssh_dropin" set_ssh_socket_port
[[ ! -e "$ssh_dropin/minirail.conf" ]] || fail "port 22 wrote a socket override"
PATH="$bin:$PATH" SSH_PORT=2222 SSH_SOCKET_DROPIN_DIR="$ssh_dropin" set_ssh_socket_port
grep -qx 'ListenStream=2222' "$ssh_dropin/minirail.conf" || fail "socket override missing ListenStream=2222"
rm -rf "$ssh_dropin"

network_layout="10.0.0.0/24|"
cat > "$bin/docker" <<STUB
#!/bin/sh
[ "\$1" = network ] && [ "\$2" = inspect ] || exit 0
[ -n "\$NETWORK_LAYOUT" ] || exit 1
echo "\$NETWORK_LAYOUT "
STUB
chmod +x "$bin/docker"
PATH="$bin:$PATH" NETWORK_LAYOUT="" require_expected_network || fail "absent network rejected"
PATH="$bin:$PATH" NETWORK_LAYOUT="$MINIRAIL_NET_SUBNET|$MINIRAIL_NET_IP_RANGE" require_expected_network || fail "expected network rejected"
if PATH="$bin:$PATH" NETWORK_LAYOUT="$network_layout" require_expected_network >/dev/null; then
    fail "old network layout accepted"
fi
rm -f "$bin/docker"

backup_functions="$(mktemp)"
sed '/^main "\$@"$/d' "$root/bootstrap/backup.sh" > "$backup_functions"
backup_dir="$(mktemp -d)"
touch "$backup_dir/postgres-old.sql.gz"
if (source "$backup_functions"; BACKUP_DIR="$backup_dir" BACKUP_SYNC_COMMAND=true sync_to_remote) >/dev/null 2>&1; then
    fail "backup sync ran with a plaintext archive present"
fi
rm -f "$backup_dir/postgres-old.sql.gz"
touch "$backup_dir/postgres-new.sql.gz.age"
(source "$backup_functions"; BACKUP_DIR="$backup_dir" BACKUP_SYNC_COMMAND=true sync_to_remote) >/dev/null \
    || fail "backup sync refused with only encrypted archives"
rm -rf "$backup_dir" "$backup_functions"

getent() { return 1; }
export -f getent
if ensure_user 2>"$log.err"; then
    fail "ensure_user succeeded without a docker group"
fi
unset -f getent

echo "vps setup checks passed"
rm -rf "$bin" "$log" "$log.err"
