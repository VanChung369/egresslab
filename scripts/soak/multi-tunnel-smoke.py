#!/usr/bin/env python3
"""Validate 4 or 8 prepared tunnels in one runtime.

Each round sends one request through every profile's SOCKS5 endpoint at once; each must come out at its
own profile's reserved address, and the authority, holds and ownership must stay exactly as first read.
It changes nothing, and never writes or prints the public addresses or the credentials.
"""

import argparse
import concurrent.futures
import csv
import ipaddress
import runpy
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from datetime import datetime, timezone
from pathlib import Path

recovery = runpy.run_path(str(Path(__file__).with_name("dual-tunnel-recovery.py")))
smoke = recovery["smoke"]

SmokeFailure = smoke["SmokeFailure"]
controller = smoke["controller"]
read_hold = smoke["read_hold"]
check_credentials = smoke["check_credentials"]
request = smoke["request"]
classify = smoke["classify"]
SOURCES = smoke["SOURCES"]

require = recovery["require"]
read_holds = recovery["read_holds"]
Runtime = recovery["Runtime"]

VIOLATIONS = ("mismatch", "unexpected-transport")
RESULTS = ("match", "mismatch", "unexpected-transport", "failed")
FIELDS = ("profile", "round", "source", "result", "started", "ended", "started_mono", "ended_mono", "seconds",
          "curl_exit")


def check_ownership(holds):
    """One runtime and helper epoch; a namespace, generation and address of each hold's own."""
    owners = [hold["owner"] for hold in holds]

    def distinct(values):
        return len(set(values)) == len(values)

    checks = {
        "same runtime": len({o["runtime_id"] for o in owners}) == 1,
        "same helper epoch": len({o["helper_epoch"] for o in owners}) == 1,
        "different profiles": distinct([o["profile_id"] for o in owners]),
        "different reservations": distinct([hold["id"] for hold in holds]),
        "different namespaces": distinct([o["namespace"] for o in owners]),
        "different generations": distinct([o["tunnel_generation"] for o in owners]),
        "different addresses": distinct([ipaddress.ip_address(hold["ipv4"]) for hold in holds]),
    }

    for name, ok in checks.items():
        print(f"  {name}: {'yes' if ok else 'NO'}")

    require(all(checks.values()), "Invalid multi-tunnel ownership")

    return [ipaddress.ip_address(hold["ipv4"]) for hold in holds]


def probe(curl, job, round_number, sources, timeout, barrier):
    label, credentials, port, expected = job
    url = sources[(round_number - 1) % len(sources)]

    barrier.wait(timeout=10)

    started = datetime.now(timezone.utc)
    started_mono = time.monotonic()

    try:
        exit_code, meta, body = request(curl, credentials, url, timeout)
    except subprocess.TimeoutExpired:
        exit_code, meta, body = -1, None, None

    ended_mono = time.monotonic()

    return {
        "profile": label,
        "round": round_number,
        "source": url,
        "result": classify(meta, body, port, expected),
        "started": started.isoformat(),
        "ended": datetime.now(timezone.utc).isoformat(),
        "started_mono": started_mono,
        "ended_mono": ended_mono,
        "seconds": round(ended_mono - started_mono, 3),
        "curl_exit": exit_code,
    }


def common_overlap(rows):
    """Whether every request of the round was in flight at one moment, as the client saw it."""
    if not rows:
        return False

    return max(row["started_mono"] for row in rows) < min(row["ended_mono"] for row in rows)


def verify_double_hop(info, labs, hold):
    owner = hold["owner"]
    require(info.get("authorization_configured") is True
            and info.get("runtime_id") == owner["runtime_id"]
            and info.get("helper_id") == owner["helper_epoch"]
            and info.get("public_key_sha256") == hold["public_key_sha256"], "Untrusted Double-hop helper")
    interface = info.get("interface")
    require(type(interface) is int and interface >= 6, "Double-hop traffic is not provisioned")
    matches = [lab for lab in labs if lab.get("profile_id") == owner["profile_id"]]
    require(len(matches) == 1 and matches[0].get("namespace") == owner["namespace"]
            and matches[0].get("state") == "tunnel_configured"
            and matches[0].get("topology") == "double_hop", "Expected the reserved Double-hop lab")


def verify_snapshot(binary, options, before, holds, *, double_hop=False):
    if double_hop:
        require(len(holds) == 1, "Double-hop validation requires exactly one reservation")
    current = read_holds(binary)
    require(current["authority"] == before["authority"], "Reservation authority changed")

    for original in holds:
        require(read_hold(current, original["owner"]["profile_id"]) == original,
                "Reservation changed during validation")

    observation = Runtime.verify_owner(binary, options, *holds)
    if double_hop:
        info, labs = observation
        verify_double_hop(info, labs, holds[0])


def check_results(rows, labels, rounds):
    """Every request of every round matched its own address; returns the rounds fully in flight at once."""
    require(not any(row["result"] in VIOLATIONS for row in rows), "Isolation validation failed")

    for n in range(1, rounds + 1):
        batch = [row for row in rows if row["round"] == n]
        require(sorted(row["profile"] for row in batch) == sorted(labels), f"Round {n} is incomplete")

    require(len(rows) == len(labels) * rounds and all(row["result"] == "match" for row in rows),
            "Not all requests matched their reservations")

    overlapped = sum(common_overlap([row for row in rows if row["round"] == n]) for n in range(1, rounds + 1))
    require(overlapped > 0, "No round had every request in flight at once")

    return overlapped


def write_report(out, rows):
    with open(out, "w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=FIELDS)
        writer.writeheader()
        writer.writerows(rows)


def controller_options(args):
    return ["-runtime", "native"] if args.native else Runtime.controller_options(args, [])


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--controller", required=True, help="path to egresslab-controller-lab")
    parser.add_argument("--slots", type=int, choices=(4, 8), required=True, help="tunnels under test")
    parser.add_argument("--target", nargs=2, action="append", required=True, metavar=("PROFILE_ID", "ENDPOINT_ID"),
                        help="one profile and its endpoint; once per tunnel")
    runtime = parser.add_mutually_exclusive_group(required=True)
    runtime.add_argument("--lima-instance", help="Lima instance (macOS)")
    runtime.add_argument("--wsl-distro", help="WSL2 distribution (Windows)")
    runtime.add_argument("--native", action="store_true", help="the helper runs on this Linux host")
    parser.add_argument("--rounds", type=int, default=20)
    parser.add_argument("--gap", type=float, default=5, help="seconds between rounds")
    parser.add_argument("--timeout", type=int, default=60, help="seconds per request")
    parser.add_argument("--source", action="append", dest="sources", help="address echo URL (repeatable)")
    parser.add_argument("--out", default=None, help="CSV path; default in the temporary directory")
    args = parser.parse_args()

    require(len(args.target) == args.slots, "Wrong target count")
    require(2 <= args.rounds <= 100, "Invalid round count")
    require(1 <= args.timeout <= 120, "Invalid timeout")
    require(0 <= args.gap <= 60, "Invalid gap")

    profiles = [target[0] for target in args.target]
    endpoints = [target[1] for target in args.target]
    require(len(set(profiles)) == len(profiles) and len(set(endpoints)) == len(endpoints),
            "Profiles and endpoints must be distinct")

    curl = shutil.which("curl")
    require(curl is not None, "curl not found")

    sources = tuple(args.sources) if args.sources else SOURCES
    out = args.out or str(Path(tempfile.gettempdir()) /
                          f"multi-tunnel-smoke-{args.slots}-{datetime.now().strftime('%Y%m%d-%H%M%S')}.csv")
    options = controller_options(args)
    labels = [f"T{i + 1}" for i in range(args.slots)]

    for label, profile, endpoint in zip(labels, profiles, endpoints):
        print(f"  {label}: {profile} through {endpoint}")

    print("Holds before:")
    before = read_holds(args.controller)
    holds = [read_hold(before, profile) for profile in profiles]
    expected = check_ownership(holds)

    Runtime.verify_owner(args.controller, options, *holds)
    print("  the runtime's helper and labs own every hold: yes")

    credentials = [controller(args.controller, "endpoint-credentials", endpoint) for endpoint in endpoints]
    require(len({c["listen"] for c in credentials}) == len(credentials), "Endpoints share a listener")
    ports = [check_credentials(c) for c in credentials]
    jobs = list(zip(labels, credentials, ports, expected))

    rows = []

    print(f"Requests: {args.rounds} rounds, all {args.slots} endpoints at once in each")

    try:
        with concurrent.futures.ThreadPoolExecutor(max_workers=args.slots) as pool:
            for n in range(1, args.rounds + 1):
                barrier = threading.Barrier(args.slots)
                futures = [pool.submit(probe, curl, job, n, sources, args.timeout, barrier) for job in jobs]

                try:
                    batch = [future.result() for future in futures]
                except threading.BrokenBarrierError:
                    raise SmokeFailure(f"Round {n} could not start every request together")

                rows.extend(batch)

                counts = {k: sum(1 for row in batch if row["result"] == k) for k in RESULTS}
                print(f"  round {n:3d}: " + ", ".join(f"{k} {v}" for k, v in counts.items() if v) +
                      f"; all in flight at once: {'yes' if common_overlap(batch) else 'no'}"
                      f"; slowest {max(row['seconds'] for row in batch):.3f} s", flush=True)

                require(not any(row["result"] in VIOLATIONS for row in batch), "Isolation validation failed")
                verify_snapshot(args.controller, options, before, holds)

                if n < args.rounds:
                    time.sleep(args.gap)
    finally:
        write_report(out, rows)
        print(f"Results: {out}")

    for label in labels:
        mine = [row for row in rows if row["profile"] == label]
        counts = {k: sum(1 for row in mine if row["result"] == k) for k in RESULTS}
        print(f"  {label}: {len(mine)} requests, " + ", ".join(f"{k} {v}" for k, v in counts.items()))

    overlapped = check_results(rows, labels, args.rounds)
    print(f"  rounds with every request in flight at once: {overlapped} of {args.rounds}")

    require([controller(args.controller, "endpoint-credentials", e) for e in endpoints] == credentials,
            "Endpoint credentials changed")
    verify_snapshot(args.controller, options, before, holds)

    print(f"  distinct public addresses: {len(set(expected))}")
    print("  reservations, ownership and credentials unchanged: yes")
    print(f"PASS: {args.slots}-tunnel public IP validation")


if __name__ == "__main__":
    try:
        main()
    except SmokeFailure as e:
        print(f"FAIL: {e}", file=sys.stderr)
        sys.exit(1)
