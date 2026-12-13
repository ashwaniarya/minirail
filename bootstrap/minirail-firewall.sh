#!/usr/bin/env bash
# Re-applies minirail's host firewall rules. Installed as
# /usr/local/sbin/minirail-firewall and run by minirail-firewall.service at
# boot, after every docker restart, and once by vps-setup.sh. It only adds
# minirail's own rules and never rewrites the distro's rules files.
# Settings come from /etc/minirail/firewall.env.

set -euo pipefail

MINIRAIL_FIREWALL="${MINIRAIL_FIREWALL:-iptables}"
MINIRAIL_PORT="${MINIRAIL_PORT:-8080}"
CADDY_NET_IP="${CADDY_NET_IP:-172.30.254.2}"
SSH_PORT="${SSH_PORT:-22}"

main() {
    validate_ports
    case "$MINIRAIL_FIREWALL" in
        iptables)
            block_tenant_metadata_access
            apply_iptables_rules
            restrict_console_port
            ;;
        ufw)
            block_tenant_metadata_access
            ;;
        *)
            block_tenant_metadata_access
            echo "WARNING: MINIRAIL_FIREWALL=${MINIRAIL_FIREWALL}: metadata (169.254.0.0/16) is blocked for containers, but host INPUT is untouched."
            echo "WARNING: console port ${MINIRAIL_PORT} is NOT restricted. App containers and the internet can reach it over plain HTTP. Block it for every source except loopback and ${CADDY_NET_IP} in your host firewall; a cloud firewall cannot see container traffic."
            ;;
    esac
}

validate_ports() {
    if ! [[ "$MINIRAIL_PORT" =~ ^[1-9][0-9]{3,4}$ ]] || (( MINIRAIL_PORT < 1024 || MINIRAIL_PORT > 65535 )); then
        echo "MINIRAIL_PORT must be a number from 1024 to 65535."
        exit 1
    fi
    if [[ "$MINIRAIL_PORT" == "$SSH_PORT" ]]; then
        echo "MINIRAIL_PORT must differ from SSH_PORT."
        exit 1
    fi
}

# apply_iptables_rules inserts ACCEPTs at the top of INPUT so they win
# against a later REJECT. Re-running does not duplicate rules.
apply_iptables_rules() {
    allow_port tcp "$SSH_PORT"
    allow_port tcp 80
    allow_port tcp 443
    allow_port udp 443
}

allow_port() {
    local proto="$1"
    local port="$2"
    if iptables -w -C INPUT -p "$proto" --dport "$port" -j ACCEPT 2>/dev/null; then
        return 0
    fi
    iptables -w -I INPUT 1 -p "$proto" --dport "$port" -j ACCEPT
}

# restrict_console_port makes the console port default-deny on the host:
# every existing rule for it is removed, then only loopback and the Caddy
# container address (fixed by platform.compose.yml) are accepted and the rest
# is dropped, for IPv4 and IPv6. IPv4 is applied first; an IPv6 error then
# fails the script (fail closed) so systemd marks the unit failed. IPv6 is
# skipped only when the kernel has no IPv6. App containers share the minirail network
# but not Caddy's address.
restrict_console_port() {
    delete_console_port_rules iptables
    iptables -w -I INPUT 1 -p tcp --dport "$MINIRAIL_PORT" -j DROP
    iptables -w -I INPUT 1 -s "$CADDY_NET_IP" -p tcp --dport "$MINIRAIL_PORT" -j ACCEPT
    iptables -w -I INPUT 1 -i lo -p tcp --dport "$MINIRAIL_PORT" -j ACCEPT
    if [[ -e "${MINIRAIL_IPV6_PROC:-/proc/net/if_inet6}" ]]; then
        restrict_console_port_v6
    fi
}

restrict_console_port_v6() {
    delete_console_port_rules ip6tables
    ip6tables -w -I INPUT 1 -p tcp --dport "$MINIRAIL_PORT" -j DROP
    ip6tables -w -I INPUT 1 -i lo -p tcp --dport "$MINIRAIL_PORT" -j ACCEPT
}

delete_console_port_rules() {
    local firewall_command="$1"
    local rule
    local current_rules
    current_rules="$("$firewall_command" -w -S INPUT)"
    while read -r rule; do
        if [[ "$rule" == "-A INPUT "*" --dport ${MINIRAIL_PORT} "* ]]; then
            # shellcheck disable=SC2086
            "$firewall_command" -w ${rule/-A/-D}
        fi
    done <<<"$current_rules"
}

# block_tenant_metadata_access drops container traffic to the link-local range
# (cloud metadata serves instance credentials). DOCKER-USER is checked before
# Docker's own forwarding rules and survives Docker restarts.
block_tenant_metadata_access() {
    iptables -w -N DOCKER-USER 2>/dev/null || true
    if ! iptables -w -C DOCKER-USER -d 169.254.0.0/16 -j DROP 2>/dev/null; then
        iptables -w -I DOCKER-USER 1 -d 169.254.0.0/16 -j DROP
    fi
    # Oracle's resolver lives inside the blocked range; keep DNS, not metadata HTTP.
    local proto
    for proto in tcp udp; do
        if ! iptables -w -C DOCKER-USER -d 169.254.169.254 -p "$proto" --dport 53 -j ACCEPT 2>/dev/null; then
            iptables -w -I DOCKER-USER 1 -d 169.254.169.254 -p "$proto" --dport 53 -j ACCEPT
        fi
    done
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    main "$@"
fi
