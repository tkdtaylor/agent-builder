#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat <<'EOF'
Usage:
  containment/execution-box/run.sh [--worktree PATH] [--workload agent|dev] [--runtime runc|runsc|kata] [--gate-tools PATH] [--probe] [--egress-probe] [--egress-allowlist PATH] [--print-runtime-plan] [--print-egress-plan] [--print-toolchain-plan] [--name NAME] [--image IMAGE] [-- COMMAND...]

Runs a target repo worktree inside the rootless Podman execution-box profile.

Options:
  --worktree PATH          host repo worktree to mount at /work (default: current directory)
  --workload agent|dev     workload tier for default runtime mapping (default: agent)
  --runtime NAME           OCI runtime passed to Podman --runtime (overrides workload default)
  --gate-tools PATH        directory containing golangci-lint, dep-scan, and code-scanner (default: containment/execution-box/gate-tools)
  --probe                  run the runtime containment probe instead of an interactive shell
  --egress-probe           run the runtime egress allowlist probe
  --egress-allowlist PATH  plain-text host:port allowlist (default: containment/execution-box/egress.allowlist)
  --egress-allow-host H:P  allowlisted host:port expected to succeed during --egress-probe
  --egress-deny-host H:P   non-allowlisted host:port expected to fail during --egress-probe
  --egress-deny-ip H:P     direct IP literal host:port expected to fail during --egress-probe
  --print-runtime-plan     print selected runtime without requiring Podman
  --print-egress-plan      parse and print the allowlist without requiring Podman
  --print-toolchain-plan   validate and print the Gate toolchain plan without requiring Podman
  --name NAME              container name prefix (default: agent-builder-execution-box)
  --image IMAGE            image tag to build/use (default: localhost/agent-builder/execution-box:033)

Environment (storage quota):
  EXEC_BOX_STORAGE_SIZE    size string (default: 4G); empty string disables the quota silently (operator opt-out)
  EXEC_BOX_STORAGE_QUOTA_SUPPORTED  testability seam: set to "1" to force quota enforcement (XFS path),
                           set to "0" to force the graceful-degrade path (non-XFS), or leave unset to
                           run real detection via 'podman info'. Never set this in production.
EOF
}

die() {
    printf 'execution-box: %s\n' "$*" >&2
    exit 1
}

box_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
worktree="$(pwd)"
probe=false
egress_probe=false
print_runtime_plan=false
print_egress_plan=false
print_toolchain_plan=false
name="agent-builder-execution-box"
image="${EXEC_BOX_IMAGE:-localhost/agent-builder/execution-box:033}"
workload="${EXEC_BOX_WORKLOAD:-agent}"
runtime_override="${EXEC_BOX_RUNTIME:-}"
runtime_source="default"
[ -n "$runtime_override" ] && runtime_source="env"
egress_allowlist="${EXEC_BOX_EGRESS_ALLOWLIST:-$box_dir/egress.allowlist}"
gate_tools="${EXEC_BOX_GATE_TOOLS:-$box_dir/gate-tools}"
gate_tool_mount="/opt/agent-builder/gate-tools"
gate_tool_path="$gate_tool_mount:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
egress_allow_host="${EXEC_BOX_EGRESS_PROBE_ALLOW_HOST:-api.github.com:443}"
egress_deny_host="${EXEC_BOX_EGRESS_PROBE_DENY_HOST:-example.com:443}"
egress_deny_ip="${EXEC_BOX_EGRESS_PROBE_DENY_IP:-1.1.1.1:443}"

while [ "$#" -gt 0 ]; do
    case "$1" in
        --worktree)
            [ "$#" -ge 2 ] || die '--worktree requires a path'
            worktree="$2"
            shift 2
            ;;
        --workload)
            [ "$#" -ge 2 ] || die '--workload requires agent or dev'
            workload="$2"
            shift 2
            ;;
        --runtime)
            [ "$#" -ge 2 ] || die '--runtime requires a value'
            runtime_override="$2"
            runtime_source="flag"
            shift 2
            ;;
        --gate-tools)
            [ "$#" -ge 2 ] || die '--gate-tools requires a path'
            gate_tools="$2"
            shift 2
            ;;
        --probe)
            probe=true
            shift
            ;;
        --egress-probe)
            egress_probe=true
            shift
            ;;
        --egress-allowlist)
            [ "$#" -ge 2 ] || die '--egress-allowlist requires a path'
            egress_allowlist="$2"
            shift 2
            ;;
        --egress-allow-host)
            [ "$#" -ge 2 ] || die '--egress-allow-host requires a host:port value'
            egress_allow_host="$2"
            shift 2
            ;;
        --egress-deny-host)
            [ "$#" -ge 2 ] || die '--egress-deny-host requires a host:port value'
            egress_deny_host="$2"
            shift 2
            ;;
        --egress-deny-ip)
            [ "$#" -ge 2 ] || die '--egress-deny-ip requires a host:port value'
            egress_deny_ip="$2"
            shift 2
            ;;
        --print-runtime-plan)
            print_runtime_plan=true
            shift
            ;;
        --print-egress-plan)
            print_egress_plan=true
            shift
            ;;
        --print-toolchain-plan)
            print_toolchain_plan=true
            shift
            ;;
        --name)
            [ "$#" -ge 2 ] || die '--name requires a value'
            name="$2"
            shift 2
            ;;
        --image)
            [ "$#" -ge 2 ] || die '--image requires a value'
            image="$2"
            shift 2
            ;;
        --help|-h)
            usage
            exit 0
            ;;
        --)
            shift
            break
            ;;
        -*)
            die "unknown option: $1"
            ;;
        *)
            break
            ;;
    esac
done

validate_mount_path() {
    local path_val="$1"
    local label="$2"

    case "$path_val" in
        *,*)
            die "$label path must not contain ',' (invalid for Podman --mount): $path_val"
            ;;
        *$'\n'*|*$'\r'*)
            die "$label path must not contain newline characters: $path_val"
            ;;
    esac
}

validate_mount_path "$worktree" "worktree"
validate_mount_path "$gate_tools" "Gate toolchain"

default_runtime_for_workload() {
    case "$1" in
        agent)
            printf 'runsc'
            ;;
        dev)
            printf 'runc'
            ;;
        *)
            die "unknown workload tier: $1"
            ;;
    esac
}

validate_runtime_name() {
    case "$1" in
        runc|runsc|kata)
            ;;
        *)
            die "unknown OCI runtime: $1"
            ;;
    esac
}

resolve_runtime() {
    local selected

    case "$workload" in
        agent|dev)
            ;;
        *)
            die "unknown workload tier: $workload"
            ;;
    esac

    if [ -n "$runtime_override" ]; then
        selected="$runtime_override"
    else
        selected="$(default_runtime_for_workload "$workload")"
    fi
    validate_runtime_name "$selected"
    printf '%s' "$selected"
}

print_runtime_plan_file() {
    printf 'TC-016 PLAN: workload=%s runtime=%s source=%s\n' "$workload" "$runtime" "$runtime_source"
}

required_mounted_gate_tools() {
    # dep-scan replaced the `gods` go-wrapper as the gate's supply-chain scanner
    # (ADR 034): the gate calls dep-scan directly rather than the go-drop-in.
    printf '%s\n' golangci-lint dep-scan code-scanner
}

resolve_gate_tools() {
    validate_mount_path "$gate_tools" "Gate toolchain"
    [ -d "$gate_tools" ] || die "Gate toolchain directory does not exist: $gate_tools"
    gate_tools="$(cd "$gate_tools" && pwd)"
    validate_mount_path "$gate_tools" "Gate toolchain"

    local tool
    while read -r tool; do
        [ -n "$tool" ] || continue
        [ -x "$gate_tools/$tool" ] || die "missing Gate tool $tool in $gate_tools"
    done <<EOF
$(required_mounted_gate_tools)
EOF
}

tool_version_line() {
    local tool="$1"
    local path="$2"
    local version

    version="$("$path" --version 2>&1 | sed -n '1p' || true)"
    [ -n "$version" ] || version="path-only"
    printf 'TC-002 PLAN: %s version=%s\n' "$tool" "$version"
}

print_toolchain_plan_file() {
    local tool

    printf 'TC-001 PLAN: base-image go on PATH\n'
    printf 'TC-001 PLAN: base-image gofmt on PATH\n'
    while read -r tool; do
        [ -n "$tool" ] || continue
        printf 'TC-001 PLAN: mount %s=%s\n' "$tool" "$gate_tools/$tool"
        tool_version_line "$tool" "$gate_tools/$tool"
    done <<EOF
$(required_mounted_gate_tools)
EOF
    printf 'TC-002 PLAN: mounted Gate tools are read-only at %s and require no in-box network fetch\n' "$gate_tool_mount"
}

validate_runtime_available() {
    local runtime_name="$1"
    local known_runtimes

    known_runtimes="$(podman info --format '{{json .Host.OCIRuntimes}}' 2>/dev/null || true)"
    if [ -n "$known_runtimes" ]; then
        case "$known_runtimes" in
            *\""$runtime_name"\"*)
                return 0
                ;;
        esac
    fi

    if command -v "$runtime_name" >/dev/null 2>&1; then
        return 0
    fi

    die "OCI runtime unavailable to Podman or PATH: $runtime_name"
}

# detect_storage_quota_supported: returns 0 (supported) or 1 (not supported).
# Checks whether the rootless overlay container store's backing filesystem
# can enforce per-container size quotas via --storage-opt size=...
#
# Testability seam: if EXEC_BOX_STORAGE_QUOTA_SUPPORTED is set to "1" or "0",
# that value short-circuits the real detection. Never set this in production.
detect_storage_quota_supported() {
    # Testability seam: override real detection if the env var is set.
    case "${EXEC_BOX_STORAGE_QUOTA_SUPPORTED:-}" in
        1)
            return 0
            ;;
        0)
            return 1
            ;;
    esac

    # Real detection: parse the graph-driver name and backing FS from podman info.
    # Podman's overlay driver only supports --storage-opt size= on XFS backing stores.
    local graph_driver graph_root backing_fs
    graph_driver="$(podman info --format '{{.Store.GraphDriverName}}' 2>/dev/null || true)"
    graph_root="$(podman info --format '{{.Store.GraphRoot}}' 2>/dev/null || true)"

    # If we can't determine the driver, err on the side of omitting the flag.
    [ -n "$graph_driver" ] || return 1
    [ "$graph_driver" = "overlay" ] || return 1

    # Determine the backing filesystem of the graph root.
    if [ -n "$graph_root" ]; then
        backing_fs="$(stat -f -c '%T' "$graph_root" 2>/dev/null || true)"
        case "$backing_fs" in
            xfs)
                return 0
                ;;
        esac
    fi

    return 1
}

runtime="$(resolve_runtime)"

if [ "$print_runtime_plan" = true ]; then
    print_runtime_plan_file
    exit 0
fi

trim() {
    local value="$1"
    value="${value#"${value%%[![:space:]]*}"}"
    value="${value%"${value##*[![:space:]]}"}"
    printf '%s' "$value"
}

validate_host_port() {
    local value="$1"
    local label="$2"
    local host port

    case "$value" in
        *://*|*/*|*\\*|*\**|*/*|*%*|*' '*|*$'\t'*|*$'\n'*|*$'\r'*)
            die "$label must be plain host:port, got: $value"
            ;;
        *:*)
            host="${value%:*}"
            port="${value##*:}"
            ;;
        *)
            die "$label must include an explicit port: $value"
            ;;
    esac

    [ -n "$host" ] || die "$label has an empty host"
    [ -n "$port" ] || die "$label has an empty port"
    if [[ ! "$host" =~ ^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$ ]]; then
        die "$label has an invalid hostname: $host"
    fi
    case "$host" in
        [0-9]*.[0-9]*.[0-9]*.[0-9]*)
            die "$label does not accept IP literals: $host"
            ;;
    esac
    case "$port" in
        ''|*[!0-9]*)
            die "$label has a non-numeric port: $port"
            ;;
    esac
    [ "$port" -ge 1 ] && [ "$port" -le 65535 ] || die "$label port out of range: $port"

    printf '%s %s\n' "$(printf '%s' "$host" | tr '[:upper:]' '[:lower:]')" "$port"
}

validate_probe_target() {
    local value="$1"
    local label="$2"
    local host port

    case "$value" in
        *:*)
            host="${value%:*}"
            port="${value##*:}"
            ;;
        *)
            die "$label must include an explicit port: $value"
            ;;
    esac
    [ -n "$host" ] || die "$label has an empty host"
    [ -n "$port" ] || die "$label has an empty port"
    case "$port" in
        ''|*[!0-9]*)
            die "$label has a non-numeric port: $port"
            ;;
    esac
    [ "$port" -ge 1 ] && [ "$port" -le 65535 ] || die "$label port out of range: $port"
}

parse_allowlist() {
    local source_file="$1"
    local target_file="$2"
    local line_no=0

    [ -f "$source_file" ] || die "egress allowlist does not exist: $source_file"
    : > "$target_file"

    while IFS= read -r raw_line || [ -n "$raw_line" ]; do
        line_no=$((line_no + 1))
        case "$raw_line" in
            *$'\r'*|*$'\n'*)
                die "malformed egress allowlist entry at $source_file:$line_no: newline or carriage return not allowed"
                ;;
        esac
        line="$(trim "${raw_line%%#*}")"
        [ -z "$line" ] && continue
        case "$raw_line" in
            *'#'*) ;;
            *) die "malformed egress allowlist entry at $source_file:$line_no: missing justification comment" ;;
        esac
        validate_host_port "$line" "malformed egress allowlist entry at $source_file:$line_no" >> "$target_file"
    done < "$source_file"

    sort -u "$target_file" -o "$target_file"
}

print_egress_plan_file() {
    local parsed_file="$1"

    printf 'TC-001 PLAN: defaultAction=deny enforcement=dns-hosts+nftables\n'
    if [ ! -s "$parsed_file" ]; then
        printf 'TC-001 PLAN: empty allowlist; total egress deny\n'
        return 0
    fi
    while read -r host port; do
        printf 'TC-001 PLAN: allow %s:%s\n' "$host" "$port"
    done < "$parsed_file"
}

resolve_egress_plan() {
    local parsed_file="$1"
    local resolved_file="$2"
    local add_hosts_file="$3"
    local host port ips ip

    : > "$resolved_file"
    : > "$add_hosts_file"
    while read -r host port; do
        ips="$(getent ahostsv4 "$host" | awk '/STREAM/ { print $1 }' | sort -u || true)"
        [ -n "$ips" ] || die "egress allowlist host did not resolve to IPv4: $host"
        while read -r ip; do
            [ -n "$ip" ] || continue
            printf '%s %s %s\n' "$host" "$port" "$ip" >> "$resolved_file"
            printf '%s:%s\n' "$host" "$ip" >> "$add_hosts_file"
        done <<EOF
$ips
EOF
    done < "$parsed_file"
    sort -u "$resolved_file" -o "$resolved_file"
    sort -u "$add_hosts_file" -o "$add_hosts_file"
}

parsed_allowlist="$(mktemp)"
cleanup_tmp() {
    rm -f "$parsed_allowlist"
}
trap cleanup_tmp EXIT
parse_allowlist "$egress_allowlist" "$parsed_allowlist"
validate_probe_target "$egress_allow_host" '--egress-allow-host'
validate_probe_target "$egress_deny_host" '--egress-deny-host'
validate_probe_target "$egress_deny_ip" '--egress-deny-ip'

if [ "$print_egress_plan" = true ]; then
    print_egress_plan_file "$parsed_allowlist"
    exit 0
fi

if [ "$print_toolchain_plan" = true ]; then
    resolve_gate_tools
    print_toolchain_plan_file
    exit 0
fi

if [ "$probe" = true ] && [ "$egress_probe" = true ]; then
    die '--probe and --egress-probe are mutually exclusive'
fi

validate_mount_path "$worktree" "worktree"
[ -d "$worktree" ] || die "worktree does not exist: $worktree"
worktree="$(cd "$worktree" && pwd)"
validate_mount_path "$worktree" "worktree"

resolve_gate_tools

if [ "$(id -u)" -eq 0 ]; then
    die 'refusing to run as root; use rootless Podman as an unprivileged user'
fi

command -v podman >/dev/null 2>&1 || die 'podman unavailable on PATH'
podman info >/dev/null 2>&1 || die 'podman info failed; rootless Podman is unavailable for this user'
validate_runtime_available "$runtime"

cpus="${EXEC_BOX_CPUS:-2}"
memory="${EXEC_BOX_MEMORY:-2g}"
pids_limit="${EXEC_BOX_PIDS_LIMIT:-256}"
scratch_size="${EXEC_BOX_SCRATCH_SIZE:-512m}"
shm_size="${EXEC_BOX_SHM_SIZE:-64m}"
storage_size="${EXEC_BOX_STORAGE_SIZE-4G}"
host_uid="$(id -u)"
host_gid="$(id -g)"

# Determine whether the per-container overlay size quota is enforceable on this host.
# See ADR 027: the quota is a secondary anti-DoS control; it degrades gracefully on
# non-XFS backing stores rather than preventing the box from starting.
storage_quota_supported=false
if detect_storage_quota_supported; then
    storage_quota_supported=true
fi

podman build \
    --tag "$image" \
    --file "$box_dir/Containerfile" \
    "$box_dir" >/dev/null

container_name="${name}-$(date +%s)-$$"
common_args=(
    --name "$container_name"
    --label agent-builder.profile=execution-box
    --label "agent-builder.workload=$workload"
    --label "agent-builder.runtime=$runtime"
    --runtime "$runtime"
    --userns=keep-id
    --user "$host_uid:$host_gid"
    --workdir /work
    --read-only
    --cap-drop=all
    --security-opt=no-new-privileges
    --cpus "$cpus"
    --memory "$memory"
    --pids-limit "$pids_limit"
    --shm-size "$shm_size"
    --env HOME=/scratch/home
    --env TMPDIR=/scratch
    --env XDG_CACHE_HOME=/scratch/cache
    --env "EXEC_BOX_WORKLOAD=$workload"
    --env "EXEC_BOX_RUNTIME=$runtime"
    --env "PATH=$gate_tool_path"
    --mount "type=bind,source=$worktree,target=/work,rw,relabel=private"
    --mount "type=bind,source=$gate_tools,target=$gate_tool_mount,ro,relabel=private"
    --tmpfs "/scratch:rw,noexec,nosuid,nodev,mode=1777,size=$scratch_size"
)

# Conditionally add the per-container writable-layer disk quota (ADR 027).
# - Enforceable host AND non-empty EXEC_BOX_STORAGE_SIZE: apply the quota exactly.
# - Non-enforceable host AND non-empty EXEC_BOX_STORAGE_SIZE: omit the flag,
#   emit a WARNING naming the degraded control, continue (box still launches).
# - Empty EXEC_BOX_STORAGE_SIZE (operator opt-out): omit silently, no WARNING.
if [ "$storage_quota_supported" = true ] && [ -n "$storage_size" ]; then
    common_args+=(--storage-opt "size=$storage_size")
elif [ "$storage_quota_supported" = false ] && [ -n "$storage_size" ]; then
    printf 'execution-box: WARNING: per-container writable-layer disk quota (--storage-opt size) unavailable on this host (backing filesystem does not support overlay size enforcement); running without disk quota.\n' >&2
fi

if [ "$probe" = true ]; then
    cid="$(podman create "${common_args[@]}" "$image" /usr/local/bin/execution-box-probe)" \
        || die "podman create failed: container did not start (exit $?)"
    cleanup_probe() {
        podman rm -f "$cid" >/dev/null 2>&1 || true
        cleanup_tmp
    }
    trap cleanup_probe EXIT

    inspect="$(podman inspect --format '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.PidsLimit}} {{.HostConfig.ShmSize}}' "$cid")"
    printf 'TC-003 HOST: %s\n' "$inspect"
    # Validate the load-bearing numeric limits (NanoCpus, Memory, PidsLimit, ShmSize).
    # These must be set (non-zero) and PidsLimit must not be -1 (unlimited).
    # StorageOpt is NOT inspected here: podman 5.x does not expose .HostConfig.StorageOpt
    # portably (field absent in InspectContainerHostConfig on ext4 hosts — ADR 027).
    # Storage-quota state is reported from the launcher's enforceability detection instead.
    _ncpus="$(printf '%s' "$inspect" | awk '{print $1}')"
    _mem="$(printf '%s' "$inspect" | awk '{print $2}')"
    _pids="$(printf '%s' "$inspect" | awk '{print $3}')"
    _shm="$(printf '%s' "$inspect" | awk '{print $4}')"

    [ "$_ncpus" != "0" ] || die "TC-003 FAIL: host inspect NanoCpus is 0 (CPU quota not set): $inspect"
    [ "$_mem"   != "0" ] || die "TC-003 FAIL: host inspect Memory is 0 (memory quota not set): $inspect"
    [ "$_pids"  != "-1" ] || die "TC-003 FAIL: host inspect PidsLimit is -1 (no PID limit): $inspect"
    [ "$_shm"   != "0" ] || die "TC-003 FAIL: host inspect ShmSize is 0 (shm size not set): $inspect"

    if [ "$storage_quota_supported" = true ] && [ -n "$storage_size" ]; then
        # Quota was applied by this launcher (storage_quota_supported=true AND size non-empty).
        printf 'TC-003 PASS: host inspect shows explicit cpu/memory/pids/shm limits; storage quota applied (size=%s)\n' "$storage_size"
    else
        # Quota not enforced on this host (non-XFS or operator opt-out) — graceful degrade.
        printf 'TC-003 PASS: host inspect shows explicit cpu/memory/pids/shm limits (storage quota not enforced on this host)\n'
    fi
    runtime_inspect="$(podman inspect --format '{{.OCIRuntime}}' "$cid")"
    printf 'TC-016 HOST: workload=%s runtime=%s\n' "$workload" "$runtime_inspect"
    [ "$runtime_inspect" = "$runtime" ] || die "TC-016 FAIL: host inspect runtime=$runtime_inspect expected $runtime"
    _probe_rc=0
    podman start --attach "$cid" || _probe_rc=$?
    if [ "$_probe_rc" -eq 125 ]; then
        die "podman start failed: container did not start (exit 125)"
    elif [ "$_probe_rc" -ne 0 ]; then
        die "probe failed: in-box probe exited non-zero (exit $_probe_rc)"
    fi
    exit 0
fi

egress_state="$(mktemp -d)"
validate_mount_path "$egress_state" "egress-state"
# Under --userns=keep-id, sidecar root maps to a host subuid (e.g., 100000) that
# cannot write a host-owned 0700 dir. Make world-writable so the mapped sidecar can
# write ready/fail markers; host and workload read via other-read perms. The egress-state
# dir is a per-run secret-free mktemp, rm -rf'd on exit (see ADR 029).
chmod 0777 "$egress_state"
resolved_allowlist="$egress_state/resolved-egress.allowlist"
add_hosts_file="$egress_state/add-hosts"
resolve_egress_plan "$parsed_allowlist" "$resolved_allowlist" "$add_hosts_file"

# Resolve the egress workload runtime: on the rootless egress path, the workload must
# run under runc because gVisor's gofer cannot join a rootless pod's keep-id userns.
# See ADR 030. If the operator explicitly passed --runtime runsc, fail loudly rather
# than silently downgrading.
egress_runtime="$runtime"
if [ "$runtime" = "runsc" ] && [ "$runtime_source" != "default" ]; then
    die "explicit --runtime runsc is incompatible with the rootless egress path: gVisor's gofer cannot join a rootless pod's user namespace (ADR 030). Use --runtime runc for the egress path, or run without --egress-probe for a standalone runsc workload."
fi
if [ "$runtime" = "runsc" ] && [ "$runtime_source" = "default" ]; then
    egress_runtime="runc"
fi

pod_name="${container_name}-pod"
sidecar_name="${container_name}-egress"
cleanup_egress() {
    podman pod rm -f "$pod_name" >/dev/null 2>&1 || true
    rm -rf "$egress_state"
    cleanup_tmp
}
trap cleanup_egress EXIT

# Build pod_add_host_args from the resolved allowlist entries so --add-host is
# declared on the pod (infra container) rather than the workload member. The pod
# resolves allowlisted destinations while the workload runs --dns none.
pod_add_host_args=()
while read -r add_host; do
    [ -n "$add_host" ] || continue
    pod_add_host_args+=(--add-host "$add_host")
done < "$add_hosts_file"

podman pod create \
    --name "$pod_name" \
    --label agent-builder.profile=execution-box \
    --label agent-builder.egress=default-deny \
    --userns=keep-id \
    ${pod_add_host_args[@]+"${pod_add_host_args[@]}"} >/dev/null \
    || die "podman pod create failed: egress pod did not start (exit $?)"

podman run -d \
    --name "$sidecar_name" \
    --pod "$pod_name" \
    --label agent-builder.profile=execution-box-egress \
    --user 0:0 \
    --read-only \
    --cap-drop=all \
    --cap-add=NET_ADMIN \
    --security-opt=no-new-privileges \
    --mount "type=bind,source=$resolved_allowlist,target=/etc/agent-builder/egress.resolved,ro,relabel=private" \
    --mount "type=bind,source=$egress_state,target=/egress-state,rw,relabel=private" \
    --tmpfs "/scratch:rw,noexec,nosuid,nodev,mode=1777,size=16m" \
    "$image" /usr/local/bin/execution-box-egress-sidecar >/dev/null \
    || die "podman run failed: egress sidecar did not start (exit $?)"

for _ in $(seq 1 100); do
    if [ -f "$egress_state/ready" ]; then
        break
    fi
    if [ -f "$egress_state/fail" ]; then
        podman logs "$sidecar_name" >&2 || true
        die 'egress sidecar failed before workload start'
    fi
    sleep 0.1
done

[ -f "$egress_state/ready" ] || {
    podman logs "$sidecar_name" >&2 || true
    die 'egress sidecar did not become ready'
}

# Build egress workload_args as a filtered copy of common_args with:
# - --userns=keep-id removed (rootless pod members inherit the userns from the pod's
#   infra container, declared on podman pod create above). Non-pod paths keep
#   --userns=keep-id via common_args unchanged (--probe, plain workload run).
# - --runtime VALUE and --label agent-builder.runtime=VALUE substituted with egress_runtime
#   (resolved to runc on the rootless egress path per ADR 030). This ensures the workload
#   carries the correct runtime substitution while common_args and non-egress paths are
#   unchanged.
workload_args=()
_skip_next_arg=false
_pending_label=false
for _arg in "${common_args[@]}"; do
    # Skip --userns=keep-id entirely.
    [ "$_arg" = "--userns=keep-id" ] && continue

    # If the previous arg was --runtime, skip this one (the original runtime value);
    # we re-add --runtime "$egress_runtime" below.
    if [ "$_skip_next_arg" = true ]; then
        _skip_next_arg=false
        continue
    fi

    # `--label` and its value are two separate array elements. Defer the `--label` so we
    # can inspect its value: drop the agent-builder.runtime=VALUE pair (re-added below with
    # egress_runtime) but keep every other label intact.
    if [ "$_pending_label" = true ]; then
        _pending_label=false
        case "$_arg" in
            agent-builder.runtime=*) : ;;                      # drop the stale runtime label
            *) workload_args+=(--label "$_arg") ;;
        esac
        continue
    fi
    if [ "$_arg" = "--label" ]; then
        _pending_label=true
        continue
    fi

    # Detect --runtime and mark to skip its value on the next iteration.
    if [ "$_arg" = "--runtime" ]; then
        _skip_next_arg=true
        continue
    fi

    workload_args+=("$_arg")
done
unset _arg _skip_next_arg _pending_label

# Add the egress-specific runtime and label.
workload_args+=(
    --runtime "$egress_runtime"
    --label "agent-builder.runtime=$egress_runtime"
    --pod "$pod_name"
    --dns none
    --mount "type=bind,source=$egress_state,target=/egress-state,ro,relabel=private"
)

if [ "$egress_probe" = true ]; then
    _egress_probe_rc=0
    podman run --rm \
        "${workload_args[@]}" \
        --env "EXEC_BOX_EGRESS_PROBE_ALLOW_HOST=$egress_allow_host" \
        --env "EXEC_BOX_EGRESS_PROBE_DENY_HOST=$egress_deny_host" \
        --env "EXEC_BOX_EGRESS_PROBE_DENY_IP=$egress_deny_ip" \
        "$image" /usr/local/bin/execution-box-egress-probe \
        || _egress_probe_rc=$?
    if [ "$_egress_probe_rc" -eq 125 ]; then
        die "podman run (egress-probe) failed: container did not start (exit 125)"
    fi
    exit "$_egress_probe_rc"
fi

if [ "$#" -eq 0 ]; then
    set -- /bin/sh
fi

tty_args=(-i)
if [ -t 0 ]; then
    tty_args=(-i -t)
fi

_workload_rc=0
podman run --rm "${tty_args[@]}" "${workload_args[@]}" "$image" "$@" || _workload_rc=$?
if [ "$_workload_rc" -eq 125 ]; then
    die "podman run failed: container did not start (exit 125)"
fi
exit "$_workload_rc"
