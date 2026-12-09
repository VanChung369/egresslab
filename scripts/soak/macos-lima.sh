#!/usr/bin/env bash
# Soak run on macOS with a Lima runtime, as windows-wsl.ps1 does on Windows; wsl-root.sh is the root
# side. Start it detached:
#
#   nohup scripts/soak/macos-lima.sh -c DIR -p PROFILE -o OUT [-i INSTANCE] [-h HOURS] [-f MINUTES] \
#     [-a ATTEMPTS] [-P PORT | -e ENDPOINT] > /dev/null 2>&1 &
#
# The profile's config must already be staged in the vault. A file named "stop" in OUT ends the run
# early, with the same teardown. No egress address, key or proxy password is printed or kept.
set -u
umask 077

instance=egresslab hours=1 fault_after=30 attempts=3 port=1090 endpoint_id="" request_every=15
download_url=https://proof.ovh.net/files/100Mb.dat download_rate=2k
hosts=(api4.ipify.org ifconfig.co)
controller_dir="" profile="" out=""
# Options and the controller's answers are checked against these before any command, URL or JSON uses them.
NUMBER='^(0|[1-9][0-9]*)$'
DECIMAL='^(0|[1-9][0-9]*)([.][0-9]+)?$'
PORT='^[1-9][0-9]{0,4}$'
MAX_PORT=65535
PROFILE_ID='^profile_[0-9a-f]{16}$'
ENDPOINT_ID='^proxy_[0-9a-f]{16}$'
LAB_NAMESPACE='^egresslab-lab-[0-9a-f]{16}$'
STAGE_ID='^wgstage_[0-9a-f]{32}$'
RESERVATION_ID='^reservation_[0-9a-f]{32}$'
INSTANCE='^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$'

while getopts "c:p:o:i:h:f:a:P:e:" opt; do
  case $opt in
  c) controller_dir=$OPTARG ;; p) profile=$OPTARG ;; o) out=$OPTARG ;; i) instance=$OPTARG ;;
  h) hours=$OPTARG ;; f) fault_after=$OPTARG ;; a) attempts=$OPTARG ;; P) port=$OPTARG ;; e) endpoint_id=$OPTARG ;;
  *) exit 2 ;;
  esac
done

[ -n "$controller_dir" ] && [ -n "$profile" ] && [ -n "$out" ] || { echo "usage: see the header" >&2; exit 2; }
invalid() { echo "invalid $1" >&2; exit 2; }
[[ $profile =~ $PROFILE_ID ]] || invalid "-p PROFILE"
[[ $instance =~ $INSTANCE ]] || invalid "-i INSTANCE"
[[ $hours =~ $DECIMAL ]] || invalid "-h HOURS"
[[ $fault_after =~ $NUMBER ]] || invalid "-f MINUTES"
[[ $attempts =~ $NUMBER ]] || invalid "-a ATTEMPTS"
[[ $port =~ $PORT ]] && [ "$port" -le "$MAX_PORT" ] || invalid "-P PORT"
[ -z "$endpoint_id" ] || [[ $endpoint_id =~ $ENDPOINT_ID ]] || invalid "-e ENDPOINT"

lab=$controller_dir/egresslab-controller-lab
api=$controller_dir/egresslab-controller
data="$HOME/Library/Application Support/EgressLab"
journal="$data/egress-reservations.journal"
mkdir -p "$out"
out=$(cd "$out" && pwd)

event() { echo "$(date +%Y-%m-%dT%H:%M:%S) $*" >> "$out/events.log"; }
ctl() { env -u EGRESSLAB_DATA_DIR "$lab" -runtime lima -lima-instance "$instance" "$@" < /dev/null; }
ctl_local() { env -u EGRESSLAB_DATA_DIR "$lab" "$@" < /dev/null; }
code_of() { grep -oE '[A-Z_]{6,}' "$1" | head -1; }
root() { limactl shell --workdir / "$instance" sudo bash "$root_script" "$@" < /dev/null; }

caffeinate -dimsu -w $$ &

stamp=$(date +%Y%m%d-%H%M%S)
run_id=soak-$stamp-$$
root_dir=$(limactl shell --workdir / "$instance" mktemp -d < /dev/null)
root_script=$root_dir/wsl-root.sh
helper_log=/root/egresslab-soak-$stamp.log
limactl copy "$(dirname "$0")/wsl-root.sh" "$instance:$root_script" < /dev/null

started=$(date +%Y-%m-%dT%H:%M:%S%z)
journal_start=$(stat -f %z "$journal")
exit_reason=completed
helper_pid="" serve_pid="" download_pid="" clock_pid="" created_endpoint="" api_pid=""

api_token=$(openssl rand -hex 32) || exit 1
api_curl() { printf 'header = "Authorization: Bearer %s"\n' "$api_token" | curl -q --config - "$@"; }

api_up() {
  env -u EGRESSLAB_DATA_DIR EGRESSLAB_CONTROL_TOKEN="$api_token" "$api" -listen 127.0.0.1:8787 > /dev/null 2>&1 < /dev/null &
  api_pid=$!
  for _ in $(seq 1 30); do api_curl -fs -o /dev/null http://127.0.0.1:8787/api/v1/health && return 0; sleep 0.3; done
  return 1
}
api_down() { [ -n "$api_pid" ] && kill -TERM "$api_pid" 2>/dev/null; wait "$api_pid" 2>/dev/null; api_pid=""; }

teardown() {
  trap - EXIT INT TERM
  event "teardown ($exit_reason)"

  for pid in "$download_pid" "$serve_pid" "$clock_pid"; do
    [ -n "$pid" ] && kill -TERM "$pid" 2>/dev/null
  done
  for pid in "$download_pid" "$serve_pid" "$clock_pid"; do
    [ -n "$pid" ] && wait "$pid" 2>/dev/null
  done

  ctl_local list-reservations > "$out/.holds.json" 2>/dev/null
  for id in $(python3 -I -c 'import json,sys
for r in json.load(open(sys.argv[1]))["reservations"]:
    if (r.get("owner") or {}).get("profile_id") == sys.argv[2]: print(r["id"])' "$out/.holds.json" "$profile" 2>/dev/null); do
    [[ $id =~ $RESERVATION_ID ]] || { event "release skipped: unexpected reservation ID"; continue; }
    ctl -approve release-egress "$id" > "$out/.release.json" 2> "$out/.release.err"
    event "release: $([ -s "$out/.release.err" ] && code_of "$out/.release.err" || echo ok), generation retired: $(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["revoked_lease"].get("generation_retired"))' "$out/.release.json" 2>/dev/null)"
  done

  ctl list-labs > "$out/.labs.json" 2>/dev/null
  for ns in $(python3 -I -c 'import json,sys
for l in json.load(open(sys.argv[1]))["labs"]:
    if l.get("profile_id") == sys.argv[2]: print(l["namespace"])' "$out/.labs.json" "$profile" 2>/dev/null); do
    [[ $ns =~ $LAB_NAMESPACE ]] || { event "delete-lab skipped: unexpected namespace"; continue; }
    ctl -approve delete-lab "$profile" "$ns" > /dev/null 2> "$out/.delete.err"
    event "delete-lab: $([ -s "$out/.delete.err" ] && code_of "$out/.delete.err" || echo ok)"
  done

  if [ -n "$created_endpoint" ] && api_up; then
    status=$(api_curl -s -o /dev/null -w '%{http_code}' -X DELETE "http://127.0.0.1:8787/api/v1/endpoints/$created_endpoint")
    event "endpoint delete: http $status"
  fi
  api_down

  holds=$(ctl_local list-reservations 2>/dev/null | python3 -I -c 'import json,sys; print(len(json.load(sys.stdin)["reservations"]))' 2>/dev/null)
  if [ -n "$helper_pid" ] && [ "$holds" = 0 ]; then
    event "helper stop: $(root stop-helper "$run_id" > /dev/null 2>&1; echo $?)"
    wait "$helper_pid" 2>/dev/null
  elif [ -n "$helper_pid" ]; then
    event "helper left running: ${holds:-unknown} holds remain"
  fi
  # Refused while the helper still runs, which keeps the lock for a person to check.
  event "runner lock: $(root unlock "$run_id" 2>&1)"

  recoveries=$(grep -c 'route replaced' "$out/endpoint-err.log" 2>/dev/null)
  python3 -I - "$out/summary.json" "$started" "$(date +%Y-%m-%dT%H:%M:%S%z)" "$hours" "$fault_after" "$attempts" \
    "$exit_reason" "$journal_start" "$(stat -f %z "$journal")" "${recoveries:-0}" "$(root leftovers 2>/dev/null)" \
    "$helper_log" <<'EOF'
import json, sys
def num(s):
    for kind in (int, float):
        try:
            return kind(s)
        except ValueError:
            pass
    return None
path, started, ended, hours, fault_after, attempts, reason, j_start, j_end, recoveries, leftovers, log = sys.argv[1:]
json.dump({"started": started, "ended": ended, "hours": num(hours),
  "fault_after_minutes": num(fault_after), "recover_attempts": num(attempts), "exit_reason": reason,
  "journal_bytes_start": num(j_start), "journal_bytes_end": num(j_end),
  "recoveries": num(recoveries), "leftovers": leftovers, "helper_log": log}, open(path, "w"), indent=2)
EOF

  rm -f "$out/endpoint-out.json" "$out/.reserved" "$out/.curlrc" "$out"/.holds.json "$out"/.labs.json "$out"/.release.* "$out"/.delete.err
  case $root_dir in /tmp/tmp.*) limactl shell --workdir / "$instance" rm -rf "$root_dir" < /dev/null ;; esac
  event done
}

fail() { exit_reason="error: $*"; event "$exit_reason"; exit 1; }

# Before the teardown trap: a refused run touches nothing but its own copy, since the teardown acts
# on whatever the profile has.
if ! lock_out=$(root lock "$run_id"); then
  event "refused: runner lock: $lock_out"
  case $root_dir in /tmp/tmp.*) limactl shell --workdir / "$instance" rm -rf "$root_dir" < /dev/null ;; esac
  exit 1
fi
if ! out_check=$(root precheck "$run_id"); then
  event "refused: precheck: $out_check; runner lock: $(root unlock "$run_id" 2>&1)"
  case $root_dir in /tmp/tmp.*) limactl shell --workdir / "$instance" rm -rf "$root_dir" < /dev/null ;; esac
  exit 1
fi
trap 'exit_reason=${exit_reason:-interrupted}; teardown' EXIT
trap 'exit_reason="stopped by signal"; exit 1' INT TERM

uid=$(limactl shell --workdir / "$instance" id -u < /dev/null)
gid=$(limactl shell --workdir / "$instance" id -g < /dev/null)
limactl shell --workdir / "$instance" sudo bash "$root_script" start-helper "$run_id" "$helper_log" "$uid" "$gid" \
  > /dev/null 2>&1 < /dev/null &
helper_pid=$!
root wait-helper || fail "helper did not start"
log_start=$(root loglines "$helper_log")
event "helper started"

json() { python3 -I -c "import json,sys; print(json.load(open(sys.argv[1]))$2)" "$1" 2>/dev/null; }

ctl -approve create-lab "$profile" > "$out/.step.json" 2> "$out/.step.err" || fail "create-lab: $(code_of "$out/.step.err")"
ns=$(json "$out/.step.json" "['namespace']")
[[ $ns =~ $LAB_NAMESPACE ]] || fail "create-lab: unexpected namespace"
ctl stage-info "$profile" > "$out/.step.json" 2> "$out/.step.err" || fail "stage-info: $(code_of "$out/.step.err")"
stage=$(json "$out/.step.json" "['stage_id']")
[[ $stage =~ $STAGE_ID ]] || fail "stage-info: unexpected stage ID"
ctl -approve connect-tunnel "$profile" "$ns" "$stage" > /dev/null 2> "$out/.step.err" || fail "connect-tunnel: $(code_of "$out/.step.err")"

probed=""
for _ in 1 2 3 4; do
  sleep 3
  if ctl -approve probe-egress-multi "$profile" "$ns" > /dev/null 2> "$out/.step.err"; then probed=1; break; fi
  [ "$(code_of "$out/.step.err")" = EVIDENCE_UNAVAILABLE ] || break
done
[ -n "$probed" ] || fail "probe-egress-multi: $(code_of "$out/.step.err")"

ctl -approve reserve-egress "$profile" "$ns" > "$out/.step.json" 2> "$out/.step.err" || fail "reserve-egress: $(code_of "$out/.step.err")"
json "$out/.step.json" "['reservation']['ipv4']" > "$out/.reserved"
rm -f "$out/.step.json" "$out/.step.err"
event "hold prepared"

if [ -z "$endpoint_id" ]; then
  api_up || fail "controller API did not start"
  endpoint_id=$(api_curl -fs -X POST -H 'Content-Type: application/json' \
    -d "{\"name\":\"Soak $stamp\",\"protocol\":\"socks5\",\"profile_id\":\"$profile\",\"port\":$port}" \
    http://127.0.0.1:8787/api/v1/endpoints | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["id"])' 2>/dev/null)
  api_down
  [[ $endpoint_id =~ $ENDPOINT_ID ]] || fail "endpoint not created"
  created_endpoint=$endpoint_id
fi

env -u EGRESSLAB_DATA_DIR "$lab" -approve -recover -recover-ip same -recover-attempts "$attempts" \
  serve-endpoint "$endpoint_id" > "$out/endpoint-out.json" 2> "$out/endpoint-err.log" < /dev/null &
serve_pid=$!
for _ in $(seq 1 100); do grep -q password "$out/endpoint-out.json" 2>/dev/null && break; sleep 0.2; done
python3 -I -c 'import json,sys
d,_ = json.JSONDecoder().raw_decode(open(sys.argv[1]).read())
print("proxy-user = \"%s:%s\"\nsocks5-hostname = \"%s\"\nnoproxy = \"\"" % (d["username"], d["password"], d["listen"]))' \
  "$out/endpoint-out.json" > "$out/.curlrc" 2>/dev/null || fail "serve-endpoint did not start"
event "endpoint serving with automatic recovery"

# NO_PROXY must not bypass the endpoint; the control API calls keep the caller's environment.
proxied_curl() { env -u NO_PROXY -u no_proxy curl -q --config "$out/.curlrc" -4 -s "$@"; }

limactl shell --workdir / "$instance" sudo bash "$root_script" clocksteps "$(python3 -I -c "print(int($hours * 3600))")" \
  > "$out/clocksteps.log" 2>/dev/null < /dev/null &
clock_pid=$!

echo 'time,host,result,http,seconds,curl_exit' > "$out/requests.csv"
echo 'started,ended,curl_exit,http,bytes,seconds' > "$out/downloads.csv"
echo 'time,elapsed_min,helper_alive,helper_rss_kb,helper_fds,helper_threads,namespaces,proxy_processes,lab_ws_mb,lab_handles,lab_threads,wsl_processes,journal_bytes,recoveries,req_ok,req_mismatch,req_fail,download_restarts,log' > "$out/samples.csv"

start=$(date +%s)
end=$(python3 -I -c "print(int($start + $hours * 3600))")
next_request=$start next_sample=$start
faulted=$([ "$fault_after" -le 0 ] && echo 1 || echo 0)
ok=0 mismatch=0 failed=0 restarts=0 host_index=0 download_started=""

while [ "$(date +%s)" -lt "$end" ]; do
  kill -0 "$serve_pid" 2>/dev/null || { wait "$serve_pid"; exit_reason="endpoint exited with code $?"; event "$exit_reason"; break; }
  [ -e "$out/stop" ] && { exit_reason="stopped by request"; event "$exit_reason"; break; }
  now=$(date +%s)

  if [ -z "$download_pid" ] || ! kill -0 "$download_pid" 2>/dev/null; then
    if [ -n "$download_pid" ]; then
      wait "$download_pid"; dexit=$?
      read -r dhttp dbytes dsecs < "$out/download-current.out" 2>/dev/null
      echo "$download_started,$(date +%Y-%m-%dT%H:%M:%S%z),$dexit,${dhttp:-},${dbytes:-},${dsecs:-}" >> "$out/downloads.csv"
      restarts=$((restarts + 1))
    fi
    download_started=$(date +%Y-%m-%dT%H:%M:%S%z)
    env -u NO_PROXY -u no_proxy curl -q --config "$out/.curlrc" -4 -s -o /dev/null --limit-rate "$download_rate" --max-time 86400 \
      -w '%{http_code} %{size_download} %{time_total}' "$download_url" > "$out/download-current.out" 2>/dev/null < /dev/null &
    download_pid=$!
  fi

  if [ "$now" -ge "$next_request" ]; then
    target=${hosts[$((host_index % ${#hosts[@]}))]}; host_index=$((host_index + 1))
    response=$(proxied_curl --max-time 60 -w '\n%{http_code} %{time_total}' "https://$target" 2>/dev/null); rexit=$?
    body=$(printf '%s\n' "$response" | head -1 | tr -d '[:space:]'); meta=$(printf '%s\n' "$response" | tail -1)
    if [ "$rexit" -ne 0 ]; then result=fail; failed=$((failed + 1))
    elif [ "$body" = "$(cat "$out/.reserved")" ]; then result=match; ok=$((ok + 1))
    else result=mismatch; mismatch=$((mismatch + 1)); fi
    echo "$(date +%Y-%m-%dT%H:%M:%S%z),$target,$result,${meta% *},${meta#* },$rexit" >> "$out/requests.csv"
    next_request=$((now + request_every))
  fi

  if [ "$faulted" = 0 ] && [ "$now" -ge $((start + fault_after * 60)) ]; then
    current=$(ctl list-labs 2>/dev/null | python3 -I -c 'import json,sys
for l in json.load(sys.stdin)["labs"]:
    if l.get("profile_id") == sys.argv[1]: print(l["namespace"])' "$profile")
    if [[ $current =~ $LAB_NAMESPACE ]]; then
      root linkdown "$current" > /dev/null 2>&1
      event "fault injected: wg0 down (exit $?)"
    else
      event "fault not injected: no lab namespace listed"
    fi
    faulted=1
  fi

  if [ "$now" -ge "$next_sample" ]; then
    if ! s=$(root sample); then
      event "sample unreadable: $s"
      s=",,,,,"
    fi
    logs=$(root logcounts "$helper_log" "$log_start")
    rss=$(ps -o rss= -p "$serve_pid" 2>/dev/null | tr -d ' ')
    fds=$(lsof -p "$serve_pid" 2>/dev/null | tail -n +2 | wc -l | tr -d ' ')
    threads=$(ps -M -p "$serve_pid" 2>/dev/null | tail -n +2 | wc -l | tr -d ' ')
    limas=$(pgrep limactl | wc -l | tr -d ' ')
    recoveries=$(grep -c 'route replaced' "$out/endpoint-err.log" 2>/dev/null); recoveries=${recoveries:-0}
    echo "$(date +%Y-%m-%dT%H:%M:%S%z),$(python3 -I -c "print(round(($now - $start) / 60, 1))"),$s,$(python3 -I -c "print(round(${rss:-0} / 1024, 1))"),$fds,$threads,$limas,$(stat -f %z "$journal"),$recoveries,$ok,$mismatch,$failed,$restarts,$logs" >> "$out/samples.csv"
    next_sample=$((now + 60))
  fi

  sleep 1
done
