#!/usr/bin/env bash
# Runs the K.C scripts on a release archive in a disposable Linux guest: each in private network and
# mount namespaces, as the sudo caller, with SIGTERM and SIGINT at their defaults (unshare --fork
# leaves them ignored). Defaults are the arm64 archive of 11.1.0-egresslab.1 and the binary inside it.
#
#   sudo bash kc_release.sh ARCHIVE OUT_DIR
set -euo pipefail
ARCHIVE_SHA=${ARCHIVE_SHA:-42a109f7b023e4da8203f34c36330727145eb07ef3a96c893989917f489219d8}
BINARY_SHA=${BINARY_SHA:-f95dd14c06fcaa1531afe42f1fee1b75c2d09bf3444d88d9b1ca5f99a804e65e}
usage="usage: sudo bash kc_release.sh ARCHIVE OUT_DIR"
archive=$(realpath "${1:?$usage}")
out=${2:?$usage}
[ "$(id -u)" = 0 ] && [ -n "${SUDO_UID:-}" ] && [ "${SUDO_UID}" != 0 ] || { echo "run through sudo from a normal user" >&2; exit 2; }
[ ! -e "$out" ] || { echo "refused: $out exists" >&2; exit 2; }
for tool in openssl python3 unshare setpriv ip sha256sum tar pgrep; do
  command -v "$tool" >/dev/null || { echo "missing: $tool" >&2; exit 2; }
done
eval_dir=$(cd "$(dirname "$0")" && pwd)

echo "$ARCHIVE_SHA  $archive" | sha256sum --quiet -c -
D=$(mktemp -d /var/tmp/kc-release.XXXXXX)
chmod 0755 "$D"
tar -xzf "$archive" -C "$D" --no-same-owner wstunnel
echo "$BINARY_SHA  $D/wstunnel" | sha256sum --quiet -c -
mkdir -m 0755 "$D/eval" "$D/runs"
cp "$eval_dir"/kc_*.py "$eval_dir"/kcp_*.py "$D/eval/"
chown "$SUDO_UID:$SUDO_GID" "$D/runs"
printf '127.0.0.1 localhost\n127.0.0.1 relay.test\n127.0.0.1 other.test\n' > "$D/hosts"
mkdir -p "$out"

{
  echo "date $(date -u +%FT%TZ)"
  echo "uname -m: $(uname -m)"
  echo "uname -r: $(uname -r)"
  echo "getconf PAGESIZE: $(getconf PAGESIZE)"
  (. /etc/os-release && echo "os: $PRETTY_NAME")
  sha256sum "$archive" "$D/wstunnel"
  (cd "$D/eval" && sha256sum ./*.py)
  rc=0; version=$("$D/wstunnel" --version 2>&1) || rc=$?
  echo "version: $version (exit $rc)"
} > "$out/00-env.txt" 2>&1
cat "$out/00-env.txt"

run() {
  local rc=0
  unshare --net --mount --propagation private --fork bash -c '
    set -eu
    ip link set lo up
    mount --bind "$0/hosts" /etc/hosts
    cd "$0/eval"
    setpriv --reuid="$3" --regid="$4" --clear-groups env --default-signal=TERM,INT \
      python3 -I -B "$1" "$0/wstunnel" "$0/runs/$2"
  ' "$D" "$1" "$2" "$SUDO_UID" "$SUDO_GID" > "$out/$2.txt" 2>&1 || rc=$?
  echo "$2: exit $rc, left over: $(pgrep -a -f "$D/wstunnel" || echo none)" | tee -a "$out/00-env.txt"
}

run kc_harness.py matrix
run kcp_storm.py storm
run kcp_concurrent.py concurrent
run kc_leak.py leak
setpriv --reuid="$SUDO_UID" --regid="$SUDO_GID" --clear-groups \
  python3 -I -B "$D/eval/kc_causes.py" "$D/runs/matrix" > "$out/causes.txt" 2>&1 || echo "causes: failed" | tee -a "$out/00-env.txt"
tar -czf "$out/runs.tar.gz" -C "$D" runs
chown -R "$SUDO_UID:$SUDO_GID" "$out"
echo "results: $out"
