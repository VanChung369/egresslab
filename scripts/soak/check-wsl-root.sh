#!/bin/bash
# wsl-root.sh's precheck, start-helper, stop-helper and soak-sample against a copy whose helper is a
# fake program (built with gcc) and whose files live in a temporary directory. Run as root in a
# runtime with no helper running: bash check-wsl-root.sh. It prints ok or FAIL per case and
# "failed: N", and exits 1 on a failure; it never touches the real helper, its socket or the vault.
set -u
src=$(cd "$(dirname "$0")" && pwd)/wsl-root.sh
pidof egresslab-helper >/dev/null && { echo "a real helper runs; not testing"; exit 1; }
T=$(mktemp -d /root/wslroot-check.XXXXXX)
trap 'pkill -KILL -f "$T/egresslab-helper" 2>/dev/null; rm -rf "$T"' EXIT
sed -e "s#/usr/local/bin/egresslab-helper#$T/egresslab-helper#g" \
    -e "s#^RUNNER_PID=.*#RUNNER_PID=$T/runner.pid#" \
    -e "s#^SOCK=.*#SOCK=$T/helper.sock#" \
    -e "s#^IMPORT=.*#IMPORT=$T/import.conf#" "$src" > "$T/wsl-root.sh"
grep -q "$T/egresslab-helper" "$T/wsl-root.sh" || { echo "sed failed"; exit 1; }
printf '#include <unistd.h>\nint main(void){for(;;)pause();}\n' > "$T/fake.c"
gcc -o "$T/egresslab-helper" "$T/fake.c" || exit 1
R() { bash "$T/wsl-root.sh" "$@"; }
fail=0
check() { if [ "$2" = 1 ]; then echo "ok    $1"; else echo "FAIL  $1"; fail=$((fail+1)); fi; }
alive() { kill -0 "$1" 2>/dev/null && [ "$(awk '{print $3}' /proc/$1/stat)" != Z ]; }

out=$(R stop-helper); code=$?
check "stop-helper, nothing running: exit 0 ($out)" $([ $code = 0 ] && echo 1)

"$T/egresslab-helper" & foreign=$!
sleep 0.2
out=$(R stop-helper); code=$?
check "stop-helper, a helper it did not start: refused, still running ($out)" $([ $code = 1 ] && alive $foreign && echo 1)
# A start that does not refuse would run the fake helper; the timeout ends it.
out=$(timeout 5 bash "$T/wsl-root.sh" start-helper "$T/log" 1000 1000 2>&1); code=$?
check "start-helper while a helper runs: refused, no pidfile ($out)" $([ $code = 1 ] && [ ! -e "$T/runner.pid" ] && echo 1)
kill -KILL $foreign; wait $foreign 2>/dev/null

setsid bash "$T/wsl-root.sh" start-helper "$T/log" 1000 1000 2 trace < /dev/null > /dev/null 2>&1 &
sleep 0.5
read -r pid start < "$T/runner.pid"
real_start=$(awk '{print $22}' /proc/$pid/stat)
check "start-helper: pidfile names the helper's PID and start time" \
  $([ "$(readlink /proc/$pid/exe)" = "$T/egresslab-helper" ] && [ "$start" = "$real_start" ] && echo 1)
s=$(R soak-sample)
check "soak-sample: seven fields, identity PID:START ($(echo "$s" | cut -d, -f1,5-))" \
  $([ "$(echo "$s" | awk -F, '{print NF}')" = 7 ] && [ "${s##*,}" = "$pid:$start" ] && [ "${s%%,*}" = 1 ] && echo 1)

echo "$pid $((start + 1))" > "$T/runner.pid"
out=$(R stop-helper); code=$?
check "stop-helper, wrong start time: refused, still running ($out)" $([ $code = 1 ] && alive $pid && echo 1)
sleep 300 & other=$!
echo "$other" > "$T/runner.pid"
out=$(R stop-helper); code=$?
check "stop-helper, a pidfile without a start time: refused, nothing signalled ($out)" \
  $([ $code = 1 ] && alive $other && alive $pid && echo 1)
kill $other; wait $other 2>/dev/null
echo "$pid $start" > "$T/runner.pid"
out=$(R stop-helper); code=$?
check "stop-helper, its own helper: stopped, pidfile removed ($out)" $([ $code = 0 ] && ! alive $pid && [ ! -e "$T/runner.pid" ] && echo 1)

echo "$pid $start" > "$T/runner.pid"
out=$(R stop-helper); code=$?
check "stop-helper, its helper already gone: exit 0, pidfile removed ($out)" $([ $code = 0 ] && [ ! -e "$T/runner.pid" ] && echo 1)

sleep 300 & other=$!
echo "$other $(awk '{print $22}' /proc/$other/stat)" > "$T/runner.pid"
out=$(R stop-helper); code=$?
check "stop-helper, the PID is another program: not signalled ($out)" $([ $code = 0 ] && alive $other && echo 1)
kill $other; wait $other 2>/dev/null

# A zombie helper: its parent never reaps it.
python3 -c "import subprocess,time; p=subprocess.Popen(['$T/egresslab-helper']); open('$T/z.pid','w').write(str(p.pid)); time.sleep(30)" &
parent=$!
sleep 0.5; z=$(cat "$T/z.pid"); zstart=$(awk '{print $22}' /proc/$z/stat)
kill -TERM $z; sleep 0.3
echo "$z $zstart" > "$T/runner.pid"
out=$(R stop-helper); code=$?
check "stop-helper, a zombie helper: not taken for a live one (exit $code, $out, state $(awk '{print $3}' /proc/$z/stat))" $([ $code != 1 ] || [ "$out" != "${out#refused}" ] && echo 1)
s=$(R soak-sample)
check "soak-sample, only a zombie: not an identity (${s##*,})" $([ "${s##*,}" != "$z:$zstart" ] && echo 1)
kill $parent; wait $parent 2>/dev/null

out=$(R precheck); code=$?
check "precheck, nothing left: clean ($out)" $([ $code = 0 ] && [ "$out" = "precheck clean" ] && echo 1)
touch "$T/import.conf"
out=$(R precheck); code=$?
check "precheck, import.conf: refused ($out)" $([ $code = 1 ] && echo 1)
rm -f "$T/import.conf"

mkdir "$T/stub"
printf '#!/bin/sh\nexit 1\n' > "$T/stub/ip"; chmod +x "$T/stub/ip"
out=$(PATH="$T/stub:$PATH" R precheck); code=$?
check "precheck, ip netns fails: refused ($out)" $([ $code = 1 ] && [ "$out" != "precheck clean" ] && echo 1)
printf '#!/bin/sh\necho egresslab-lab-0123456789abcdef\n' > "$T/stub/ip"
out=$(PATH="$T/stub:$PATH" R precheck); code=$?
check "precheck, a lab namespace: refused ($out)" $([ $code = 1 ] && [ "$out" = "refused: existing lab namespace" ] && echo 1)
rm "$T/stub/ip"
printf '#!/bin/sh\nexit 1\n' > "$T/stub/nft"; chmod +x "$T/stub/nft"
out=$(PATH="$T/stub:$PATH" R precheck); code=$?
check "precheck, nft fails: refused ($out)" $([ $code = 1 ] && [ "$out" != "precheck clean" ] && echo 1)
printf '#!/bin/sh\necho table inet egresslab_ul_0123\n' > "$T/stub/nft"
out=$(PATH="$T/stub:$PATH" R precheck); code=$?
check "precheck, an underlay table: refused ($out)" $([ $code = 1 ] && [ "$out" = "refused: existing underlay table" ] && echo 1)
echo "failed: $fail"
[ "$fail" = 0 ]
