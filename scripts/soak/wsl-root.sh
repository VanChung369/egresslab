#!/usr/bin/env bash
# Root-side helper control and sampling for the soak and dual-tunnel runs (windows-wsl.ps1,
# dual-wsl-run.ps1), run as root in the WSL distribution. It never prints a key, a config, an
# endpoint or an egress address: hashes, stage metadata and counts only.
set -u

SOCK=/run/egresslab/helper.sock
BINS="egresslab-helper egresslab-helperctl egresslab-probe egresslab-proxy-dial egresslab-lab-recover egresslab-agent"
IMPORT=/var/lib/egresslab/vault/import.conf

case "${1:-}" in
start-helper)
  # start-helper LOG UID GID [SLOTS] [trace]: the helper with every flag the proxy needs, plus
  # -experimental-tunnel-slots SLOTS (1, 2, 4 or 8) and -trace-proxy-dial; returns when it exits.
  log=$2 uid=$3 gid=$4
  extra=()
  case "${5:-}" in
    "") ;;
    1|2|4|8) extra+=(-experimental-tunnel-slots "$5") ;;
    *) echo "invalid SLOTS: $5" >&2; exit 2 ;;
  esac
  case "${6:-}" in
    "") ;;
    trace) extra+=(-trace-proxy-dial) ;;
    *) echo "expected trace, not: $6" >&2; exit 2 ;;
  esac
  exec /usr/local/bin/egresslab-helper -uid "$uid" -gid "$gid" \
    -auth-public-key-file /etc/egresslab/helper-auth.pub -enable-lab-lifecycle -enable-vault -enable-tunnel \
    -enable-multi-probe -probe-uid "$(id -u egresslab-probe)" -probe-gid "$(id -g egresslab-probe)" \
    -enable-proxy -proxy-uid "$(id -u egresslab-proxy)" -proxy-gid "$(id -g egresslab-proxy)" "${extra[@]}" \
    >>"$log" 2>&1 ;;

install)
  # install SRC BACKUP: the six runtime binaries from SRC into /usr/local/bin, over no leftovers;
  # the installed set is copied to BACKUP first unless BACKUP exists. Any failure stops it, and
  # BACKUP only appears complete (a failed copy stays in BACKUP.partial).
  src=${2:?SRC} backup=${3:?BACKUP}
  for b in $BINS; do [ -f "$src/$b" ] || { echo "missing $src/$b"; exit 1; }; done
  bash "$0" precheck || { echo "refused: leftovers"; exit 1; }
  if [ ! -d "$backup" ]; then
    [ -e "$backup.partial" ] && { echo "refused: $backup.partial exists"; exit 1; }
    install -d -m 0700 "$backup.partial" || exit 1
    for b in $BINS; do
      cp -p "/usr/local/bin/$b" "$backup.partial/$b" || { echo "backup of $b failed"; exit 1; }
    done
    mv "$backup.partial" "$backup" || exit 1
    echo "backup: $(sha256sum "$backup/egresslab-helper" | cut -c1-8) helper in $backup"
  fi
  for b in $BINS; do
    install -o root -g root -m 0755 "$src/$b" "/usr/local/bin/$b" ||
      { echo "install of $b failed: the runtime is mixed; restore it from $backup"; exit 1; }
    echo "$(sha256sum "/usr/local/bin/$b" | cut -c1-8)  $b"
  done ;;

stage)
  # stage PROFILE_ID FILE: FILE (a WireGuard config) into the vault for PROFILE_ID, with no helper
  # running; the import copy is removed whatever happens.
  profile=$2 file=$3
  if pidof egresslab-helper >/dev/null; then echo "refused: helper running"; exit 1; fi
  if [ -e "$IMPORT" ]; then echo "refused: import.conf exists"; exit 1; fi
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
  echo "netns $(ip netns list | grep -c '^egresslab-lab-') tables $(nft list tables | grep -c egresslab)" \
    "wg $(ip -o link show type wireguard | wc -l) helpers $(pidof egresslab-helper | wc -w)" \
    "import $([ -e "$IMPORT" ] && echo yes || echo no)" ;;

syncount-start)
  # syncount-start OUT PORT LABEL=NAMESPACE...: syn-count.py lab mode in the background, one at a
  # time; it holds the namespaces until syncount-stop, which must come before the labs are deleted.
  out=${2:?OUT}
  pidfile=/run/egresslab-syncount.pid
  if [ -e "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then echo "refused: already counting"; exit 1; fi
  shift
  setsid nohup python3 -I "$(dirname "$0")/syn-count.py" lab "$@" > "$out.log" 2>&1 < /dev/null &
  echo $! > "$pidfile"
  for _ in $(seq 1 50); do
    if grep -q '^ready' "$out.log" 2>/dev/null; then cat "$out.log"; exit 0; fi
    kill -0 "$(cat "$pidfile")" 2>/dev/null || break
    sleep 0.1
  done
  # Not ready: it must not stay, holding the namespaces.
  kill -KILL "$(cat "$pidfile")" 2>/dev/null
  rm -f "$pidfile"
  cat "$out.log"; exit 1 ;;

syncount-stop)
  pidfile=/run/egresslab-syncount.pid
  [ -e "$pidfile" ] || { echo "not counting"; exit 0; }
  pid=$(cat "$pidfile")
  kill -TERM "$pid" 2>/dev/null
  for _ in $(seq 1 100); do
    if ! kill -0 "$pid" 2>/dev/null; then rm -f "$pidfile"; echo "stopped"; exit 0; fi
    sleep 0.1
  done
  kill -KILL "$pid" 2>/dev/null
  rm -f "$pidfile"
  echo "killed after 10 s"; exit 1 ;;

syncount-show)
  # syncount-show OUT: the count (times only, no address or port).
  cat "${2:?OUT}" ;;

wait-helper)
  for _ in $(seq 1 75); do [ -S "$SOCK" ] && exit 0; sleep 0.2; done
  exit 1 ;;

stop-helper)
  pid=$(pidof egresslab-helper) || exit 0
  kill -TERM "$pid"
  for _ in $(seq 1 150); do pidof egresslab-helper >/dev/null || exit 0; sleep 0.2; done
  exit 1 ;;

precheck)
  # Refuses to start over anything left from an earlier run.
  if pidof egresslab-helper >/dev/null || [ -e "$SOCK" ]; then echo "a helper or its socket exists"; exit 1; fi
  ns=$(ip netns list | grep -c '^egresslab-lab-'); tables=$(nft list tables | grep -c egresslab_ul_)
  [ "$ns" -eq 0 ] && [ "$tables" -eq 0 ] || { echo "leftovers: namespaces $ns, tables $tables"; exit 1; } ;;

leftovers)
  echo "namespaces=$(ip netns list | grep -c '^egresslab-lab-') tables=$(nft list tables | grep -c egresslab_ul_) probe_processes=$(pgrep -u egresslab-probe | wc -l) proxy_processes=$(pgrep -u egresslab-proxy | wc -l) socket=$([ -e $SOCK ] && echo 1 || echo 0)" ;;

sample)
  # One CSV fragment: helper_alive,rss_kb,fds,threads,namespaces,proxy_processes
  pid=$(pidof egresslab-helper)
  if [ -n "$pid" ]; then
    rss=$(awk '/^VmRSS:/ {print $2}' "/proc/$pid/status"); threads=$(awk '/^Threads:/ {print $2}' "/proc/$pid/status")
    fds=$(ls "/proc/$pid/fd" | wc -l)
    echo "1,$rss,$fds,$threads,$(ip netns list | grep -c '^egresslab-lab-'),$(pgrep -u egresslab-proxy | wc -l)"
  else
    echo "0,0,0,0,$(ip netns list | grep -c '^egresslab-lab-'),$(pgrep -u egresslab-proxy | wc -l)"
  fi ;;

logcounts)
  # logcounts LOG FROM_LINE: counts in the helper log after FROM_LINE, as key=value pairs.
  log=$2 from=$3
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
  ip -n "$2" link set wg0 down && echo "wg0 down in $2" ;;

clocksteps)
  # clocksteps SECONDS: prints every wall-clock step of more than 50 ms against monotonic time.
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
  echo "usage: $0 start-helper|wait-helper|stop-helper|precheck|leftovers|sample|logcounts|loglines|linkdown|clocksteps|install|stage|inventory|syncount-start|syncount-stop|syncount-show" >&2
  exit 2 ;;
esac
