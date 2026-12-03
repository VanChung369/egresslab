#!/usr/bin/env python3
"""Check two prepared tunnels' egress and ownership at a fixed interval, for hours.

Each round sends one request through both profiles' SOCKS5 endpoints at the same time; each must come
out at its own profile's reserved address. After every round the authority, both holds, the runtime's
ownership of them and the endpoints' credentials must be exactly as first read, so a tunnel that
recovered into another generation, a new helper epoch or a reservation that changed stops the run at
once, as does a request that came out at the wrong address or not through its endpoint. Failed
requests (no answer) are allowed up to --max-failed in all, but never two rounds in a row for one
profile, and each profile needs a match. A round late by a whole interval on the monotonic clock, or a
wall clock that ran a whole interval away from it (a host that slept, or a clock step), stops the run.
With --root-script it also samples the helper's memory, descriptors, threads and process identity every
--sample-every seconds; a helper process or lab count that changed stops the run too.

It starts, restarts, recovers and releases nothing. Neither the public addresses nor the credentials are
written or printed. OUT must be new or empty. It gets requests.csv and samples.csv, both flushed as they
grow, and summary.json, written however the run ends once OUT exists. Creating OUT/STOP ends the run
early, as a failure.

Runtimes: --wsl-distro (Windows), --lima-instance (macOS) or --native (Linux, root through sudo -n).
"""

import argparse
import concurrent.futures
import csv
import json
import math
import re
import runpy
import shutil
import sys
import tempfile
import threading
import time
from datetime import datetime, timezone
from pathlib import Path
from types import SimpleNamespace

multi = runpy.run_path(str(Path(__file__).with_name("multi-tunnel-smoke.py")))

SmokeFailure = multi["SmokeFailure"]
require = multi["require"]
controller = multi["controller"]
read_holds = multi["read_holds"]
read_hold = multi["read_hold"]
check_ownership = multi["check_ownership"]
check_credentials = multi["check_credentials"]
verify_snapshot = multi["verify_snapshot"]
controller_options = multi["controller_options"]
probe = multi["probe"]
Runtime = multi["Runtime"]
SOURCES = multi["SOURCES"]
FIELDS = multi["FIELDS"]
RESULTS = multi["RESULTS"]
VIOLATIONS = multi["VIOLATIONS"]

LABELS = ("A", "B")
FAILED_IN_A_ROW = 2
IDENTITY = re.compile(r"^[0-9]+:[0-9]+$")
SAMPLE_FIELDS = ("time", "elapsed_min", "helper_alive", "helper_rss_kb", "helper_fds", "helper_threads",
                 "namespaces", "proxy_processes", "helper_identity")


class Stopped(Exception):
    pass


def parse_sample(text):
    """wsl-root.sh soak-sample: alive,rss_kb,fds,threads,namespaces,proxy_processes,PID:STARTTIME."""
    fields = text.strip().split(",")
    require(len(fields) == 7 and all(f.isdigit() for f in fields[:6]), "Unexpected resource sample")

    return dict(zip(SAMPLE_FIELDS[2:], [int(f) for f in fields[:6]] + [fields[6]]))


class Report:
    def __init__(self, out, args, planned_rounds):
        self.out = Path(out)
        self.counts = {label: dict.fromkeys(RESULTS, 0) for label in LABELS}
        self.summary = {
            "started": datetime.now(timezone.utc).isoformat(),
            "ended": None,
            "hours": args.hours,
            "interval": args.interval,
            "timeout": args.timeout,
            "max_failed": args.max_failed,
            "planned_rounds": planned_rounds,
            "completed_rounds": 0,
            "planned_requests": planned_rounds * len(LABELS),
            "requests": 0,
            "counts": self.counts,
            "failed": 0,
            "violations": 0,
            "max_late_seconds": 0.0,
            "max_wall_drift_seconds": 0.0,
            "samples": 0,
            "helper_identity": None,
            "exit_reason": None,
            "pass": False,
        }
        self.rows_file = open(self.out / "requests.csv", "w", newline="")
        self.rows = csv.DictWriter(self.rows_file, fieldnames=FIELDS)
        self.rows.writeheader()
        self.samples_file = open(self.out / "samples.csv", "w", newline="")
        self.samples = csv.DictWriter(self.samples_file, fieldnames=SAMPLE_FIELDS)
        self.samples.writeheader()

    def add_round(self, batch, late, drift):
        self.rows.writerows(batch)
        self.rows_file.flush()

        for row in batch:
            self.counts[row["profile"]][row["result"]] += 1

        s = self.summary
        s["completed_rounds"] += 1
        s["requests"] += len(batch)
        s["failed"] = sum(c["failed"] for c in self.counts.values())
        s["violations"] = sum(c[v] for c in self.counts.values() for v in VIOLATIONS)
        s["max_late_seconds"] = max(s["max_late_seconds"], round(late, 3))
        s["max_wall_drift_seconds"] = max(s["max_wall_drift_seconds"], round(abs(drift), 3))

    def add_sample(self, sample, elapsed):
        self.samples.writerow({"time": datetime.now(timezone.utc).isoformat(),
                               "elapsed_min": round(elapsed / 60, 1), **sample})
        self.samples_file.flush()
        self.summary["samples"] += 1

    def close(self, exit_reason, passed):
        self.rows_file.close()
        self.samples_file.close()
        self.summary.update(ended=datetime.now(timezone.utc).isoformat(), exit_reason=exit_reason, **{"pass": passed})
        (self.out / "summary.json").write_text(json.dumps(self.summary, indent=2) + "\n")


class Soak:
    """The schedule: round n starts at start + (n - 1) * interval on the monotonic clock, samples between."""

    def __init__(self, args, report, check, sample, run_round):
        self.args, self.report = args, report
        self.check, self.sample, self.run_round = check, sample, run_round
        self.now, self.sleep, self.wall = time.monotonic, time.sleep, time.time
        self.first_sample = None
        self.next_sample = None

    def take_sample(self, elapsed):
        sample = self.sample()
        self.report.add_sample(sample, elapsed)
        require(sample["helper_alive"] == 1, "Helper not running")
        require(IDENTITY.match(sample["helper_identity"]) is not None, "Helper process identity unreadable")

        if self.first_sample is None:
            self.first_sample = sample
            self.report.summary["helper_identity"] = "stable"

        if sample["helper_identity"] != self.first_sample["helper_identity"]:
            self.report.summary["helper_identity"] = "changed"
            raise SmokeFailure("Helper process identity changed")

        require(sample["namespaces"] == self.first_sample["namespaces"], "Lab namespace count changed")

    def wait_until(self, due, start):
        while True:
            t = self.now()

            if self.sample is not None and t >= self.next_sample:
                self.take_sample(t - start)
                while self.next_sample <= t:
                    self.next_sample += self.args.sample_every
                continue

            if Path(self.args.stop_file).exists():
                raise Stopped(f"Stopped by {self.args.stop_file}")

            if t >= due:
                return t

            wake = min(due, self.next_sample) if self.sample is not None else due
            self.sleep(max(0.0, min(1.0, wake - t)))

    def run(self, planned_rounds):
        start, wall_start = self.now(), self.wall()
        self.next_sample = start
        a = self.args
        failed_in_a_row = dict.fromkeys(LABELS, 0)

        for n in range(1, planned_rounds + 1):
            due = start + (n - 1) * a.interval
            t = self.wait_until(due, start)
            late = t - due
            # macOS and Linux stop the monotonic clock while the host sleeps; the wall clock goes on.
            drift = (self.wall() - wall_start) - (t - start)
            require(late < a.interval, f"Round {n} started {late:.0f} s late")
            require(abs(drift) < a.interval,
                    f"Round {n}: the wall clock is {drift:.0f} s off the schedule (the host slept or its clock stepped)")

            batch = self.run_round(n)
            self.report.add_round(batch, late, drift)

            counts = {k: sum(1 for row in batch if row["result"] == k) for k in RESULTS}
            print(f"  round {n}/{planned_rounds}: " + ", ".join(f"{k} {v}" for k, v in counts.items() if v) +
                  f"; slowest {max(row['seconds'] for row in batch):.3f} s", flush=True)

            require(not any(row["result"] in VIOLATIONS for row in batch), f"Isolation validation failed in round {n}")
            require(self.report.summary["failed"] <= a.max_failed,
                    f"{self.report.summary['failed']} failed requests, more than {a.max_failed}")

            for row in batch:
                failed_in_a_row[row["profile"]] = failed_in_a_row[row["profile"]] + 1 if row["result"] == "failed" else 0
            for label, k in failed_in_a_row.items():
                require(k < FAILED_IN_A_ROW, f"{label} failed {k} rounds in a row")

            self.check()

        if self.sample is not None:
            self.take_sample(self.now() - start)


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--controller", required=True, help="path to egresslab-controller-lab")
    parser.add_argument("--target", nargs=2, action="append", required=True, metavar=("PROFILE_ID", "ENDPOINT_ID"),
                        help="one profile and its endpoint; A first, then B")
    runtime = parser.add_mutually_exclusive_group(required=True)
    runtime.add_argument("--lima-instance", help="Lima instance (macOS)")
    runtime.add_argument("--wsl-distro", help="WSL2 distribution (Windows)")
    runtime.add_argument("--native", action="store_true", help="the helper runs on this Linux host")
    parser.add_argument("--hours", type=float, default=24.0)
    parser.add_argument("--interval", type=int, default=120, help="seconds from one round's start to the next")
    parser.add_argument("--timeout", type=int, default=30, help="seconds per request")
    parser.add_argument("--max-failed", type=int, default=0,
                        help="failed requests (no answer, an error, or no address) the run tolerates")
    parser.add_argument("--root-script", help="wsl-root.sh's path inside the runtime; enables resource samples")
    parser.add_argument("--sample-every", type=int, default=60, help="seconds between resource samples")
    parser.add_argument("--source", action="append", dest="sources", help="address echo URL (repeatable)")
    parser.add_argument("--out", default=None, help="output directory; default in the temporary directory")
    parser.add_argument("--stop-file", default=None, help="a file whose creation ends the run; default OUT/STOP")
    args = parser.parse_args()

    if len(args.target) != 2:
        parser.error("Exactly two --target")
    if not 0 < args.hours <= 72:
        parser.error("Invalid hours")
    if not 10 <= args.interval <= 3600:
        parser.error("Invalid interval")
    if not 1 <= args.timeout < args.interval or args.timeout > 120:
        parser.error("Invalid timeout")
    if not 0 <= args.max_failed:
        parser.error("Invalid failed request limit")
    if not 10 <= args.sample_every <= 3600:
        parser.error("Invalid sample interval")

    # The epsilon keeps 4.1 h of 120 s at 123 rounds, which float division puts just under.
    planned_rounds = math.floor(args.hours * 3600 / args.interval + 1e-9)
    if planned_rounds < 1:
        parser.error("Shorter than one interval")

    profiles = [t[0] for t in args.target]
    endpoints = [t[1] for t in args.target]
    if len(set(profiles)) != 2 or len(set(endpoints)) != 2:
        parser.error("Profiles and endpoints must be distinct")

    curl = shutil.which("curl")
    require(curl is not None, "curl not found")

    out = Path(args.out or Path(tempfile.gettempdir()) / f"dual-tunnel-soak-{datetime.now().strftime('%Y%m%d-%H%M%S')}")
    # An earlier run's summary must never stand for this one.
    require(not out.exists() or (out.is_dir() and not any(out.iterdir())), "The output directory is not empty")
    out.mkdir(parents=True, exist_ok=True)
    args.stop_file = args.stop_file or str(out / "STOP")
    report = Report(out, args, planned_rounds)

    exit_reason, passed = "completed", False
    try:
        run_soak(args, report, planned_rounds, profiles, endpoints, curl)
        s = report.summary
        passed = s["completed_rounds"] == planned_rounds and s["requests"] == s["planned_requests"]
        require(passed, "Not every round completed")
        unmatched = [label for label in LABELS if report.counts[label]["match"] == 0]
        passed = not unmatched
        require(passed, f"No match for {', '.join(unmatched)}")
    except (SmokeFailure, Stopped) as e:
        exit_reason, passed = str(e), False
        raise
    except KeyboardInterrupt:
        exit_reason, passed = "Interrupted", False
        raise
    except BaseException as e:
        exit_reason, passed = f"Error: {type(e).__name__}", False
        raise
    finally:
        report.close(exit_reason, passed)
        print(f"Summary: {out / 'summary.json'}")

    for label in LABELS:
        print(f"  {label}: " + ", ".join(f"{k} {v}" for k, v in report.counts[label].items()))
    print(f"  failed requests: {report.summary['failed']} (at most {args.max_failed})")
    print("  reservations, generations, helper epoch and credentials unchanged: yes")
    print(f"PASS: {planned_rounds} rounds, {report.summary['requests']} requests")


def run_soak(args, report, planned_rounds, profiles, endpoints, curl):
    require(not Path(args.stop_file).exists(), "The stop file already exists")
    options = controller_options(args)
    sources = tuple(args.sources) if args.sources else SOURCES

    for label, profile, endpoint in zip(LABELS, profiles, endpoints):
        print(f"  {label}: {profile} through {endpoint}")

    print("Holds before:")
    before = read_holds(args.controller)
    holds = [read_hold(before, profile) for profile in profiles]
    expected = check_ownership(holds)
    Runtime.verify_owner(args.controller, options, *holds)
    print("  the runtime's helper and labs own both holds: yes")

    credentials = [controller(args.controller, "endpoint-credentials", e) for e in endpoints]
    require(len({c["listen"] for c in credentials}) == 2, "Endpoints share a listener")
    ports = [check_credentials(c) for c in credentials]
    jobs = list(zip(LABELS, credentials, ports, expected))

    sample = None
    if args.root_script:
        root = Runtime(SimpleNamespace(wsl_distro=args.wsl_distro, lima_instance=args.lima_instance,
                                       root_command="sudo -n"))
        sample = lambda: parse_sample(root.run("bash", args.root_script, "soak-sample"))

    def check():
        verify_snapshot(args.controller, options, before, holds)
        require([controller(args.controller, "endpoint-credentials", e) for e in endpoints] == credentials,
                "Endpoint credentials changed")

    print(f"Soak: {planned_rounds} rounds every {args.interval} s, both endpoints at once; output in {report.out}")

    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        def run_round(n):
            barrier = threading.Barrier(2)
            futures = [pool.submit(probe, curl, job, n, sources, args.timeout, barrier) for job in jobs]

            try:
                return [future.result() for future in futures]
            except threading.BrokenBarrierError:
                raise SmokeFailure(f"Round {n} could not start both requests together")

        Soak(args, report, check, sample, run_round).run(planned_rounds)


if __name__ == "__main__":
    try:
        main()
    except (SmokeFailure, Stopped) as e:
        print(f"FAIL: {e}", file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        print("FAIL: interrupted", file=sys.stderr)
        sys.exit(1)
