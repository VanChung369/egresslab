#!/bin/bash
# Tests wsl-root.sh against a copy whose helper is a fake program (built with gcc) and whose files live
# in a temporary directory, never the real helper, socket, vault or runner lock. Run as root with no
# helper running: bash check-wsl-root.sh. It exits 1 on a failure.
set -u
src=$(cd "$(dirname "$0")" && pwd)/wsl-root.sh
pidof egresslab-helper >/dev/null && { echo "a real helper runs; not testing"; exit 1; }
T=$(mktemp -d /root/wslroot-check.XXXXXX)
trap 'pkill -KILL -f "$T/egresslab-helper" 2>/dev/null; rm -rf "$T"' EXIT
sed -e "s#/usr/local/bin/egresslab-helper#$T/egresslab-helper#g" \
    -e "s#^LOCK=.*#LOCK=$T/runner.lock#" \
    -e "s#^SOCK=.*#SOCK=$T/helper.sock#" \
    -e "s#^IMPORT=.*#IMPORT=$T/import.conf#" \
    -e "s#^MARKERS=.*#MARKERS=$T/netns#" \
    -e "s#^BIN=.*#BIN=$T/bin#" \
    -e "s#^RECEIPT=.*#RECEIPT=$T/installation.json#" \
    -e "s#^UNINSTALL_MARKER=.*#UNINSTALL_MARKER=$T/uninstall.pending#" \
    -e "s#^MAINTENANCE=.*#MAINTENANCE=$T/maintenance#" "$src" > "$T/wsl-root.sh"
for want in "$T/egresslab-helper" "^LOCK=$T/runner.lock\$" "^SOCK=$T/helper.sock\$" "^IMPORT=$T/import.conf\$" "^MARKERS=$T/netns\$" \
    "^BIN=$T/bin\$" "^RECEIPT=$T/installation.json\$" "^MAINTENANCE=$T/maintenance\$" \
    "^UNINSTALL_MARKER=$T/uninstall.pending\$" '^RUNNER_PID=\$LOCK/helper.pid$'; do
  grep -q "$want" "$T/wsl-root.sh" || { echo "sed failed: $want"; exit 1; }
done
grep -q '/var/lib/egresslab/runner' "$T/wsl-root.sh" && { echo "the real runner lock path left"; exit 1; }
grep -qE '/usr/local/bin/\$|/etc/egresslab/installation|/var/lib/egresslab/maintenance|/var/lib/egresslab/uninstall' "$T/wsl-root.sh" &&
  { echo "a real install path left"; exit 1; }
PIDFILE=$T/runner.lock/helper.pid
BOOT=$(cat /proc/sys/kernel/random/boot_id)
OTHER_BOOT=00000000-0000-0000-0000-000000000000
RUN=run-one-20261203
OTHER=run-two-20261203
# A helper that runs until killed; asked to stage, it fails at once instead of staging.
printf '#include <string.h>\n#include <unistd.h>\nint main(int c, char **v){if (c > 1 && !strcmp(v[1], "vault-stage")) return 3; for(;;)pause();}\n' > "$T/fake.c"
gcc -o "$T/egresslab-helper" "$T/fake.c" || exit 1
R() { bash "$T/wsl-root.sh" "$@"; }
fail=0
check() { if [ "${2:-}" = 1 ]; then echo "ok    $1"; else echo "FAIL  $1"; fail=$((fail+1)); fi; }
alive() { kill -0 "$1" 2>/dev/null && [ "$(awk '{print $3}' /proc/$1/stat)" != Z ]; }

out=$(R lock bad); code=$?
check "lock, an invalid run ID: exit 2, no lock ($out)" $([ $code = 2 ] && [ ! -e "$T/runner.lock" ] && echo 1)
out=$(R lock $RUN); code=$?
check "lock: taken for the run ($out)" $([ $code = 0 ] && [ "$(cat "$T/runner.lock/run")" = $RUN ] && echo 1)
out=$(R lock $OTHER); code=$?
check "lock while another run holds it: refused, names the holder ($out)" \
  $([ $code = 1 ] && [ "$out" = "refused: run $RUN holds the runner lock" ] && [ "$(cat "$T/runner.lock/run")" = $RUN ] && echo 1)
out=$(R lock $RUN); code=$?
check "lock again by the same run: refused ($out)" $([ $code = 1 ] && echo 1)
out=$(R unlock $OTHER); code=$?
check "unlock by another run: refused, lock kept ($out)" $([ $code = 1 ] && [ -d "$T/runner.lock" ] && echo 1)
out=$(R precheck); code=$?
check "precheck without a run ID under a lock: refused ($out)" $([ $code = 1 ] && echo 1)
out=$(R precheck $OTHER); code=$?
check "precheck by a run without the lock: refused ($out)" $([ $code = 1 ] && echo 1)
out=$(R precheck $RUN); code=$?
check "precheck by the run that holds the lock: clean ($out)" $([ $code = 0 ] && [ "$out" = "precheck clean" ] && echo 1)
echo x > "$T/vpn.conf"
out=$(R stage profile_0123456789abcdef "$T/vpn.conf"); code=$?
check "stage under a lock: refused, no import.conf ($out)" \
  $([ $code = 1 ] && [ "$out" = "refused: run $RUN holds the runner lock" ] && [ ! -e "$T/import.conf" ] && echo 1)

out=$(R stop-helper $RUN); code=$?
check "stop-helper, nothing running: exit 0 ($out)" $([ $code = 0 ] && echo 1)
out=$(R stop-helper $OTHER); code=$?
check "stop-helper by a run without the lock: refused ($out)" $([ $code = 1 ] && echo 1)

"$T/egresslab-helper" & foreign=$!
sleep 0.2
out=$(R stop-helper $RUN); code=$?
check "stop-helper, a helper it did not start: refused, still running ($out)" $([ $code = 1 ] && alive $foreign && echo 1)
"$T/egresslab-helper" & second=$!
sleep 0.2
s=$(R sample); code=$?
check "sample, two helpers: counted, no resources ($s)" $([ $code = 0 ] && [ "$(echo "$s" | cut -d, -f1-4)" = 2,0,0,0 ] && echo 1)
s=$(R soak-sample)
check "soak-sample, two helpers: eight fields, identity multiple ($s)" \
  $([ "$(echo "$s" | awk -F, '{print NF}')" = 8 ] && [ "${s##*,}" = multiple ] && echo 1)
kill -KILL $second; wait $second 2>/dev/null
# A start that does not refuse would run the fake helper; the timeout ends it.
out=$(timeout 5 bash "$T/wsl-root.sh" start-helper $RUN "$T/log" 1000 1000 2>&1); code=$?
check "start-helper while a helper runs: refused, no pidfile ($out)" $([ $code = 1 ] && [ ! -e "$PIDFILE" ] && echo 1)
kill -KILL $foreign; wait $foreign 2>/dev/null

out=$(timeout 5 bash "$T/wsl-root.sh" start-helper $OTHER "$T/log" 1000 1000 2>&1); code=$?
check "start-helper by a run without the lock: refused, no helper, no pidfile ($out)" \
  $([ $code = 1 ] && ! pidof egresslab-helper >/dev/null && [ ! -e "$PIDFILE" ] && echo 1)
for ids in x:1000 1000:-1 1000:; do
  out=$(timeout 5 bash "$T/wsl-root.sh" start-helper $RUN "$T/log" "${ids%%:*}" "${ids#*:}" 2>&1); code=$?
  check "start-helper, UID:GID $ids: exit 2, no helper, no pidfile ($out)" \
    $([ $code = 2 ] && ! pidof egresslab-helper >/dev/null && [ ! -e "$PIDFILE" ] && echo 1)
done
for marker in file dangling; do
  if [ $marker = file ]; then touch "$T/uninstall.pending"; else ln -s "$T/absent" "$T/uninstall.pending"; fi
  out=$(timeout 5 bash "$T/wsl-root.sh" start-helper $RUN "$T/log" 1000 1000 2>&1); code=$?
  check "start-helper over an interrupted uninstall ($marker): refused, no helper, no pidfile ($out)" \
    $([ $code = 1 ] && [[ "$out" == *"uninstall is interrupted"* ]] && ! pidof egresslab-helper >/dev/null &&
      [ ! -e "$PIDFILE" ] && echo 1)
  rm "$T/uninstall.pending"
done

setsid bash "$T/wsl-root.sh" start-helper $RUN "$T/log" 1000 1000 2 trace < /dev/null > /dev/null 2>&1 &
sleep 0.5
read -r pid start boot < "$PIDFILE"
real_start=$(awk '{print $22}' /proc/$pid/stat)
check "start-helper: the pidfile in the lock names the helper's PID, start time and boot" \
  $([ "$(readlink /proc/$pid/exe)" = "$T/egresslab-helper" ] && [ "$start" = "$real_start" ] && [ "$boot" = "$BOOT" ] && echo 1)
s=$(R soak-sample)
check "soak-sample: eight fields, tables, identity PID:START ($(echo "$s" | cut -d, -f1,5-))" \
  $([ "$(echo "$s" | awk -F, '{print NF}')" = 8 ] && [ "${s##*,}" = "$pid:$start" ] && [ "${s%%,*}" = 1 ] &&
    [[ $(echo "$s" | cut -d, -f7) =~ ^[0-9]+$ ]] && echo 1)
out=$(R unlock $RUN); code=$?
check "unlock while its helper runs: refused, lock kept ($out)" $([ $code = 1 ] && [ -d "$T/runner.lock" ] && alive $pid && echo 1)

echo "$pid $((start + 1)) $BOOT" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, wrong start time: refused, still running ($out)" $([ $code = 1 ] && alive $pid && echo 1)
sleep 300 & other=$!
echo "$other" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, a pidfile without a start time: refused, nothing signalled ($out)" \
  $([ $code = 1 ] && alive $other && alive $pid && echo 1)
out=$(R unlock $RUN); code=$?
check "unlock, a pidfile without a start time: refused ($out)" $([ $code = 1 ] && [ -d "$T/runner.lock" ] && echo 1)
echo "$pid" > "$PIDFILE"
out=$(R unlock $RUN); code=$?
check "unlock, its live helper's PID without a start time: refused ($out)" \
  $([ $code = 1 ] && [ "$out" = "refused: $PIDFILE has no start time" ] && [ -d "$T/runner.lock" ] && echo 1)
kill $other; wait $other 2>/dev/null
echo "$pid $start $OTHER_BOOT" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, its helper's PID and start time but another boot: refused, not signalled ($out)" \
  $([ $code = 1 ] && alive $pid && [ -e "$PIDFILE" ] && echo 1)
echo "$pid $start" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, a pidfile without a boot ID: refused, not signalled ($out)" \
  $([ $code = 1 ] && [ "$out" = "refused: no boot ID to compare" ] && alive $pid && echo 1)
out=$(R unlock $RUN); code=$?
check "unlock, a pidfile without a boot ID: refused ($out)" \
  $([ $code = 1 ] && [ "$out" = "refused: no boot ID to compare" ] && [ -d "$T/runner.lock" ] && echo 1)
echo "$pid $start $BOOT" > "$PIDFILE"
out=$(R stop-helper $OTHER); code=$?
check "stop-helper by a run without the lock: refused, still running ($out)" $([ $code = 1 ] && alive $pid && echo 1)
out=$(R stop-helper $RUN); code=$?
check "stop-helper, its own helper: stopped, pidfile removed ($out)" $([ $code = 0 ] && ! alive $pid && [ ! -e "$PIDFILE" ] && echo 1)

echo "$pid $start $BOOT" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, its helper already gone: exit 0, pidfile removed ($out)" $([ $code = 0 ] && [ ! -e "$PIDFILE" ] && echo 1)

# A live PID and start time recorded before a restart: another process now, never signalled.
sleep 300 & other=$!
echo "$other $(awk '{print $22}' /proc/$other/stat) $OTHER_BOOT" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, a PID and start time of another boot, no helper: not signalled, pidfile removed ($out)" \
  $([ $code = 0 ] && alive $other && [ ! -e "$PIDFILE" ] && echo 1)
kill $other; wait $other 2>/dev/null

# Its PID and start time, but not yet the helper: start-helper between its pidfile and its exec.
sleep 300 & other=$!
echo "$other $(awk '{print $22}' /proc/$other/stat) $BOOT" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, its PID before the exec: refused, not signalled, pidfile kept ($out)" \
  $([ $code = 1 ] && [ "$out" = "refused: the helper run $RUN started has not started yet" ] && alive $other &&
    [ -e "$PIDFILE" ] && echo 1)
out=$(R unlock $RUN); code=$?
check "unlock, its PID before the exec: refused, lock kept ($out)" $([ $code = 1 ] && [ -d "$T/runner.lock" ] && echo 1)
kill $other; wait $other 2>/dev/null

bash -c "sleep 1; exec '$T/egresslab-helper'" & late=$!
echo "$late $(awk '{print $22}' /proc/$late/stat) $BOOT" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, its PID becomes the helper while it waits: stopped, pidfile removed ($out)" \
  $([ $code = 0 ] && [ "$out" = stopped ] && ! alive $late && [ ! -e "$PIDFILE" ] && echo 1)
# Killed too, or a stop-helper that refused would leave this wait hanging instead of failing.
kill -KILL $late 2>/dev/null; wait $late 2>/dev/null

sleep 300 & other=$!
echo "$other 1 $BOOT" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, the PID is another program: not signalled ($out)" $([ $code = 0 ] && alive $other && echo 1)
kill $other; wait $other 2>/dev/null

# A zombie helper: its parent never reaps it.
python3 -c "import subprocess,time; p=subprocess.Popen(['$T/egresslab-helper']); open('$T/z.pid','w').write(str(p.pid)); time.sleep(30)" &
parent=$!
sleep 0.5; z=$(cat "$T/z.pid"); zstart=$(awk '{print $22}' /proc/$z/stat)
kill -TERM $z; sleep 0.3
echo "$z $zstart $BOOT" > "$PIDFILE"
out=$(R stop-helper $RUN); code=$?
check "stop-helper, a zombie helper: not taken for a live one (exit $code, $out, state $(awk '{print $3}' /proc/$z/stat))" $([ $code != 1 ] || [ "$out" != "${out#refused}" ] && echo 1)
s=$(R soak-sample)
check "soak-sample, only a zombie: not an identity (${s##*,})" $([ "${s##*,}" != "$z:$zstart" ] && echo 1)
kill $parent; wait $parent 2>/dev/null

echo "999999 1 $BOOT" > "$PIDFILE"
out=$(timeout 5 bash "$T/wsl-root.sh" start-helper $RUN "$T/log" 1000 1000 2>&1); code=$?
check "start-helper a second time in one run: refused, pidfile kept ($out)" \
  $([ $code = 1 ] && [ "$(cat "$PIDFILE")" = "999999 1 $BOOT" ] && ! pidof egresslab-helper >/dev/null && echo 1)
sleep 300 & other=$!
echo "$other $(awk '{print $22}' /proc/$other/stat) $OTHER_BOOT" > "$PIDFILE"
out=$(R unlock $RUN); code=$?
check "unlock, a live PID and start time recorded in another boot: unlocked ($out)" \
  $([ $code = 0 ] && [ ! -e "$T/runner.lock" ] && echo 1)
kill $other; wait $other 2>/dev/null
R lock $RUN > /dev/null
echo "999999 1 $BOOT" > "$PIDFILE"
out=$(R unlock $RUN); code=$?
check "unlock once its helper is gone: unlocked, lock removed ($out)" $([ $code = 0 ] && [ ! -e "$T/runner.lock" ] && echo 1)
out=$(R unlock $RUN); code=$?
check "unlock with no lock: exit 0 ($out)" $([ $code = 0 ] && [ "$out" = "no lock" ] && echo 1)
out=$(R lock $OTHER); code=$?
check "lock by another run once released: taken ($out)" $([ $code = 0 ] && echo 1)
R unlock $OTHER > /dev/null
out=$(R stop-helper $RUN); code=$?
check "stop-helper with no lock: refused ($out)" $([ $code = 1 ] && echo 1)

out=$(R precheck); code=$?
check "precheck, nothing left: clean ($out)" $([ $code = 0 ] && [ "$out" = "precheck clean" ] && echo 1)
for marker in file dangling; do
  if [ $marker = file ]; then touch "$T/uninstall.pending"; else ln -s "$T/absent" "$T/uninstall.pending"; fi
  out=$(R stage profile_0123456789abcdef "$T/vpn.conf"); code=$?
  check "stage over an interrupted uninstall ($marker): refused, no import.conf ($out)" \
    $([ $code = 1 ] && [[ "$out" == *"uninstall is interrupted"* ]] && [ ! -e "$T/import.conf" ] && echo 1)
  rm "$T/uninstall.pending"
done
touch "$T/import.conf"
out=$(R precheck); code=$?
check "precheck, import.conf: refused ($out)" $([ $code = 1 ] && echo 1)
rm -f "$T/import.conf"
mkdir "$T/netns" && touch "$T/netns/egresslab-lab-0123456789abcdef.json"
out=$(R precheck); code=$?
check "precheck, an ownership marker: refused ($out)" $([ $code = 1 ] && [ "$out" = "refused: existing ownership marker" ] && echo 1)
out=$(R leftovers); code=$?
check "leftovers, an ownership marker: counted ($out)" $([ $code = 0 ] && [ "${out##* }" = markers=1 ] && echo 1)
rm "$T/netns/egresslab-lab-0123456789abcdef.json" && mkdir "$T/netns/egresslab-lab-0123456789abcdef.json"
out=$(R leftovers); code=$?
check "leftovers, a directory at a marker path: counted ($out)" $([ $code = 0 ] && [ "${out##* }" = markers=1 ] && echo 1)
mv "$T/netns" "$T/netns.real" && ln -s "$T/netns.real" "$T/netns"
out=$(R leftovers); code=$?
check "leftovers, a linked marker directory: counted ($out)" $([ $code = 0 ] && [ "${out##* }" = markers=1 ] && echo 1)
rm "$T/netns" && rm -r "$T/netns.real" && touch "$T/netns"
out=$(R leftovers); code=$?
check "leftovers, a file at the marker directory: unreadable ($out)" $([ $code = 1 ] && [ "$out" = "unreadable: ownership markers" ] && echo 1)
rm "$T/netns" && ln -s "$T/nowhere" "$T/netns"
out=$(R leftovers); code=$?
check "leftovers, a dangling marker directory link: unreadable ($out)" $([ $code = 1 ] && [ "$out" = "unreadable: ownership markers" ] && echo 1)
rm "$T/netns"

# Counts: an unreadable list fails, never counts as none.
out=$(R leftovers); code=$?
check "leftovers, nothing left: all zero ($out)" \
  $([ $code = 0 ] && [ "$out" = "namespaces=0 tables=0 probe_processes=0 proxy_processes=0 socket=0 markers=0" ] && echo 1)
s=$(R soak-sample)
check "soak-sample, no helper: eight fields, none ($s)" $([ "$(echo "$s" | awk -F, '{print NF}')" = 8 ] && [ "${s##*,}" = none ] && echo 1)

mkdir "$T/stub"
printf '#!/bin/sh\nexit 1\n' > "$T/stub/ip"; chmod +x "$T/stub/ip"
out=$(PATH="$T/stub:$PATH" R precheck); code=$?
check "precheck, ip netns fails: refused ($out)" $([ $code = 1 ] && [ "$out" != "precheck clean" ] && echo 1)
for cmd in leftovers sample soak-sample inventory; do
  out=$(PATH="$T/stub:$PATH" R $cmd); code=$?
  check "$cmd, ip fails: exit 1, unreadable ($out)" $([ $code = 1 ] && [ "${out#unreadable: ip}" != "$out" ] && echo 1)
done
printf '#!/bin/sh\necho egresslab-lab-0123456789abcdef\n' > "$T/stub/ip"
out=$(PATH="$T/stub:$PATH" R precheck); code=$?
check "precheck, a lab namespace: refused ($out)" $([ $code = 1 ] && [ "$out" = "refused: existing lab namespace" ] && echo 1)
out=$(PATH="$T/stub:$PATH" R leftovers); code=$?
check "leftovers, a lab namespace: counted ($out)" $([ $code = 0 ] && [ "${out%% *}" = namespaces=1 ] && echo 1)
rm "$T/stub/ip"

printf '#!/bin/sh\nexit 1\n' > "$T/stub/nft"; chmod +x "$T/stub/nft"
out=$(PATH="$T/stub:$PATH" R precheck); code=$?
check "precheck, nft fails: refused ($out)" $([ $code = 1 ] && [ "$out" != "precheck clean" ] && echo 1)
for cmd in leftovers soak-sample inventory; do
  out=$(PATH="$T/stub:$PATH" R $cmd); code=$?
  check "$cmd, nft fails: exit 1, unreadable ($out)" $([ $code = 1 ] && [ "$out" = "unreadable: nft list tables" ] && echo 1)
done
out=$(PATH="$T/stub:$PATH" R sample); code=$?
check "sample, nft fails: not read, exit 0 ($out)" $([ $code = 0 ] && echo 1)
printf '#!/bin/sh\necho table inet egresslab_ul_0123\n' > "$T/stub/nft"
out=$(PATH="$T/stub:$PATH" R precheck); code=$?
check "precheck, an underlay table: refused ($out)" $([ $code = 1 ] && [ "$out" = "refused: existing underlay table" ] && echo 1)
s=$(PATH="$T/stub:$PATH" R soak-sample)
check "soak-sample, one underlay table: counted ($s)" $([ "$(echo "$s" | cut -d, -f7)" = 1 ] && echo 1)
out=$(PATH="$T/stub:$PATH" R leftovers)
check "leftovers, one underlay table: counted ($out)" $([ "$(echo "$out" | cut -d' ' -f2)" = tables=1 ] && echo 1)
rm "$T/stub/nft"

printf '#!/bin/sh\nexit 2\n' > "$T/stub/pgrep"; chmod +x "$T/stub/pgrep"
for cmd in leftovers sample; do
  out=$(PATH="$T/stub:$PATH" R $cmd); code=$?
  check "$cmd, pgrep fails: exit 1, unreadable ($out)" $([ $code = 1 ] && [ "${out#unreadable: pgrep}" != "$out" ] && echo 1)
done
printf '#!/bin/sh\nexit 1\n' > "$T/stub/pgrep"
out=$(PATH="$T/stub:$PATH" R leftovers); code=$?
check "leftovers, pgrep finds none: zero ($out)" $([ $code = 0 ] && [ "$out" = "namespaces=0 tables=0 probe_processes=0 proxy_processes=0 socket=0 markers=0" ] && echo 1)
printf '#!/bin/sh\necho 101\necho 102\n' > "$T/stub/pgrep"
out=$(PATH="$T/stub:$PATH" R leftovers); code=$?
check "leftovers, two worker processes each: counted ($out)" $([ $code = 0 ] && [ "$out" = "namespaces=0 tables=0 probe_processes=2 proxy_processes=2 socket=0 markers=0" ] && echo 1)
rm -f "$T/stub/pgrep"

printf '#!/bin/sh\necho "$*" >> %s/ip-called\n' "$T" > "$T/stub/ip"; chmod +x "$T/stub/ip"
for ns in egresslab-lab-0123 -n egresslab-hop-0123456789abcdef egresslab-lab-0123456789ABCDEF; do
  out=$(PATH="$T/stub:$PATH" R linkdown "$ns" 2>&1); code=$?
  check "linkdown $ns: exit 2, ip not run ($out)" $([ $code = 2 ] && [ ! -e "$T/ip-called" ] && echo 1)
done
out=$(PATH="$T/stub:$PATH" R linkdown egresslab-lab-0123456789abcdef); code=$?
check "linkdown, a lab namespace: ip run on it ($out)" \
  $([ $code = 0 ] && [ "$(cat "$T/ip-called")" = "-n egresslab-lab-0123456789abcdef link set wg0 down" ] && echo 1)
rm -f "$T/stub/ip" "$T/ip-called"
printf 'Egress monitor healthy\nEgress monitor healthy\n' > "$T/log"
for from in 'SOCK[$(touch '"$T"'/evaluated)]' -1 1.5 ''; do
  out=$(R logcounts "$T/log" "$from" 2>&1); code=$?
  check "logcounts, FROM_LINE $from: exit 2, nothing evaluated ($out)" $([ $code = 2 ] && [ ! -e "$T/evaluated" ] && echo 1)
done
out=$(R logcounts "$T/log" 1); code=$?
check "logcounts, FROM_LINE 1: counts the lines after it ($out)" $([ $code = 0 ] && [ "${out%% *}" = healthy=1 ] && echo 1)
for seconds in 1.5 inf ''; do
  out=$(R clocksteps "$seconds" 2>&1); code=$?
  check "clocksteps $seconds: exit 2 ($out)" $([ $code = 2 ] && echo 1)
done

# install refusals only: a working install would replace BIN.
mkdir "$T/src" && for b in egresslab-helper egresslab-helperctl egresslab-probe egresslab-proxy-dial egresslab-lab-recover egresslab-agent; do
  : > "$T/src/$b"
done
echo '{}' > "$T/installation.json"
out=$(R install "$T/src" "$T/backup"); code=$?
check "install over a runtime install-runtime.py manages: refused, points at it, lock left empty, nothing copied ($out)" \
  $([ $code = 1 ] && [ "${out#*install-runtime.py}" != "$out" ] && [ "$(stat -c %a "$T/maintenance")" = 700 ] &&
    [ "$(stat -c '%a %s' "$T/maintenance/maintenance.lock")" = "600 0" ] && [ ! -e "$T/backup" ] && [ ! -e "$T/bin" ] && echo 1)
rm "$T/installation.json"
echo '{}' > "$T/maintenance/transaction.json"
out=$(R install "$T/src" "$T/backup"); code=$?
check "install over an interrupted install-runtime.py transaction: refused, nothing copied ($out)" \
  $([ $code = 1 ] && [ "${out#*install-runtime.py}" != "$out" ] && [ ! -e "$T/backup" ] && echo 1)
rm "$T/maintenance/transaction.json"
for marker in file dangling; do
  if [ $marker = file ]; then touch "$T/uninstall.pending"; else ln -s "$T/absent" "$T/uninstall.pending"; fi
  out=$(R install "$T/src" "$T/backup"); code=$?
  check "install over an interrupted uninstall ($marker): refused, nothing copied ($out)" \
    $([ $code = 1 ] && [[ "$out" == *"uninstall is interrupted"* ]] && [ ! -e "$T/backup" ] && [ ! -e "$T/bin" ] && echo 1)
  rm "$T/uninstall.pending"
done
exec 8< "$T/maintenance/maintenance.lock"
flock -s 8
out=$(R install "$T/src" "$T/backup"); code=$?
check "install while a helper holds the maintenance lock: refused, nothing copied ($out)" \
  $([ $code = 1 ] && [ "${out#refused: runtime maintenance in progress}" != "$out" ] && [ ! -e "$T/backup" ] && echo 1)
exec 8<&-
out=$(R 2>&1); code=$?
check "usage: install marked development only ($out)" $([ $code = 2 ] && [ "${out#*install is for development runtimes only}" != "$out" ] && echo 1)

echo "failed: $fail"
[ "$fail" = 0 ]
