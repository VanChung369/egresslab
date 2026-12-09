#!/usr/bin/env python3
"""Fault profile A's tunnel once and check that A recovers on its own while B keeps everything.

Both serve-endpoint processes must run with -recover (B too, so a supervisor that mistakes A's fault
for its own shows). The script takes wg0 down in A's verified namespace once, then only reads. Neither
the public addresses nor the credentials are written or printed.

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


def require(condition, message):
    if not condition:
        raise SmokeFailure(message)


def find_optional_hold(snapshot, profile_id):
    matches = [
        r for r in snapshot["reservations"] if r["owner"]["profile_id"] == profile_id
    ]
    require(len(matches) <= 1, f"More than one reservation for {profile_id}")

    return matches[0] if matches else None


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
            self.prefix = [
                "limactl",
                "shell",
                "--workdir",
                "/",
                args.lima_instance,
                "sudo",
            ]
        else:
            self.prefix = shlex.split(args.root_command)

    def run(self, *command):
        result = subprocess.run(
            [*self.prefix, *command],
            capture_output=True,
            text=True,
            timeout=60,
            stdin=subprocess.DEVNULL,
        )
        require(
            result.returncode == 0, f"Runtime command failed: {' '.join(command[:3])}"
        )

        return result.stdout

    def namespaces(self):
        return {
            line.split()[0]
            for line in self.run("ip", "netns", "list").splitlines()
            if line.strip()
        }

    def link_down(self, namespace):
        # Only a name of the lab pattern reaches the command line.
        require(NAMESPACE.match(namespace) is not None, "Unexpected namespace name")
        self.run("ip", "-n", namespace, "link", "set", "wg0", "down")

    @staticmethod
    def controller_options(args, prefix):
        """The controller's flags for the same runtime; None for an arbitrary root command."""
        if args.lima_instance:
            return ["-runtime", "lima", "-lima-instance", args.lima_instance]

        if args.wsl_distro:
            return ["-runtime", "wsl", "-wsl-distro", args.wsl_distro]

        return ["-runtime", "native"] if prefix in (["sudo"], ["sudo", "-n"]) else None

    @staticmethod
    def verify_owner(binary, options, *holds):
        """The runtime's helper must be the epoch that prepared each hold, its lab the hold's own."""
        info = controller(binary, *options, "helper-info")
        require(
            info.get("authorization_configured"), "Helper authorization unavailable"
        )

        labs = controller(binary, *options, "list-labs")["labs"]

        for hold in holds:
            owner = hold["owner"]
            require(
                info.get("runtime_id") == owner["runtime_id"]
                and info.get("helper_id") == owner["helper_epoch"]
                and info.get("public_key_sha256") == hold["public_key_sha256"],
                "Helper ownership mismatch",
            )

            matches = [lab for lab in labs if lab["profile_id"] == owner["profile_id"]]
            require(
                len(matches) == 1
                and matches[0]["namespace"] == owner["namespace"]
                and matches[0]["state"] == "tunnel_configured",
                "Lab ownership mismatch",
            )

        return info, labs


def maximum_match_gap(rows, started, now):
    """The longest stretch on the monotonic clock without a match, ended or still running."""
    matches = sorted(
        row["ended_mono"]
        for row in rows
        if row["result"] == "match" and started <= row["ended_mono"] <= now
    )
    points = [started, *matches, now]

    return max(right - left for left, right in zip(points, points[1:]))


def write_report(out, probers):
    rows = [row for prober in probers.values() for row in prober.snapshot()[0]]

    with open(out, "w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=list(rows[0]) if rows else ["profile"])
        writer.writeheader()

        for row in rows:
            writer.writerow(
                {
                    **row,
                    "started": row["started"].isoformat(),
                    "ended": row["ended"].isoformat(),
                }
            )

    return rows


class Prober(threading.Thread):
    def __init__(
        self,
        label,
        curl,
        credentials,
        port,
        expected,
        sources,
        interval,
        timeout,
        phase,
        stop,
    ):
        super().__init__(daemon=True)
        self.label, self.curl, self.credentials, self.port = (
            label,
            curl,
            credentials,
            port,
        )
        self.expected, self.sources, self.interval, self.timeout = (
            expected,
            sources,
            interval,
            timeout,
        )
        self.phase, self.stop = phase, stop
        self.rows, self.violation, self.lock = [], None, threading.Lock()

    def run(self):
        i = 0

        while not self.stop.is_set():
            url = self.sources[i % len(self.sources)]
            started = datetime.now(timezone.utc)
            clock = time.monotonic()
            request_phase = self.phase[0]

            try:
                exit_code, meta, body = request(
                    self.curl, self.credentials, url, self.timeout
                )
            except subprocess.TimeoutExpired:
                exit_code, meta, body = -1, None, None

            result = classify(meta, body, self.port, self.expected)

            with self.lock:
                ended_mono = time.monotonic()
                self.rows.append(
                    {
                        "profile": self.label,
                        "phase": request_phase,
                        "source": url,
                        "result": result,
                        "started": started,
                        "ended": datetime.now(timezone.utc),
                        "started_mono": clock,
                        "ended_mono": ended_mono,
                        "seconds": round(ended_mono - clock, 3),
                        "curl_exit": exit_code,
                    }
                )

                if (
                    result in ("mismatch", "unexpected-transport")
                    and self.violation is None
                ):
                    self.violation = f"{self.label}: {result}"

            i += 1
            self.stop.wait(self.interval)

    def snapshot(self):
        with self.lock:
            return list(self.rows), self.violation


def first_match(label, curl, credentials, port, expected, sources, timeout, tries=3):
    for i in range(tries):
        exit_code, meta, body = request(
            curl, credentials, sources[i % len(sources)], timeout
        )
        result = classify(meta, body, port, expected)
        require(
            result not in ("mismatch", "unexpected-transport"),
            f"{label} before the fault: {result}",
        )

        if result == "match":
            return

        time.sleep(3)

    raise SmokeFailure(f"{label} did not work before the fault")


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--controller", required=True, help="path to egresslab-controller-lab"
    )
    parser.add_argument(
        "--profile-a", required=True, help="the profile whose tunnel is faulted"
    )
    parser.add_argument(
        "--profile-b", required=True, help="the profile that must stay untouched"
    )
    parser.add_argument("--endpoint-a", required=True)
    parser.add_argument("--endpoint-b", required=True)
    runtime = parser.add_mutually_exclusive_group(required=True)
    runtime.add_argument("--wsl-distro", help="WSL2 distribution (Windows)")
    runtime.add_argument("--lima-instance", help="Lima instance (macOS)")
    runtime.add_argument(
        "--root-command", help="prefix that runs a command as root in the runtime"
    )
    parser.add_argument(
        "--approve-fault",
        action="store_true",
        help="take A's wg0 down; without it, only checks",
    )
    parser.add_argument(
        "--deadline",
        type=int,
        default=300,
        help="seconds for A to serve again after the fault",
    )
    parser.add_argument(
        "--max-b-gap",
        type=int,
        default=90,
        help="most seconds B may go without a match",
    )
    parser.add_argument(
        "--interval",
        type=float,
        default=3.0,
        help="seconds between one endpoint's requests",
    )
    parser.add_argument("--timeout", type=int, default=30, help="seconds per request")
    parser.add_argument(
        "--settle",
        type=int,
        default=3,
        help="matches each endpoint needs after the recovery",
    )
    parser.add_argument(
        "--source",
        action="append",
        dest="sources",
        help="address echo URL (repeatable)",
    )
    parser.add_argument(
        "--out", default=None, help="CSV path; default in the temporary directory"
    )
    args = parser.parse_args()

    curl = shutil.which("curl")
    require(curl is not None, "curl not found")
    require(
        args.profile_a != args.profile_b and args.endpoint_a != args.endpoint_b,
        "two distinct profiles and endpoints are required",
    )

    sources = tuple(args.sources) if args.sources else SOURCES
    out = args.out or os.path.join(
        tempfile.gettempdir(),
        f"dual-tunnel-recovery-{datetime.now().strftime('%Y%m%d-%H%M%S')}.csv",
    )
    rt = Runtime(args)

    print("Before the fault:")
    before = read_holds(args.controller)
    a0, b0 = read_hold(before, args.profile_a), read_hold(before, args.profile_b)
    check_ownership(a0, b0)

    credentials_a = controller(args.controller, "endpoint-credentials", args.endpoint_a)
    credentials_b = controller(args.controller, "endpoint-credentials", args.endpoint_b)
    require(
        credentials_a["listen"] != credentials_b["listen"], "Endpoints share a listener"
    )
    port_a, port_b = check_credentials(credentials_a), check_credentials(credentials_b)

    ns_a, ns_b = a0["owner"]["namespace"], b0["owner"]["namespace"]
    present = rt.namespaces()
    require(
        NAMESPACE.match(ns_a) and NAMESPACE.match(ns_b), "Unexpected namespace names"
    )
    require(
        ns_a in present and ns_b in present,
        "A hold's namespace is missing from the runtime",
    )
    print("  both namespaces present: yes")

    ip_a, ip_b = ipaddress.ip_address(a0["ipv4"]), ipaddress.ip_address(b0["ipv4"])
    first_match("A", curl, credentials_a, port_a, ip_a, sources, args.timeout)
    first_match("B", curl, credentials_b, port_b, ip_b, sources, args.timeout)
    print("  A and B serve their own addresses: yes")

    options = Runtime.controller_options(args, rt.prefix)
    if options is not None:
        Runtime.verify_owner(args.controller, options, a0, b0)
        print("  the runtime's helper and labs own both holds: yes")

    if not args.approve_fault:
        print("Checks passed. Nothing was injected: rerun with --approve-fault.")
        return

    # Read again right before the fault: an arbitrary root command never gets one.
    require(options is not None, "Fault injection requires a known runtime target")

    current = read_holds(args.controller)
    require(
        current["authority"] == before["authority"], "Reservation authority changed"
    )
    require(
        read_hold(current, args.profile_a) == a0
        and read_hold(current, args.profile_b) == b0,
        "Reservation changed before injection",
    )
    Runtime.verify_owner(args.controller, options, a0, b0)

    phase, stop = ["fault"], threading.Event()
    probers = {
        "A": Prober(
            "A",
            curl,
            credentials_a,
            port_a,
            ip_a,
            sources,
            args.interval,
            args.timeout,
            phase,
            stop,
        ),
        "B": Prober(
            "B",
            curl,
            credentials_b,
            port_b,
            ip_b,
            sources,
            args.interval,
            args.timeout,
            phase,
            stop,
        ),
    }

    started = time.monotonic()

    def mark(event):
        print(f"  t+{time.monotonic() - started:6.1f}s {event}", flush=True)

    def check_probers():
        for p in probers.values():
            _, violation = p.snapshot()
            require(violation is None, f"Isolation violated: {violation}")

        gap = maximum_match_gap(probers["B"].snapshot()[0], started, time.monotonic())
        require(gap <= args.max_b_gap, f"B observation gap exceeded: {gap:.2f}s")

    def check_reservations():
        snapshot = read_holds(args.controller)
        require(snapshot["authority"] == before["authority"], "Authority changed")
        require(
            find_optional_hold(snapshot, args.profile_b) == b0, "B reservation changed"
        )

        return find_optional_hold(snapshot, args.profile_a)

    for p in probers.values():
        p.start()

    a_new, released, rows = None, False, []

    try:
        rt.link_down(ns_a)
        mark("wg0 down in A's namespace")

        while True:
            require(
                time.monotonic() - started < args.deadline,
                f"A did not recover within {args.deadline} s",
            )
            check_probers()

            a = check_reservations()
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
        recovered_mono = time.monotonic()
        while True:
            require(
                time.monotonic() - started < args.deadline,
                f"A did not serve again within {args.deadline} s",
            )
            check_probers()
            require(check_reservations() == a_new, "Replacement reservation changed")

            if any(
                r["started_mono"] >= recovered_mono and r["result"] == "match"
                for r in probers["A"].snapshot()[0]
            ):
                mark("A serves its address again")
                break

            time.sleep(1)

        # A short stretch of normal service on both before the final reads.
        while True:
            check_probers()
            require(check_reservations() == a_new, "Replacement reservation changed")

            recovered = {
                k: sum(
                    1
                    for r in p.snapshot()[0]
                    if r["phase"] == "recovered" and r["result"] == "match"
                )
                for k, p in probers.items()
            }
            if all(n >= args.settle for n in recovered.values()):
                break

            require(
                time.monotonic() - started < args.deadline + 120,
                "The endpoints did not settle after the recovery",
            )
            time.sleep(1)
    finally:
        stop.set()
        for p in probers.values():
            p.join(timeout=args.timeout + 20)

        rows = write_report(out, probers)
        print(f"Results: {out}")

    print("After the recovery:")
    after = read_holds(args.controller)
    a1, b1 = read_hold(after, args.profile_a), read_hold(after, args.profile_b)

    checks = {
        "A: same profile": a1["owner"]["profile_id"] == a0["owner"]["profile_id"],
        "A: new reservation": a1["id"] != a0["id"] and a1 == a_new,
        "A: new namespace": a1["owner"]["namespace"] != ns_a,
        "A: new generation": a1["owner"]["tunnel_generation"]
        != a0["owner"]["tunnel_generation"],
        "A: same public address": ipaddress.ip_address(a1["ipv4"]) == ip_a,
        "A: same helper epoch (no restart)": a1["owner"]["helper_epoch"]
        == a0["owner"]["helper_epoch"],
        "A: same runtime": a1["owner"]["runtime_id"] == a0["owner"]["runtime_id"],
        "B: reservation unchanged": b1 == b0,
        "both: credentials unchanged": controller(
            args.controller, "endpoint-credentials", args.endpoint_a
        )
        == credentials_a
        and controller(args.controller, "endpoint-credentials", args.endpoint_b)
        == credentials_b,
        "B: longest gap without a match within the limit": maximum_match_gap(
            probers["B"].snapshot()[0], started, time.monotonic()
        )
        <= args.max_b_gap,
    }

    present = rt.namespaces()
    checks["kernel: A's old namespace gone"] = ns_a not in present
    checks["kernel: A's new namespace and B's present"] = (
        a1["owner"]["namespace"] in present and ns_b in present
    )

    for label in ("A", "B"):
        mine = [r for r in rows if r["profile"] == label]
        counts = {
            k: sum(1 for r in mine if r["result"] == k)
            for k in ("match", "failed", "mismatch", "unexpected-transport")
        }
        print(
            f"  {label}: {len(mine)} requests, "
            + ", ".join(f"{k} {v}" for k, v in counts.items())
        )

    checks["no mismatch or direct connection"] = not any(
        r["result"] in ("mismatch", "unexpected-transport") for r in rows
    )

    for name, ok in checks.items():
        print(f"  {name}: {'yes' if ok else 'NO'}")

    require(all(checks.values()), "Independent recovery validation failed")
    print("PASS: independent fault and recovery")


if __name__ == "__main__":
    try:
        main()
    except SmokeFailure as e:
        print(f"FAIL: {e}", file=sys.stderr)
        sys.exit(1)
