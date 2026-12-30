#!/bin/sh
set -eu

allowlist="${EXEC_BOX_RESOLVED_EGRESS_ALLOWLIST:-/etc/agent-builder/egress.resolved}"
state_dir="${EXEC_BOX_EGRESS_STATE_DIR:-/egress-state}"
rules="${EXEC_BOX_EGRESS_RULES:-/scratch/agent-builder-egress.nft}"

fail() {
    printf 'TC-001 FAIL: %s\n' "$*" >&2
    mkdir -p "$state_dir"
    printf '%s\n' "$*" > "$state_dir/fail" 2>/dev/null || true
    exit 1
}

need() {
    command -v "$1" >/dev/null 2>&1 || fail "required egress tool unavailable: $1"
}

need nft

[ -f "$allowlist" ] || fail "resolved allowlist missing: $allowlist"
mkdir -p "$state_dir"

cr="$(printf '\r')"
elements=""
set -f
while IFS= read -r raw_line || [ -n "$raw_line" ]; do
    case "$raw_line" in
        *"$cr"*)
            set +f
            fail "resolved allowlist contains carriage return"
            ;;
    esac
    # shellcheck disable=SC2086
    set -- $raw_line
    [ "$#" -eq 0 ] && continue
    if [ "$#" -ne 3 ]; then
        set +f
        fail "resolved allowlist row must contain host, port, and IP"
    fi
    host="$1"
    port="$2"
    ip="$3"
    case "$host" in
        *[!A-Za-z0-9.-]*)
            set +f
            fail "resolved allowlist row has invalid hostname: $host"
            ;;
    esac
    case "$port" in
        ''|*[!0-9]*)
            set +f
            fail "resolved allowlist row has invalid port: $port"
            ;;
    esac
    if [ "$port" -lt 1 ] || [ "$port" -gt 65535 ]; then
        set +f
        fail "resolved allowlist row port out of range: $port"
    fi
    case "$ip" in
        *:*)
            set +f
            fail "IPv6 is fail-closed in the bootstrap egress filter: $ip"
            ;;
        *[!0-9.]*)
            set +f
            fail "resolved allowlist row has invalid IPv4 address: $ip"
            ;;
        *.*.*.*) ;;
        *)
            set +f
            fail "resolved allowlist row has invalid IPv4 address: $ip"
            ;;
    esac
    if [ -z "$elements" ]; then
        elements="$ip . $port"
    else
        elements="$elements, $ip . $port"
    fi
done < "$allowlist"
set +f

{
    # Declare empty table first so flush targets an existing table (idempotent on fresh netns)
    printf 'table inet agent_builder_egress { }\n'
    printf 'flush table inet agent_builder_egress\n'
    printf 'table inet agent_builder_egress {\n'
    if [ -n "$elements" ]; then
        printf '  set allowed_tcp4 {\n'
        printf '    type ipv4_addr . inet_service\n'
        printf '    flags interval\n'
        printf '    elements = { %s }\n' "$elements"
        printf '  }\n'
    fi
    printf '  chain output {\n'
    printf '    type filter hook output priority 0; policy drop;\n'
    printf '    oifname "lo" accept\n'
    printf '    ct state established,related accept\n'
    if [ -n "$elements" ]; then
        printf '    ip daddr . tcp dport @allowed_tcp4 accept\n'
    fi
    printf '    reject\n'
    printf '  }\n'
    printf '}\n'
} > "$rules"

nft -f "$rules" || fail 'nftables default-deny egress rules failed to apply'

printf 'TC-001 PASS: egress sidecar installed nftables default-deny output policy\n'
printf 'ready\n' > "$state_dir/ready"

# Exit immediately if EXEC_BOX_EGRESS_SIDECAR_TEST_EXIT is set (for testing)
[ -n "${EXEC_BOX_EGRESS_SIDECAR_TEST_EXIT:-}" ] && exit 0

while :; do
    sleep 3600
done
