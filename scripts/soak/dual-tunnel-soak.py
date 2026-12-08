#!/usr/bin/env python3
"""Check two prepared tunnels' egress and ownership at a fixed interval, for hours.

Each round sends one request through every selected profile's SOCKS5 endpoint at once. Each must come out at its
own profile's reserved address, and the authority, holds, ownership and endpoint credentials must stay
exactly as first read. Failed requests are allowed up to --max-failed, never two rounds in a row for one
profile. A round late by a whole interval, or a wall clock that ran an interval away from the monotonic
one (a host that slept, a clock step), stops the run; so does a sampled helper or endpoint process that
changed or ended, or a lab or table count that changed (--root-script, --endpoint-pid). The run waits
out the whole --hours; a run that ends sooner is no pass.

It starts, restarts, recovers and releases nothing, and never writes or prints the public addresses or
the credentials. OUT must be new or empty; creating OUT/STOP ends the run early, as a failure.

Runtimes: --wsl-distro (Windows), --lima-instance (macOS) or --native (Linux, root through sudo -n).
"""

import argparse
import concurrent.futures
import csv
import json
import math
import os
import re
import runpy
import shutil
import subprocess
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
RUNTIME_FIELDS = ("helper_alive", "helper_rss_kb", "helper_fds", "helper_threads", "namespaces", "proxy_processes",
                  "underlay_tables", "helper_identity")
ENDPOINT_STATS = ("rss_kb", "fds", "threads", "identity")
ENDPOINT_FIELDS = tuple(f"endpoint_{label.lower()}_{stat}" for label in LABELS for stat in ENDPOINT_STATS)
CONTROLLER_FIELDS = tuple(f"controller_{stat}" for stat in ENDPOINT_STATS)
SAMPLE_FIELDS = ("time", "elapsed_min", *RUNTIME_FIELDS, *ENDPOINT_FIELDS)
CONTROLLER = "egresslab-controller-lab"
DESKTOP_CONTROLLER = "egresslab-controller"


class Stopped(Exception):
    pass


def parse_sample(text):
    """wsl-root.sh soak-sample: alive,rss_kb,fds,threads,namespaces,proxy_processes,tables,PID:STARTTIME."""
    fields = text.strip().split(",")
    require(len(fields) == 8 and all(f.isdigit() for f in fields[:7]), "Unexpected resource sample")

    return dict(zip(RUNTIME_FIELDS, [int(f) for f in fields[:7]] + [fields[7]]))


def host_command(*args):
    try:
        return subprocess.run(args, capture_output=True, text=True, timeout=30, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.TimeoutExpired) as e:
        raise SmokeFailure(f"Endpoint sample failed: {type(e).__name__}")


def read_endpoint(pid, platform=None, proc="/proc", *, executable=CONTROLLER):
    """Read a listener process's RSS, descriptors or handles, threads and start time."""
    platform = platform or sys.platform

    if platform == "win32":
        script = ("$p = Get-Process -Id %d -ErrorAction Stop; '{0},{1},{2},{3},{4}' -f $p.ProcessName, "
                  "[int64]($p.WorkingSet64 / 1024), $p.HandleCount, $p.Threads.Count, $p.StartTime.ToFileTimeUtc()") % pid
        result = host_command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
        fields = result.stdout.strip().split(",")
        require(result.returncode == 0 and len(fields) == 5, f"Endpoint process {pid} is gone")
        name, rss, fds, threads, started = fields
    elif platform == "darwin":
        result = host_command("ps", "-o", "rss=,lstart=,comm=", "-p", str(pid))
        parts = result.stdout.strip().split(None, 6)
        require(result.returncode == 0 and len(parts) == 7, f"Endpoint process {pid} is gone")
        rss, started, name = parts[0], "-".join(parts[1:6]), parts[6]
        listing = host_command("ps", "-M", "-o", "stat=", "-p", str(pid))
        files = host_command("lsof", "-nP", "-a", "-p", str(pid), "-F", "f")
        require(listing.returncode == 0 and files.returncode == 0, f"Endpoint process {pid} is gone")
        threads = len([line for line in listing.stdout.splitlines() if line.strip()]) - 1
        fds = sum(1 for line in files.stdout.splitlines() if line.startswith("f") and line[1:].isdigit())
    else:
        proc = Path(proc) / str(pid)
        try:
            name = os.readlink(proc / "exe")
            status = (proc / "status").read_text()
            started = (proc / "stat").read_text().rsplit(") ", 1)[1].split()[19]
            fds = len(os.listdir(proc / "fd"))
        except (OSError, IndexError):
            raise SmokeFailure(f"Endpoint process {pid} is gone")
        values = dict(line.split(":", 1) for line in status.splitlines() if ":" in line)
        rss = values.get("VmRSS", "").split()[0] if values.get("VmRSS", "").split() else ""
        threads = values.get("Threads", "").strip()

    require(Path(name.replace("\\", "/")).name.removesuffix(".exe") == executable,
            f"Endpoint process {pid} is not {executable}")
    require(all(str(v).isdigit() for v in (rss, fds, threads)), f"Endpoint process {pid}: unreadable sample")

    return {"rss_kb": int(rss), "fds": int(fds), "threads": int(threads), "identity": f"{pid}:{started}"}


def endpoint_sample(pids, read=read_endpoint):
    sample = {}

    for label, pid in zip(LABELS, pids):
        sample.update({f"endpoint_{label.lower()}_{k}": v for k, v in read(pid).items()})

    return sample


class Report:
    def __init__(self, out, args, planned_rounds):
        self.out = Path(out)
        self.labels = LABELS[:len(args.target)]
        self.counts = {label: dict.fromkeys(RESULTS, 0) for label in self.labels}
        self.summary = {
            "workload_kind": "single-double-hop" if args.single_double_hop else "dual-profile",
            "started": datetime.now(timezone.utc).isoformat(),
            "ended": None,
            "hours": args.hours,
            "interval": args.interval,
            "timeout": args.timeout,
            "max_failed": args.max_failed,
            "planned_rounds": planned_rounds,
            "completed_rounds": 0,
            "planned_requests": planned_rounds * len(self.labels),
            "requests": 0,
            "counts": self.counts,
            "failed": 0,
            "violations": 0,
            "max_late_seconds": 0.0,
            "max_wall_drift_seconds": 0.0,
            "samples": 0,
            "helper_identity": None,
            "endpoint_identity": None,
            "duration_seconds": round(args.hours * 3600, 3),
            "elapsed_seconds": None,
            "wall_elapsed_seconds": None,
            "exit_reason": None,
            "pass": False,
        }
        self.rows_file = open(self.out / "requests.csv", "w", newline="")
        self.rows = csv.DictWriter(self.rows_file, fieldnames=FIELDS)
        self.rows.writeheader()
        self.samples_file = open(self.out / "samples.csv", "w", newline="")
        self.samples = csv.DictWriter(self.samples_file, fieldnames=(
            (*SAMPLE_FIELDS, *CONTROLLER_FIELDS) if args.controller_pid else SAMPLE_FIELDS
        ))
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
        self.last_sample_at = None

    def take_sample(self, elapsed):
        sample = self.sample()
        self.report.add_sample(sample, elapsed)
        self.last_sample_at = self.now()
        require(sample["helper_alive"] != 0, "Helper not running")
        require(sample["helper_alive"] == 1, f"{sample['helper_alive']} helpers running")
        require(IDENTITY.match(sample["helper_identity"]) is not None, "Helper process identity unreadable")

        if self.first_sample is None:
            self.first_sample = sample
            self.report.summary["helper_identity"] = "stable"
            if "endpoint_a_identity" in sample or "controller_identity" in sample:
                self.report.summary["endpoint_identity"] = "stable"

        if sample["helper_identity"] != self.first_sample["helper_identity"]:
            self.report.summary["helper_identity"] = "changed"
            raise SmokeFailure("Helper process identity changed")

        identities = [(f"endpoint_{label.lower()}_identity", f"Endpoint {label}") for label in self.report.labels]
        if self.args.controller_pid:
            identities.append(("controller_identity", "Controller"))
        for key, name in identities:
            if sample.get(key) != self.first_sample.get(key):
                self.report.summary["endpoint_identity"] = "changed"
                raise SmokeFailure(f"{name} process changed")

        require(sample["namespaces"] == self.first_sample["namespaces"], "Lab namespace count changed")
        require(sample["underlay_tables"] == self.first_sample["underlay_tables"], "Underlay table count changed")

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
        failed_in_a_row = dict.fromkeys(self.report.labels, 0)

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

        # The rounds end an interval or more before the duration does; the run lasts all of it.
        end = start + a.hours * 3600
        t = self.wait_until(end, start)
        drift = (self.wall() - wall_start) - (t - start)
        self.report.summary["max_wall_drift_seconds"] = max(self.report.summary["max_wall_drift_seconds"],
                                                            round(abs(drift), 3))
        # A Windows host that slept moves both clocks, so only the lateness shows it, as in a round.
        require(t - end < a.interval, f"The end came {t - end:.0f} s late")
        require(abs(drift) < a.interval,
                f"At the end: the wall clock is {drift:.0f} s off the schedule (the host slept or its clock stepped)")
        self.check()

        # The last sample comes after the last check, unless the wait just took one.
        if self.sample is not None and (self.last_sample_at is None or self.now() - self.last_sample_at >= 1):
            self.take_sample(self.now() - start)

        self.report.summary["elapsed_seconds"] = round(t - start, 3)
        self.report.summary["wall_elapsed_seconds"] = round(self.wall() - wall_start, 3)


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--controller", required=True, help="path to egresslab-controller-lab")
    parser.add_argument("--target", nargs=2, action="append", required=True, metavar=("PROFILE_ID", "ENDPOINT_ID"),
                        help="one profile and its endpoint, A first then B")
    parser.add_argument("--single-double-hop", action="store_true", help="Soak one direct Double-hop profile")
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
    process = parser.add_mutually_exclusive_group()
    process.add_argument("--endpoint-pid", type=int, action="append", dest="endpoint_pids",
                         help="with --root-script: a serving endpoint's process ID on this host, A first then B")
    process.add_argument("--controller-pid", type=int,
                         help="with --root-script: sample one shared Desktop controller process on this host")
    parser.add_argument("--sample-every", type=int, default=60, help="seconds between resource samples")
    parser.add_argument("--source", action="append", dest="sources", help="address echo URL (repeatable)")
    parser.add_argument("--out", default=None, help="output directory; default in the temporary directory")
    parser.add_argument("--stop-file", default=None, help="a file whose creation ends the run; default OUT/STOP")
    args = parser.parse_args()

    expected_targets = 1 if args.single_double_hop else 2
    if len(args.target) != expected_targets:
        parser.error("Exactly one --target with --single-double-hop" if args.single_double_hop else "Exactly two --target")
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
    if args.endpoint_pids is not None and (len(args.endpoint_pids) != expected_targets or not args.root_script or
                                           len(set(args.endpoint_pids)) != expected_targets or min(args.endpoint_pids) < 1):
        parser.error("--endpoint-pid needs --root-script and one distinct process ID per target")
    if args.controller_pid is not None and (not args.root_script or args.controller_pid < 1):
        parser.error("--controller-pid needs --root-script and a positive process ID")

    # The epsilon keeps 4.1 h of 120 s at 123 rounds, which float division puts just under.
    planned_rounds = math.floor(args.hours * 3600 / args.interval + 1e-9)
    if planned_rounds < 1:
        parser.error("Shorter than one interval")

    profiles = [t[0] for t in args.target]
    endpoints = [t[1] for t in args.target]
    if len(set(profiles)) != expected_targets or len(set(endpoints)) != expected_targets:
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
        unmatched = [label for label in report.labels if report.counts[label]["match"] == 0]
        passed = not unmatched
        require(passed, f"No match for {', '.join(unmatched)}")
        passed = s["elapsed_seconds"] is not None and s["elapsed_seconds"] >= s["duration_seconds"] - 0.001
        require(passed, "The run ended before its duration")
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

    for label in report.labels:
        print(f"  {label}: " + ", ".join(f"{k} {v}" for k, v in report.counts[label].items()))
    print(f"  failed requests: {report.summary['failed']} (at most {args.max_failed})")
    print("  reservations, generations, helper epoch and credentials unchanged: yes")
    print(f"PASS: {planned_rounds} rounds, {report.summary['requests']} requests over "
          f"{report.summary['elapsed_seconds'] / 3600:.2f} h")


def run_soak(args, report, planned_rounds, profiles, endpoints, curl):
    require(not Path(args.stop_file).exists(), "The stop file already exists")
    options = controller_options(args)
    sources = tuple(args.sources) if args.sources else SOURCES

    for label, profile, endpoint in zip(report.labels, profiles, endpoints):
        print(f"  {label}: {profile} through {endpoint}")

    print("Holds before:")
    before = read_holds(args.controller)
    holds = [read_hold(before, profile) for profile in profiles]
    expected = check_ownership(holds)
    if args.single_double_hop:
        verify_snapshot(args.controller, options, before, holds, double_hop=True)
    else:
        Runtime.verify_owner(args.controller, options, *holds)
    print(f"  the runtime's helper and labs own all {len(report.labels)} hold(s)")

    credentials = [controller(args.controller, "endpoint-credentials", e) for e in endpoints]
    require(len({c["listen"] for c in credentials}) == len(report.labels), "Endpoints share a listener")
    ports = [check_credentials(c) for c in credentials]
    jobs = list(zip(report.labels, credentials, ports, expected))

    sample = None
    if args.root_script:
        root = Runtime(SimpleNamespace(wsl_distro=args.wsl_distro, lima_instance=args.lima_instance,
                                       root_command="sudo -n"))

        def sample():
            s = parse_sample(root.run("bash", args.root_script, "soak-sample"))
            if args.endpoint_pids:
                s.update(endpoint_sample(args.endpoint_pids))
            if args.controller_pid:
                shared = read_endpoint(args.controller_pid, executable=DESKTOP_CONTROLLER)
                s.update({f"controller_{key}": value for key, value in shared.items()})
            return s

    def check():
        verify_snapshot(args.controller, options, before, holds, double_hop=args.single_double_hop)
        require([controller(args.controller, "endpoint-credentials", e) for e in endpoints] == credentials,
                "Endpoint credentials changed")

    print(f"Soak: {planned_rounds} rounds every {args.interval} s across {len(jobs)} endpoint(s), output in {report.out}")

    with concurrent.futures.ThreadPoolExecutor(max_workers=len(jobs)) as pool:
        def run_round(n):
            barrier = threading.Barrier(len(jobs))
            futures = [pool.submit(probe, curl, job, n, sources, args.timeout, barrier) for job in jobs]

            try:
                return [future.result() for future in futures]
            except threading.BrokenBarrierError:
                raise SmokeFailure(f"Round {n} could not start all requests together")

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
