#!/usr/bin/env bash

set -Eeuo pipefail
umask 077

die() {
    printf 'REFUSED: %s\n' "$*" >&2
    exit 1
}

[[ $# -ge 3 && $# -le 4 ]] ||
    die "usage: $0 COHORT TEST_BINARY RESULTS [CPU]"
[[ "$(uname -s)" == Linux && "$EUID" -eq 0 ]] ||
    die "requires root inside a disposable Linux test environment"
[[ "${EGRESSLAB_DISPOSABLE_TEST:-}" == 1 ]] ||
    die "disposable test environment must be explicitly confirmed"
[[ ! -L "$3" ]] || die "results directory already exists as a symlink"

COHORT="$1"
BIN="$(realpath -e -- "$2")"
RESULTS="$(realpath -m -- "$3")"
CPU="${4:-}"
REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
REPO_OWNER="$(stat -c '%u:%g' -- "$REPO")"
ANALYZER="$REPO/scripts/soak/route-kernel-acceptance.py"
WORKER="/usr/local/bin/egresslab-probe"

[[ -f "$BIN" && -x "$BIN" ]] || die "missing executable test binary"
[[ -f "$WORKER" && -x "$WORKER" ]] || die "missing installed probe worker"
[[ -f "$ANALYZER" ]] || die "missing acceptance analyzer"
[[ ! -e "$RESULTS" && ! -L "$RESULTS" ]] || die "results directory already exists"

# The documented disposable environment is required independently of these checks.
for namespace in net mnt; do
    current="$(readlink "/proc/self/ns/$namespace")"
    init="$(readlink "/proc/1/ns/$namespace")"
    [[ "$current" != "$init" ]] || die "expected private $namespace namespace"
done
[[ "$(findmnt -Urn -o FSTYPE,PROPAGATION --mountpoint /usr/local/bin)" == 'tmpfs private' ]] ||
    die "worker directory is not a private tmpfs mount"
# ip netns can make its own mount shared inside the private /run tree.
[[ "$(findmnt -Urn -o PROPAGATION --target /run)" == private &&
   "$(findmnt -Urn -o FSTYPE --target /run/netns)" == tmpfs ]] ||
    die "namespace inventory is not on tmpfs in a private /run tree"

KERNEL="$(uname -r)"
case "$COHORT" in
    wsl66-idle|wsl66-loaded)
        [[ "$KERNEL" == 6.6.* && "$KERNEL" == *microsoft* ]] ||
            die "expected WSL 6.6 kernel"
        ;;
    wsl515-idle)
        [[ "$KERNEL" == 5.15.* && "$KERNEL" == *microsoft* ]] ||
            die "expected WSL 5.15 kernel"
        ;;
    lima68-idle|lima68-loaded)
        [[ "$KERNEL" == 6.8.* ]] || die "expected Linux 6.8 kernel"
        ;;
    *) die "unknown cohort: $COHORT" ;;
esac

case "$COHORT" in
    *-loaded)
        [[ "$CPU" =~ ^[0-9]+$ ]] || die "loaded cohort requires a CPU index"
        taskset -c "$CPU" true || die "CPU index is not available in this environment"
        ;;
    *)
        [[ $# -eq 3 ]] || die "idle cohort cannot specify a CPU worker"
        ;;
esac

# mkdir is exclusive, including if another collector raced with the preflight.
mkdir -- "$RESULTS"
printf '1\n' > "$RESULTS/cohort.exit"

LOAD_PID=""
COLLECTOR_FAILED=0

check_load() {
    [[ -z "$LOAD_PID" ]] ||
        [[ "$(jobs -pr)" == "$LOAD_PID" && "$(ps -o state= -p "$LOAD_PID")" =~ ^[RSD]$ ]]
}

stop_load() {
    if [[ -n "$LOAD_PID" ]]; then
        # The worker is the only background job and may be stopped.
        kill -KILL %% 2>/dev/null || true
        wait "$LOAD_PID" 2>/dev/null || true
        LOAD_PID=""
    fi
}

trap stop_load EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The checkout's owner runs git: as root, git would run whatever the checkout's configuration names.
repo_git() {
    setpriv --reuid="${REPO_OWNER%:*}" --regid="${REPO_OWNER#*:}" --clear-groups --no-new-privs \
        env -i PATH="$PATH" HOME=/nonexistent GIT_CONFIG_NOSYSTEM=1 GIT_OPTIONAL_LOCKS=0 \
        git -C "$REPO" "$@"
}

record_environment() {
    date -u
    printf 'cohort=%s\ncpu_worker=%s\n' "$COHORT" "${CPU:-none}"

    uname -a
    go version
    nproc
    free -m
    ip -Version
    nft --version
    wg --version

    printf 'network_namespace='
    readlink /proc/self/ns/net
    printf 'mount_namespace='
    readlink /proc/self/ns/mnt

    repo_git rev-parse HEAD
    repo_git status --porcelain
    sha256sum -- "$BIN" "$WORKER"
    go version -m "$BIN" "$WORKER"
}

record_environment > "$RESULTS/environment-before.txt" 2>> "$RESULTS/collector.stderr"
sha256sum -- "$BIN" "$WORKER" > "$RESULTS/binaries.sha256"

if [[ "$COHORT" == *-loaded ]]; then
    taskset -c "$CPU" yes > /dev/null &
    LOAD_PID=$!
    sleep 1
    check_load || die "CPU worker failed to start"
    taskset -pc "$LOAD_PID" > "$RESULTS/load.txt"
fi

capture_inventory() {
    ip netns list > "$1.partial" 2>> "$RESULTS/collector.stderr" && mv -- "$1.partial" "$1"
}

capture_vm_state() {
    {
        date -u +%s.%N
        cat /proc/uptime /proc/loadavg
        head -n 1 /proc/stat
        for resource in cpu io memory; do
            printf '%s ' "$resource"
            head -n 1 "/proc/pressure/$resource" 2>/dev/null || printf 'unavailable\n'
        done
    } > "$1" 2>> "$RESULTS/collector.stderr" || true
}

TESTS='^(TestManagedRouteRealKernel|TestManagedTunnelRegistryRealKernel|TestNetNSRollbackAfterAttachRealKernel|TestNetNSRetirementRealKernel|TestUDPCookiePortReuseRealKernel)$'
export EGRESSLAB_TEST_REAL_KERNEL=1
export EGRESSLAB_TEST_REAL_ENTRY_WORKER=1

for ((i=1; i<=10; i++)); do
    prefix="$RESULTS/run-$(printf '%03d' "$i")"
    if ! check_load; then
        printf 'CPU worker stopped before run %d\n' "$i" >&2
        COLLECTOR_FAILED=1
        break
    fi
    if ! capture_inventory "$prefix.netns-before" || [[ -s "$prefix.netns-before" ]]; then
        printf 'Namespace inventory before run %d requires inspection\n' "$i" >&2
        COLLECTOR_FAILED=1
        break
    fi

    capture_vm_state "$prefix.vm-before"
    status=0
    go tool test2json -t -p egresslab-kernel "$BIN" \
        -test.v=test2json -test.count=1 -test.run "$TESTS" \
        > "$prefix.jsonl" 2> "$prefix.stderr" || status=$?
    printf '%s\n' "$status" > "$prefix.exit"
    capture_vm_state "$prefix.vm-after"
    printf '%s: run %d exit=%s\n' "$COHORT" "$i" "$status"

    if ! capture_inventory "$prefix.netns-after" || [[ -s "$prefix.netns-after" ]]; then
        printf 'Namespace inventory after run %d requires inspection\n' "$i" >&2
        COLLECTOR_FAILED=1
        break
    fi
    if ! check_load; then
        printf 'CPU worker stopped during run %d\n' "$i" >&2
        COLLECTOR_FAILED=1
        break
    fi
done

stop_load
if ! sha256sum -c "$RESULTS/binaries.sha256" > "$RESULTS/binary-verification.txt" 2>> "$RESULTS/collector.stderr"; then
    COLLECTOR_FAILED=1
fi
ANALYZER_STATUS=0
python3 -I -B "$ANALYZER" "$RESULTS" --runs 10 > "$RESULTS/acceptance.json" 2>> "$RESULTS/collector.stderr" ||
    ANALYZER_STATUS=$?
record_environment > "$RESULTS/environment-after.txt" 2>> "$RESULTS/collector.stderr"
if [[ "$ANALYZER_STATUS" -ne 0 || "$COLLECTOR_FAILED" -ne 0 ]]; then
    exit 1
fi
printf '0\n' > "$RESULTS/cohort.exit"
