#!/usr/bin/env bash
# Root-side helper control and sampling for the soak and dual-tunnel runs, as root in the WSL
# distribution. It never prints a key, a config, an endpoint or an egress address.
set -u

SOCK=/run/egresslab/helper.sock
BIN=/usr/local/bin
BINS="egresslab-helper egresslab-helperctl egresslab-probe egresslab-proxy-dial egresslab-lab-recover egresslab-agent"
# install-runtime.py's receipt and maintenance lock: install refuses a runtime it manages and holds
# the lock as it does, against a helper or an offline vault command starting meanwhile.
RECEIPT=/etc/egresslab/installation.json
MAINTENANCE=/var/lib/egresslab/maintenance
MAINTENANCE_LOCK=$MAINTENANCE/maintenance.lock
TRANSACTION=$MAINTENANCE/transaction.json
IMPORT=/var/lib/egresslab/vault/import.conf
# install-runtime.py's uninstall marker: written before it removes anything, removed last.
UNINSTALL_MARKER=/var/lib/egresslab/uninstall.pending
# Ownership markers: one left may stand for a namespace without a name that still lives.
MARKERS=/run/egresslab/netns
# One run at a time: lock RUN_ID makes this directory, and only unlock RUN_ID removes it. A run that
# ended without unlocking keeps it until a person checks the runtime and unlocks with its ID. On disk,
# not under /run: WSL stops an idle VM, and a lock on tmpfs would vanish with it.
LOCK=/var/lib/egresslab/runner.lock
# The helper start-helper started, as "PID STARTTIME BOOT_ID": stop-helper stops only that process. A
# PID and start time recorded in another boot name nothing now, however alike.
RUNNER_PID=$LOCK/helper.pid
BOOT_ID=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null)
RUN_ID='^[A-Za-z0-9][A-Za-z0-9._-]{7,63}$'
NUMBER='^[0-9]+$'
LAB_NAMESPACE='^egresslab-lab-[0-9a-f]{16}$'

lock_holder() { cat "$LOCK/run" 2>/dev/null; }

require_number() {
  [[ ${2:-} =~ $NUMBER ]] || { echo "invalid $1" >&2; exit 2; }
}

# Exclusive, on descriptor 9 until this script exits; the file stays empty, as install-runtime.py requires.
lock_maintenance() {
  mkdir -p -m 0755 "${MAINTENANCE%/*}" || return 1
  [ -d "$MAINTENANCE" ] || mkdir -m 0700 "$MAINTENANCE" || return 1
  if [ -L "$MAINTENANCE" ] || [ -L "$MAINTENANCE_LOCK" ]; then
    echo "refused: a symbolic link in $MAINTENANCE"; return 1
  fi
  umask 077
  exec 9<> "$MAINTENANCE_LOCK" || return 1
  flock -n -x 9 || { echo "refused: runtime maintenance in progress ($MAINTENANCE_LOCK)"; return 1; }
}

require_no_uninstall() {
  if [ -e "$UNINSTALL_MARKER" ] || [ -L "$UNINSTALL_MARKER" ]; then
    echo "refused: runtime uninstall is interrupted; resume it with install-runtime.py"
    return 1
  fi
  return 0
}

require_lock() {
  [[ ${1:-} =~ $RUN_ID ]] || { echo "invalid RUN_ID" >&2; exit 2; }
  [ "$(lock_holder)" = "$1" ] || { echo "refused: run $1 does not hold the runner lock"; exit 1; }
}

# Counts lines matching an extended regex; fails, with no output, when the command fails.
count_matching() {
  local pattern=$1 out
  shift
  out=$("$@") || return 1
  printf '%s\n' "$out" | grep -E -c -- "$pattern"
  return 0
}

count_markers() {
  local out
  # A dangling link is unreadable, never an absent directory.
  [ -e "$MARKERS" ] || [ -L "$MARKERS" ] || { echo 0; return 0; }
  [ -d "$MARKERS" ] || return 1
  out=$(find -H "$MARKERS" -mindepth 1 -maxdepth 1 -name '*.json') || return 1
  printf '%s' "$out" | grep -c .
  return 0
}

# pgrep exits 1 for none and 2 or more for an error.
count_processes() {
  local out
  out=$(pgrep -u "$1")
  [ $? -le 1 ] || return 1
  printf '%s' "$out" | grep -c .
  return 0
}

# Field 22 of /proc/PID/stat, after the command name, which may hold spaces or parentheses.
proc_start() {
  local stat fields
  stat=$(cat "/proc/$1/stat" 2>/dev/null) || return 1
  read -r -a fields <<< "${stat##*) }"
  echo "${fields[19]}"
}

# PID's start time if it is alive and not a zombie, whatever it runs. A PID with the start time
# start-helper wrote is that start-helper: still bash before its exec, then the helper.
live_start() {
  local pid=$1 stat fields
  [[ $pid =~ ^[0-9]+$ ]] || return 1
  stat=$(cat "/proc/$pid/stat" 2>/dev/null) || return 1
  read -r -a fields <<< "${stat##*) }"
  [ "${fields[0]}" != Z ] || return 1
  echo "${fields[19]}"
}

helper_start() {
  local start
  start=$(live_start "$1") || return 1
  [ "$(readlink "/proc/$1/exe" 2>/dev/null)" = /usr/local/bin/egresslab-helper ] || return 1
  echo "$start"
}

# Pin the process before checking its identity, so a PID reused after the check cannot receive a signal.
signal_syncount() {
  python3 -I - "$1" "$2" "$3" "${4:-TERM}" <<'PY'
import os
from pathlib import Path
import select
import signal
import sys

pid, start, boot, first_signal = sys.argv[1:]
if Path('/proc/sys/kernel/random/boot_id').read_text().strip() != boot:
    sys.exit(0)
try:
    fd = os.pidfd_open(int(pid))
except ProcessLookupError:
    sys.exit(0)
try:
    try:
        fields = Path(f'/proc/{pid}/stat').read_text().rsplit(') ', 1)[1].split()
    except FileNotFoundError:
        sys.exit(0)
    if fields[19] != start or fields[0] == 'Z':
        sys.exit(0)
    poll = select.poll()
    poll.register(fd, select.POLLIN)
    if first_signal == 'TERM':
        signal.pidfd_send_signal(fd, signal.SIGTERM)
        if poll.poll(10000):
            sys.exit(0)
    signal.pidfd_send_signal(fd, signal.SIGKILL)
    if not poll.poll(1000):
        sys.exit(2)
    sys.exit(3)
except ProcessLookupError:
    sys.exit(0)
finally:
    os.close(fd)
PY
}

read_syncount() {
  read -r pid start boot extra < "$pidfile" || return 1
  [[ ${pid:-} =~ ^[1-9][0-9]*$ && ${start:-} =~ ^[0-9]+$ && -n ${boot:-} && -z ${extra:-} ]]
}

case "${1:-}" in
lock)
  # lock RUN_ID: refused while any run holds the lock.
  run=${2:-}
  [[ $run =~ $RUN_ID ]] || { echo "invalid RUN_ID" >&2; exit 2; }
  # The helper's vault check refuses a /var/lib/egresslab that group or others can write.
  mkdir -p -m 0755 "${LOCK%/*}" || exit 1
  if ! mkdir -m 0700 "$LOCK" 2>/dev/null; then
    holder=$(lock_holder)
    echo "refused: run ${holder:-unknown} holds the runner lock"
    exit 1
  fi
  echo "$run" > "$LOCK/run" || { rmdir "$LOCK"; exit 1; }
  echo "locked" ;;

unlock)
  # unlock RUN_ID: only the run that holds the lock, and only once the helper it started is gone.
  [ -d "$LOCK" ] || { echo "no lock"; exit 0; }
  run=${2:-}
  require_lock "$run"
  if [ -e "$RUNNER_PID" ]; then
    read -r pid start boot < "$RUNNER_PID"
    if [ -z "${start:-}" ]; then echo "refused: $RUNNER_PID has no start time"; exit 1; fi
    if [ -z "${boot:-}" ] || [ -z "$BOOT_ID" ]; then echo "refused: no boot ID to compare"; exit 1; fi
    if [ "$boot" = "$BOOT_ID" ] && [ "$(live_start "$pid")" = "$start" ]; then
      echo "refused: the helper run $run started still runs"; exit 1
    fi
  fi
  rm -f "$RUNNER_PID" "$LOCK/run" && rmdir "$LOCK" || exit 1
  echo "unlocked" ;;

start-helper)
  # start-helper RUN_ID LOG UID GID [SLOTS] [trace]: returns when the helper exits. Only the run that
  # holds the lock, once per run. exec keeps this shell's PID and start time, written to RUNNER_PID first.
  require_lock "${2:-}"
  log=$3 uid=${4:-} gid=${5:-}
  require_number UID "$uid"
  require_number GID "$gid"
  if pidof egresslab-helper >/dev/null; then echo "refused: a helper is running" >&2; exit 1; fi
  if [ -e "$RUNNER_PID" ]; then echo "refused: run $2 already started a helper" >&2; exit 1; fi
  require_no_uninstall >&2 || exit 1
  extra=()
  case "${6:-}" in
    "") ;;
    1|2|4|8) extra+=(-experimental-tunnel-slots "$6") ;;
    *) echo "invalid SLOTS: $6" >&2; exit 2 ;;
  esac
  case "${7:-}" in
    "") ;;
    trace) extra+=(-trace-proxy-dial) ;;
    *) echo "expected trace, not: $7" >&2; exit 2 ;;
  esac
  probe_uid=$(id -u egresslab-probe) && probe_gid=$(id -g egresslab-probe) &&
    proxy_uid=$(id -u egresslab-proxy) && proxy_gid=$(id -g egresslab-proxy) ||
    { echo "the egresslab-probe or egresslab-proxy user is missing" >&2; exit 1; }
  start=$(proc_start $$) || exit 1
  [ -n "$BOOT_ID" ] || { echo "the boot ID is unreadable" >&2; exit 1; }
  (set -C; echo "$$ $start $BOOT_ID" > "$RUNNER_PID") 2>/dev/null || { echo "refused: run $2 already started a helper" >&2; exit 1; }
  exec /usr/local/bin/egresslab-helper -uid "$uid" -gid "$gid" \
    -auth-public-key-file /etc/egresslab/helper-auth.pub -enable-lab-lifecycle -enable-vault -enable-tunnel \
    -enable-multi-probe -probe-uid "$probe_uid" -probe-gid "$probe_gid" \
    -enable-proxy -proxy-uid "$proxy_uid" -proxy-gid "$proxy_gid" "${extra[@]}" \
    >>"$log" 2>&1 ;;

install)
  # install SRC BACKUP, development only: the runtime binaries into BIN over no leftovers, after
  # copying the installed set to BACKUP unless it exists; a failed copy stays in BACKUP.partial.
  src=${2:?SRC} backup=${3:?BACKUP}
  for b in $BINS; do [ -f "$src/$b" ] || { echo "missing $src/$b"; exit 1; }; done
  lock_maintenance || exit 1
  require_no_uninstall || exit 1
  if [ -e "$RECEIPT" ] || [ -L "$RECEIPT" ]; then
    echo "refused: $RECEIPT exists: install-runtime.py manages this runtime; upgrade it with install-runtime.py"
    exit 1
  fi
  if [ -e "$TRANSACTION" ] || [ -L "$TRANSACTION" ]; then
    echo "refused: an install-runtime.py transaction is interrupted; resume or roll it back with install-runtime.py"
    exit 1
  fi
  # Without a RUN_ID, precheck also refuses while any run holds the lock.
  bash "$0" precheck || { echo "refused: leftovers"; exit 1; }
  if [ ! -d "$backup" ]; then
    [ -e "$backup.partial" ] && { echo "refused: $backup.partial exists"; exit 1; }
    install -d -m 0700 "$backup.partial" || exit 1
    for b in $BINS; do
      cp -p "$BIN/$b" "$backup.partial/$b" || { echo "backup of $b failed"; exit 1; }
    done
    mv "$backup.partial" "$backup" || exit 1
    echo "backup: $(sha256sum "$backup/egresslab-helper" | cut -c1-8) helper in $backup"
  fi
  for b in $BINS; do
    install -o root -g root -m 0755 "$src/$b" "$BIN/$b" ||
      { echo "install of $b failed: the runtime is mixed; restore it from $backup"; exit 1; }
    echo "$(sha256sum "$BIN/$b" | cut -c1-8)  $b"
  done ;;

stage)
  # stage PROFILE_ID FILE: FILE (a WireGuard config) into the vault for PROFILE_ID, with no helper
  # running; the import copy is removed whatever happens.
  profile=$2 file=$3
  if [ -d "$LOCK" ]; then echo "refused: run $(lock_holder) holds the runner lock"; exit 1; fi
  if pidof egresslab-helper >/dev/null; then echo "refused: helper running"; exit 1; fi
  if [ -e "$IMPORT" ]; then echo "refused: import.conf exists"; exit 1; fi
  require_no_uninstall || exit 1
  install -o root -g root -m 0600 "$file" "$IMPORT" || exit 1
  trap 'rm -f "$IMPORT"' EXIT
  trap 'exit 1' INT TERM HUP
  if ! /usr/local/bin/egresslab-helper vault-stage "$profile"; then
    rm -f "$IMPORT"
    echo "vault-stage failed; import.conf removed"
    exit 1
  fi
  if [ -e "$IMPORT" ]; then rm -f "$IMPORT"; echo "import.conf was left; removed"; fi ;;

inventory)
  netns=$(count_matching '^egresslab-(lab|hop)-' ip netns list) || { echo "unreadable: ip netns list"; exit 1; }
  tables=$(count_matching egresslab nft list tables) || { echo "unreadable: nft list tables"; exit 1; }
  wg=$(count_matching . ip -o link show type wireguard) || { echo "unreadable: ip link"; exit 1; }
  echo "netns $netns tables $tables wg $wg helpers $(pidof egresslab-helper | wc -w)" \
    "import $([ -e "$IMPORT" ] && echo yes || echo no)" ;;

syncount-start)
  # syncount-start OUT PORT LABEL=NAMESPACE...: syn-count.py lab mode in the background, one at a
  # time; it holds the namespaces until syncount-stop, which must come before the labs are deleted.
  out=${2:?OUT}
  pidfile=/run/egresslab-syncount.pid
  [ -n "$BOOT_ID" ] || { echo "refused: boot ID unavailable"; exit 1; }
  if [ -e "$pidfile" ]; then
    read_syncount || { echo "refused: invalid counter identity"; exit 1; }
    if [ "$boot" = "$BOOT_ID" ] && [ "$(live_start "$pid")" = "$start" ]; then echo "refused: already counting"; exit 1; fi
  fi
  shift
  setsid nohup python3 -I "$(dirname "$0")/syn-count.py" lab "$@" > "$out.log" 2>&1 < /dev/null &
  pid=$!
  start=$(live_start "$pid") || { cat "$out.log"; exit 1; }
  printf '%s %s %s\n' "$pid" "$start" "$BOOT_ID" > "$pidfile" || exit 1
  for _ in $(seq 1 50); do
    if grep -q '^ready' "$out.log" 2>/dev/null; then cat "$out.log"; exit 0; fi
    [ "$(live_start "$pid")" = "$start" ] || break
    sleep 0.1
  done
  # Not ready: it must not stay, holding the namespaces.
  signal_syncount "$pid" "$start" "$BOOT_ID" KILL
  result=$?
  if [ "$result" -eq 0 ] || [ "$result" -eq 3 ]; then rm -f "$pidfile"; fi
  cat "$out.log"; exit 1 ;;

syncount-stop)
  pidfile=/run/egresslab-syncount.pid
  [ -e "$pidfile" ] || { echo "not counting"; exit 0; }
  [ -n "$BOOT_ID" ] && read_syncount || { echo "refused: invalid counter identity"; exit 1; }
  signal_syncount "$pid" "$start" "$boot"
  result=$?
  if [ "$result" -eq 0 ] || [ "$result" -eq 3 ]; then rm -f "$pidfile"; fi
  case "$result" in
    0) echo "stopped" ;;
    3) echo "killed after 10 s"; exit 1 ;;
    *) echo "counter shutdown could not be confirmed"; exit 1 ;;
  esac ;;

syncount-show)
  # syncount-show OUT: the count (times only, no address or port).
  cat "${2:?OUT}" ;;

wait-helper)
  for _ in $(seq 1 75); do [ -S "$SOCK" ] && exit 0; sleep 0.2; done
  exit 1 ;;

stop-helper)
  # stop-helper RUN_ID: stops only the helper start-helper started for the run that holds the lock;
  # any other helper is refused, never signalled.
  require_lock "${2:-}"
  if [ ! -e "$RUNNER_PID" ]; then
    if pidof egresslab-helper >/dev/null; then echo "refused: a helper this script did not start is running"; exit 1; fi
    echo "no helper"; exit 0
  fi
  read -r pid start boot < "$RUNNER_PID"
  if [ -z "$start" ]; then echo "refused: $RUNNER_PID has no start time"; exit 1; fi
  if [ -z "${boot:-}" ] || [ -z "$BOOT_ID" ]; then echo "refused: no boot ID to compare"; exit 1; fi
  if [ "$boot" != "$BOOT_ID" ]; then
    if pidof egresslab-helper >/dev/null; then echo "refused: the running helper is not the one started"; exit 1; fi
    rm -f "$RUNNER_PID"; echo "already stopped (started before a restart)"; exit 0
  fi
  for _ in $(seq 1 25); do
    [ "$(live_start "$pid")" = "$start" ] && [ "$(helper_start "$pid")" != "$start" ] || break
    sleep 0.2
  done
  if [ "$(helper_start "$pid")" != "$start" ]; then
    if [ "$(live_start "$pid")" = "$start" ]; then echo "refused: the helper run $2 started has not started yet"; exit 1; fi
    if pidof egresslab-helper >/dev/null; then echo "refused: the running helper is not the one started"; exit 1; fi
    rm -f "$RUNNER_PID"; echo "already stopped"; exit 0
  fi
  kill -TERM "$pid"
  for _ in $(seq 1 150); do
    if [ "$(helper_start "$pid")" != "$start" ]; then rm -f "$RUNNER_PID"; echo "stopped"; exit 0; fi
    sleep 0.2
  done
  echo "still running after 30 s"; exit 1 ;;

precheck)
  # precheck [RUN_ID]: refuses to start over anything left from an earlier run, or when it cannot
  # tell; and while the lock is held, unless by RUN_ID.
  if [ -d "$LOCK" ] && { [ -z "${2:-}" ] || [ "$(lock_holder)" != "$2" ]; }; then
    echo "refused: run $(lock_holder) holds the runner lock"
    exit 1
  fi
  if pidof egresslab-helper >/dev/null ||
     [ -e "$SOCK" ] ||
     [ -e "$IMPORT" ]; then
    echo "refused: existing runtime state"
    exit 1
  fi

  namespaces=$(ip netns list) || exit 1
  tables=$(nft list tables) || exit 1

  if printf '%s\n' "$namespaces" |
     grep -Eq '^egresslab-(lab|hop)-'; then
    echo "refused: existing lab namespace"
    exit 1
  fi

  if printf '%s\n' "$tables" |
     grep -Eq 'egresslab_(ul|xd)_'; then
    echo "refused: existing underlay table"
    exit 1
  fi

  markers=$(count_markers) || { echo "unreadable: ownership markers"; exit 1; }
  if [ "$markers" != 0 ]; then
    echo "refused: existing ownership marker"
    exit 1
  fi

  echo "precheck clean"
  ;;

leftovers)
  # Fails, printing what it could not read, rather than count an unreadable list as none.
  netns=$(count_matching '^egresslab-(lab|hop)-' ip netns list) || { echo "unreadable: ip netns list"; exit 1; }
  tables=$(count_matching 'egresslab_(ul|xd)_' nft list tables) || { echo "unreadable: nft list tables"; exit 1; }
  probes=$(count_processes egresslab-probe) || { echo "unreadable: pgrep egresslab-probe"; exit 1; }
  proxies=$(count_processes egresslab-proxy) || { echo "unreadable: pgrep egresslab-proxy"; exit 1; }
  markers=$(count_markers) || { echo "unreadable: ownership markers"; exit 1; }
  echo "namespaces=$netns tables=$tables probe_processes=$probes proxy_processes=$proxies socket=$([ -e $SOCK ] && echo 1 || echo 0) markers=$markers" ;;

sample)
  # helpers,rss_kb,fds,threads,namespaces,proxy_processes: the resources are those of the only helper.
  netns=$(count_matching '^egresslab-(lab|hop)-' ip netns list) || { echo "unreadable: ip netns list"; exit 1; }
  proxies=$(count_processes egresslab-proxy) || { echo "unreadable: pgrep egresslab-proxy"; exit 1; }
  pid=$(pidof egresslab-helper)
  if [ "$pid" != "${pid% *}" ]; then
    echo "$(wc -w <<< "$pid"),0,0,0,$netns,$proxies"
  elif [ -n "$pid" ]; then
    rss=$(awk '/^VmRSS:/ {print $2}' "/proc/$pid/status" 2>/dev/null)
    threads=$(awk '/^Threads:/ {print $2}' "/proc/$pid/status" 2>/dev/null)
    fds=$(ls "/proc/$pid/fd" 2>/dev/null | wc -l)
    if [ -z "$rss" ] || [ -z "$threads" ]; then echo "unreadable: helper $pid"; exit 1; fi
    echo "1,$rss,$fds,$threads,$netns,$proxies"
  else
    echo "0,0,0,0,$netns,$proxies"
  fi ;;

soak-sample)
  # sample's six fields, the underlay tables, then the helper's PID:STARTTIME, "none" or "multiple"
  # (dual-tunnel-soak.py).
  s=$(bash "$0" sample) || { echo "$s"; exit 1; }
  tables=$(count_matching 'egresslab_(ul|xd)_' nft list tables) || { echo "unreadable: nft list tables"; exit 1; }
  pids=$(pidof egresslab-helper)
  case $pids in
    "") echo "$s,$tables,none" ;;
    *" "*) echo "$s,$tables,multiple" ;;
    *) start=$(helper_start "$pids") && echo "$s,$tables,$pids:$start" || echo "$s,$tables,none" ;;
  esac ;;

logcounts)
  # logcounts LOG FROM_LINE: counts in the helper log after FROM_LINE, as key=value pairs.
  log=$2 from=${3:-}
  require_number FROM_LINE "$from"
  tail -n +"$((from + 1))" "$log" | awk '
    /Egress monitor healthy/ {healthy++}
    /health not renewed/ {soft++; if (/pin confirmed by/) pin_confirmed++}
    /WALL_CLOCK_STEPPED|wall clock stepped/ {clock++}
    /Egress monitor fault/ {monitor_fault++}
    /Traffic window fault/ {window_fault++}
    /Authorization paused/ {auth_paused++}
    /proxy stream ended after/ {
      ended++
      reason = $0; sub(/.*proxy stream ended after [0-9hms.]+: /, "", reason); sub(/ \(up .*/, "", reason)
      gsub(/[^a-z]+/, "_", reason); reasons[reason]++
    }
    END {
      printf "healthy=%d soft=%d pin_confirmed=%d clock=%d monitor_fault=%d window_fault=%d auth_paused=%d ended=%d",
        healthy, soft, pin_confirmed, clock, monitor_fault, window_fault, auth_paused, ended
      for (r in reasons) printf " end_%s=%d", r, reasons[r]
      printf "\n"
    }' ;;

loglines)
  wc -l < "$2" ;;

linkdown)
  # Takes the lab's wg0 down from the root namespace, as a dropped tunnel would.
  [[ ${2:-} =~ $LAB_NAMESPACE ]] || { echo "invalid lab namespace" >&2; exit 2; }
  ip -n "$2" link set wg0 down && echo "wg0 down in $2" ;;

clocksteps)
  # clocksteps SECONDS: prints every wall-clock step of more than 50 ms against monotonic time.
  require_number SECONDS "${2:-}"
  exec python3 -I -c '
import sys, time
end = time.monotonic() + float(sys.argv[1])
prev = time.time() - time.monotonic()
while time.monotonic() < end:
    time.sleep(0.1)
    off = time.time() - time.monotonic()
    if abs(off - prev) > 0.05:
        print(time.strftime("%Y-%m-%dT%H:%M:%S"), "%+.3f" % (off - prev), flush=True)
    prev = off
' "$2" ;;

*)
  echo "usage: $0 lock|unlock|start-helper|wait-helper|stop-helper|precheck|leftovers|sample|soak-sample|logcounts|loglines|linkdown|clocksteps|install|stage|inventory|syncount-start|syncount-stop|syncount-show" >&2
  echo "install is for development runtimes only: install and upgrade a release runtime with install-runtime.py" >&2
  exit 2 ;;
esac
