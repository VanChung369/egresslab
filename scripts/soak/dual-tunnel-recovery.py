#!/usr/bin/env python3
"""Fault profile A's tunnel once and check that A recovers on its own while B keeps everything.

Both serve-endpoint processes must run with -recover (B too, so a supervisor that mistakes A's fault
for its own shows). The script takes wg0 down in A's verified namespace, once, and then only reads:
it never releases, deletes or restarts anything. Requests go through both endpoints all along. Neither
the public addresses nor the credentials are written to the CSV or printed.

Runtimes: --wsl-distro (Windows), --lima-instance (macOS), or --root-command for a prefix that runs a
command as root in the runtime (for example "sudo" on Linux).
"""

import argparse
import csv
import ipaddress
import os
import re
import runpy
import shlex
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from datetime import datetime, timezone
from pathlib import Path

smoke = runpy.run_path(str(Path(__file__).with_name("dual-tunnel-smoke.py")))

SmokeFailure = smoke["SmokeFailure"]
controller = smoke["controller"]
read_hold = smoke["read_hold"]
check_ownership = smoke["check_ownership"]
check_credentials = smoke["check_credentials"]
request = smoke["request"]
classify = smoke["classify"]
SOURCES = smoke["SOURCES"]

NAMESPACE = re.compile(r"^egresslab-lab-[0-9a-f]{16}$")
HOLD_FIELDS = ("id", "ipv4")
OWNER_FIELDS = ("profile_id", "runtime_id", "helper_epoch", "namespace", "tunnel_generation")


def require(condition, message):
    if not condition:
        raise SmokeFailure(message)


def find_optional_hold(snapshot, profile_id):
    matches = [r for r in snapshot["reservations"] if r["owner"]["profile_id"] == profile_id]
    require(len(matches) <= 1, f"More than one reservation for {profile_id}")

    return matches[0] if matches else None


def same_hold(a, b):
    return all(a[k] == b[k] for k in HOLD_FIELDS) and all(a["owner"][k] == b["owner"][k] for k in OWNER_FIELDS)


def read_holds(binary, attempts=15):
    # The supervisors take the journal's lock for a moment; a busy read is asked again.
    for attempt in range(attempts):
        try:
            return controller(binary, "list-reservations")
        except SmokeFailure:
            if attempt + 1 == attempts:
                raise

            time.sleep(1)


class Runtime:
    def __init__(self, args):
        if args.wsl_distro:
            self.prefix = ["wsl.exe", "-d", args.wsl_distro, "-u", "root", "--"]
        elif args.lima_instance:
            self.prefix = ["limactl", "shell", "--workdir", "/", args.lima_instance, "sudo"]
        else:
            self.prefix = shlex.split(args.root_command)

    def run(self, *command):
        result = subprocess.run([*self.prefix, *command], capture_output=True, text=True, timeout=60,
                                stdin=subprocess.DEVNULL)
        require(result.returncode == 0, f"Runtime command failed: {' '.join(command[:3])}")

        return result.stdout

    def namespaces(self):
        return {line.split()[0] for line in self.run("ip", "netns", "list").splitlines() if line.strip()}

    def link_down(self, namespace):
        # Only a name of the lab pattern reaches the command line.
        require(NAMESPACE.match(namespace) is not None, "Unexpected namespace name")
        self.run("ip", "-n", namespace, "link", "set", "wg0", "down")


class Prober(threading.Thread):
    """Sends one request at a time through one endpoint until stopped, recording each outcome."""

    def __init__(self, label, curl, credentials, port, expected, sources, interval, timeout, phase, stop):
        super().__init__(daemon=True)
        self.label, self.curl, self.credentials, self.port = label, curl, credentials, port
        self.expected, self.sources, self.interval, self.timeout = expected, sources, interval, timeout
        self.phase, self.stop = phase, stop
        self.rows, self.violation, self.lock = [], None, threading.Lock()

    def run(self):
        i = 0

        while not self.stop.is_set():
            url = self.sources[i % len(self.sources)]
            started = datetime.now(timezone.utc)
            clock = time.monotonic()

            try:
                exit_code, meta, body = request(self.curl, self.credentials, url, self.timeout)
            except subprocess.TimeoutExpired:
                exit_code, meta, body = -1, None, None

            result = classify(meta, body, self.port, self.expected)

            with self.lock:
                self.rows.append({
                    "profile": self.label,
                    "phase": self.phase[0],
                    "source": url,
                    "result": result,
                    "started": started,
                    "ended": datetime.now(timezone.utc),
                    "seconds": round(time.monotonic() - clock, 3),
                    "curl_exit": exit_code,
                })

                if result in ("mismatch", "unexpected-transport") and self.violation is None:
                    self.violation = f"{self.label}: {result}"

            i += 1
            self.stop.wait(self.interval)

    def snapshot(self):
        with self.lock:
            return list(self.rows), self.violation


def first_match(label, curl, credentials, port, expected, sources, timeout, tries=3):
    for i in range(tries):
        exit_code, meta, body = request(curl, credentials, sources[i % len(sources)], timeout)
        result = classify(meta, body, port, expected)
        require(result not in ("mismatch", "unexpected-transport"), f"{label} before the fault: {result}")

        if result == "match":
            return

        time.sleep(3)

    raise SmokeFailure(f"{label} did not work before the fault")


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--controller", required=True, help="path to egresslab-controller-lab")
    parser.add_argument("--profile-a", required=True, help="the profile whose tunnel is faulted")
    parser.add_argument("--profile-b", required=True, help="the profile that must stay untouched")
    parser.add_argument("--endpoint-a", required=True)
    parser.add_argument("--endpoint-b", required=True)
    runtime = parser.add_mutually_exclusive_group(required=True)
    runtime.add_argument("--wsl-distro", help="WSL2 distribution (Windows)")
    runtime.add_argument("--lima-instance", help="Lima instance (macOS)")
    runtime.add_argument("--root-command", help="prefix that runs a command as root in the runtime")
    parser.add_argument("--approve-fault", action="store_true", help="take A's wg0 down; without it, only checks")
    parser.add_argument("--deadline", type=int, default=300, help="seconds for A to serve again after the fault")
    parser.add_argument("--max-b-gap", type=int, default=90, help="most seconds B may go without a match")
    parser.add_argument("--interval", type=float, default=3.0, help="seconds between one endpoint's requests")
    parser.add_argument("--timeout", type=int, default=30, help="seconds per request")
    parser.add_argument("--settle", type=int, default=3, help="matches each endpoint needs after the recovery")
    parser.add_argument("--source", action="append", dest="sources", help="address echo URL (repeatable)")
    parser.add_argument("--out", default=None, help="CSV path; default in the temporary directory")
    args = parser.parse_args()

    curl = shutil.which("curl")
    require(curl is not None, "curl not found")
    require(args.profile_a != args.profile_b and args.endpoint_a != args.endpoint_b,
            "two distinct profiles and endpoints are required")

    sources = tuple(args.sources) if args.sources else SOURCES
    out = args.out or os.path.join(tempfile.gettempdir(),
                                   f"dual-tunnel-recovery-{datetime.now().strftime('%Y%m%d-%H%M%S')}.csv")
    rt = Runtime(args)

    print("Before the fault:")
    before = read_holds(args.controller)
    a0, b0 = read_hold(before, args.profile_a), read_hold(before, args.profile_b)
    check_ownership(a0, b0)

    credentials_a = controller(args.controller, "endpoint-credentials", args.endpoint_a)
    credentials_b = controller(args.controller, "endpoint-credentials", args.endpoint_b)
    require(credentials_a["listen"] != credentials_b["listen"], "Endpoints share a listener")
    port_a, port_b = check_credentials(credentials_a), check_credentials(credentials_b)

    ns_a, ns_b = a0["owner"]["namespace"], b0["owner"]["namespace"]
    present = rt.namespaces()
    require(NAMESPACE.match(ns_a) and NAMESPACE.match(ns_b), "Unexpected namespace names")
    require(ns_a in present and ns_b in present, "A hold's namespace is missing from the runtime")
    print("  both namespaces present: yes")

    ip_a, ip_b = ipaddress.ip_address(a0["ipv4"]), ipaddress.ip_address(b0["ipv4"])
    first_match("A", curl, credentials_a, port_a, ip_a, sources, args.timeout)
    first_match("B", curl, credentials_b, port_b, ip_b, sources, args.timeout)
    print("  A and B serve their own addresses: yes")

    if not args.approve_fault:
        print("Checks passed. Nothing was injected: rerun with --approve-fault.")
        return

    phase, stop = ["fault"], threading.Event()
    probers = {
        "A": Prober("A", curl, credentials_a, port_a, ip_a, sources, args.interval, args.timeout, phase, stop),
        "B": Prober("B", curl, credentials_b, port_b, ip_b, sources, args.interval, args.timeout, phase, stop),
    }
    for p in probers.values():
        p.start()

    timeline = []

    def mark(event):
        timeline.append((time.monotonic() - started, event))
        print(f"  t+{timeline[-1][0]:6.1f}s {event}", flush=True)

    started = time.monotonic()
    injected_at = datetime.now(timezone.utc)
    rt.link_down(ns_a)
    mark("wg0 down in A's namespace")

    def check_probers():
        for p in probers.values():
            _, violation = p.snapshot()
            require(violation is None, f"Isolation violated: {violation}")

        matches_b = [r["ended"] for r in probers["B"].snapshot()[0] if r["result"] == "match"]
        last_b = max([injected_at, *matches_b])
        require((datetime.now(timezone.utc) - last_b).total_seconds() <= args.max_b_gap,
                f"B went more than {args.max_b_gap} s without a match")

    a_new, released = None, False

    try:
        while True:
            require(time.monotonic() - started < args.deadline, f"A did not recover within {args.deadline} s")
            check_probers()

            snapshot = read_holds(args.controller)
            b = find_optional_hold(snapshot, args.profile_b)
            require(b is not None and same_hold(b, b0), "B's reservation changed: it must not be recovered")

            a = find_optional_hold(snapshot, args.profile_a)
            if a is None and not released:
                released = True
                mark("A's faulted hold released")
            elif a is not None and a["id"] != a0["id"]:
                a_new = a
                phase[0] = "recovered"
                mark("A's new hold committed")
                break

            time.sleep(2)

        # The endpoint serves the new route shortly after its hold is in the journal.
        recovered_at = datetime.now(timezone.utc)
        while True:
            require(time.monotonic() - started < args.deadline, f"A did not serve again within {args.deadline} s")
            check_probers()

            after = [r for r in probers["A"].snapshot()[0] if r["started"] >= recovered_at and r["result"] == "match"]
            if after:
                mark("A serves its address again")
                break

            time.sleep(1)

        # A short stretch of normal service on both before the final reads.
        while True:
            rows = {k: p.snapshot()[0] for k, p in probers.items()}
            if all(sum(1 for r in rows[k] if r["phase"] == "recovered" and r["result"] == "match") >= args.settle
                   for k in rows):
                break

            require(time.monotonic() - started < args.deadline + 120, "The endpoints did not settle after the recovery")
            check_probers()
            time.sleep(1)
    finally:
        stop.set()
        for p in probers.values():
            p.join(timeout=args.timeout + 20)

    print("After the recovery:")
    after = read_holds(args.controller)
    a1, b1 = read_hold(after, args.profile_a), read_hold(after, args.profile_b)

    checks = {
        "A: same profile": a1["owner"]["profile_id"] == a0["owner"]["profile_id"],
        "A: new reservation": a1["id"] != a0["id"] and a1["id"] == a_new["id"],
        "A: new namespace": a1["owner"]["namespace"] != ns_a,
        "A: new generation": a1["owner"]["tunnel_generation"] != a0["owner"]["tunnel_generation"],
        "A: same public address": ipaddress.ip_address(a1["ipv4"]) == ip_a,
        "A: same helper epoch (no restart)": a1["owner"]["helper_epoch"] == a0["owner"]["helper_epoch"],
        "A: same runtime": a1["owner"]["runtime_id"] == a0["owner"]["runtime_id"],
        "B: reservation unchanged": same_hold(b1, b0),
        "both: credentials unchanged":
            controller(args.controller, "endpoint-credentials", args.endpoint_a) == credentials_a and
            controller(args.controller, "endpoint-credentials", args.endpoint_b) == credentials_b,
    }

    present = rt.namespaces()
    checks["kernel: A's old namespace gone"] = ns_a not in present
    checks["kernel: A's new namespace and B's present"] = a1["owner"]["namespace"] in present and ns_b in present

    rows = [r for p in probers.values() for r in p.snapshot()[0]]
    with open(out, "w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=list(rows[0]) if rows else ["profile"])
        writer.writeheader()
        for row in rows:
            writer.writerow({**row, "started": row["started"].isoformat(), "ended": row["ended"].isoformat()})

    for label in ("A", "B"):
        mine = [r for r in rows if r["profile"] == label]
        counts = {k: sum(1 for r in mine if r["result"] == k) for k in ("match", "failed", "mismatch", "unexpected-transport")}
        print(f"  {label}: {len(mine)} requests, " + ", ".join(f"{k} {v}" for k, v in counts.items()))

    checks["no mismatch or direct connection"] = not any(r["result"] in ("mismatch", "unexpected-transport") for r in rows)

    for name, ok in checks.items():
        print(f"  {name}: {'yes' if ok else 'NO'}")

    print(f"Results: {out}")
    require(all(checks.values()), "Independent recovery validation failed")
    print("PASS: independent fault and recovery")


if __name__ == "__main__":
    try:
        main()
    except SmokeFailure as e:
        print(f"FAIL: {e}", file=sys.stderr)
        sys.exit(1)
