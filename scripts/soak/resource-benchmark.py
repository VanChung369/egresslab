#!/usr/bin/env python3
"""Sample EgressLab's resource use through one benchmark phase on macOS with Lima.

The controller's serve-endpoint processes are read on this Mac with ps and lsof. The runtime's
helper, workers, lab namespaces and underlay tables are read by resource-snapshot-linux.py, run as
root in the Lima instance. CPU is the change in CPU time between two samples over the time between
them, so 100% is one core fully used. It starts, stops and changes nothing, and writes no address.
"""

import argparse
import csv
import json
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

COLLECTOR = Path(__file__).with_name("resource-snapshot-linux.py")
CONTROLLER = "egresslab-controller-lab"
WORKERS = ("proxy", "probe")
PROCESS_FIELDS = ("phase", "sample", "elapsed", "side", "component", "pid", "cpu_percent", "rss_bytes", "fds",
                  "threads")
RESOURCE_FIELDS = ("phase", "sample", "elapsed", "helpers", "proxy_workers", "probe_workers", "namespaces",
                   "underlay_tables")
STATS = ("rss_bytes", "fds", "threads")


class BenchmarkFailure(Exception):
    pass


def command(*args):
    return subprocess.check_output(
        args,
        text=True,
        timeout=15,
    )


def parse_cpu_time(value):
    days = 0

    if "-" in value:
        day, value = value.split("-", 1)
        days = int(day)

    seconds = sum(
        float(part) * 60 ** i
        for i, part in enumerate(reversed(value.split(":")))
    )

    return days * 86400 + seconds


def read_host_process(pid, label):
    try:
        raw = command("ps", "-o", "rss=,time=,lstart=,comm=", "-p", str(pid))
        threads = command("ps", "-M", "-o", "stat=", "-p", str(pid))
        descriptors = command("lsof", "-nP", "-a", "-p", str(pid), "-F", "f")
    except subprocess.CalledProcessError:
        raise BenchmarkFailure(f"{label} (PID {pid}) is gone")

    rss, cpu, *started, executable = raw.strip().split(None, 7)

    if Path(executable).name != CONTROLLER:
        raise BenchmarkFailure(f"{label} (PID {pid}) is not {CONTROLLER}")

    return {
        "component": label,
        "pid": pid,
        "identity": " ".join(started),
        "cpu_seconds": parse_cpu_time(cpu),
        "rss_bytes": int(rss) * 1024,
        "threads": len([line for line in threads.splitlines() if line.strip()]) - 1,
        "fds": sum(1 for line in descriptors.splitlines() if line.startswith("f") and line[1:].isdigit()),
    }


def read_runtime(instance, collector):
    try:
        result = subprocess.run(["limactl", "shell", "--workdir", "/", instance, "sudo", "-n", "python3", "-I", "-"],
                                input=collector, capture_output=True, text=True, timeout=30)
    except subprocess.TimeoutExpired:
        raise BenchmarkFailure("The runtime snapshot timed out")

    if result.returncode != 0:
        raise BenchmarkFailure(f"The runtime snapshot failed: {result.stderr.strip()[:200]}")

    try:
        return json.loads(result.stdout)
    except json.JSONDecodeError:
        raise BenchmarkFailure("The runtime snapshot is not JSON")


class CpuTracker:
    """CPU use of each process since the sample before, by PID and start time."""

    def __init__(self):
        self.last = {}

    def percent(self, side, process, clock):
        key = (side, process["component"], process["pid"], process["identity"])
        previous = self.last.get(key)
        self.last[key] = (process["cpu_seconds"], clock)

        if previous is None or clock <= previous[1]:
            return None

        return round((process["cpu_seconds"] - previous[0]) / (clock - previous[1]) * 100, 2)


def resource_counts(runtime):
    processes = runtime["processes"]

    def count(component):
        return sum(1 for p in processes if p["component"] == component)

    return {
        "helpers": count("helper"),
        "proxy_workers": count("proxy"),
        "probe_workers": count("probe"),
        "namespaces": runtime["namespaces"],
        "underlay_tables": runtime["underlay_tables"],
    }


def worker_runs(sightings):
    """For each worker kind: the samples it was seen in, the processes, and one process's longest run."""
    result = {}

    for kind in WORKERS:
        mine = {key: samples for key, samples in sightings.items() if key[0] == kind}
        longest = 0

        for samples in mine.values():
            run = 0
            previous = None

            for n in sorted(samples):
                run = run + 1 if previous is not None and n == previous + 1 else 1
                longest = max(longest, run)
                previous = n

        result[kind] = {
            "samples_seen": len({n for samples in mine.values() for n in samples}),
            "processes": len(mine),
            "longest_run_samples": longest,
        }

    return result


def summarize(process_rows, resource_rows):
    components = {}

    for row in process_rows:
        if row["component"] in WORKERS:
            continue

        components.setdefault(row["component"], []).append(row)

    summary = {}

    for component, rows in sorted(components.items()):
        entry = {"processes": len({row["pid"] for row in rows})}

        for field in STATS:
            values = [row[field] for row in rows]
            entry[field] = {"first": values[0], "last": values[-1], "min": min(values), "max": max(values)}

        cpu = [row["cpu_percent"] for row in rows if row["cpu_percent"] is not None]
        entry["cpu_percent"] = {"mean": round(sum(cpu) / len(cpu), 2), "max": max(cpu)} if cpu else None
        summary[component] = entry

    counts = {field: {"min": min(row[field] for row in resource_rows), "max": max(row[field] for row in resource_rows)}
              for field in RESOURCE_FIELDS[3:]}

    return summary, counts


def mib(value):
    return f"{value / 1048576:.1f} MiB"


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--lima-instance", default="egresslab"
    )
    parser.add_argument(
        "--endpoint-pid", type=int,
        action="append", required=True,
    )
    parser.add_argument(
        "--phase",
        choices=("idle", "active", "drain"),
        required=True,
    )
    parser.add_argument(
        "--duration", type=int, default=300
    )
    parser.add_argument(
        "--interval", type=int, default=10
    )
    parser.add_argument("--out", required=True)
    parser.add_argument(
        "--stop-file",
        type=Path,
        help="Finish sampling when this file appears",
    )
    args = parser.parse_args()

    if args.stop_file and args.stop_file.exists():
        parser.error("Stop file already exists")

    if not 1 <= len(args.endpoint_pid) <= 2:
        parser.error("Expected one or two endpoint PIDs")

    if len(set(args.endpoint_pid)) != len(args.endpoint_pid):
        parser.error("Duplicate endpoint PID")

    if not 5 <= args.interval <= 60:
        parser.error("Interval must be 5-60 seconds")

    if not 30 <= args.duration <= 3600:
        parser.error("Duration must be 30-3600 seconds")

    out = Path(args.out)

    try:
        out.mkdir(mode=0o700)
    except FileExistsError:
        parser.error("The output directory already exists")
    except FileNotFoundError:
        parser.error("The output directory's parent does not exist")

    collector = COLLECTOR.read_text()
    labels = {pid: f"controller-{chr(ord('a') + i)}" for i, pid in enumerate(args.endpoint_pid)}
    identities = {}
    helper_identity = None
    tracker = CpuTracker()
    sightings = {}
    process_rows = []
    resource_rows = []
    samples = args.duration // args.interval + 1
    started_at = datetime.now(timezone.utc)
    start = time.monotonic()

    print(f"Phase {args.phase}: {samples} samples, every {args.interval} s, into {out}")

    with open(out / "processes.csv", "w", newline="") as pf, open(out / "resources.csv", "w", newline="") as rf:
        processes_csv = csv.DictWriter(pf, fieldnames=PROCESS_FIELDS)
        resources_csv = csv.DictWriter(rf, fieldnames=RESOURCE_FIELDS)
        processes_csv.writeheader()
        resources_csv.writeheader()

        for n in range(samples):
            delay = start + n * args.interval - time.monotonic()

            if delay > 0:
                time.sleep(delay)

            elapsed = round(time.monotonic() - start, 1)
            batch = []

            for pid, label in labels.items():
                clock = time.monotonic()
                host = read_host_process(pid, label)

                if identities.setdefault(pid, host["identity"]) != host["identity"]:
                    raise BenchmarkFailure(f"{label} (PID {pid}) was replaced by another process")

                batch.append(("host", host, tracker.percent("host", host, clock)))

            runtime = read_runtime(args.lima_instance, collector)

            helpers = [
                process
                for process in runtime["processes"]
                if process["component"] == "helper"
            ]

            if len(helpers) != 1:
                raise BenchmarkFailure("Expected exactly one helper")

            helper = helpers[0]
            current_identity = (
                runtime["boot_id"],
                helper["pid"],
                helper["identity"],
            )

            if helper_identity is None:
                helper_identity = current_identity
            elif helper_identity != current_identity:
                raise BenchmarkFailure(
                    "Helper restarted during benchmark"
                )

            if (
                runtime["namespaces"] != len(labels)
                or runtime["underlay_tables"] != len(labels)
            ):
                raise BenchmarkFailure(
                    "Runtime topology changed"
                )

            for process in runtime["processes"]:
                batch.append(("runtime", process, tracker.percent("runtime", process, runtime["clock"])))

                if process["component"] in WORKERS:
                    sightings.setdefault((process["component"], process["pid"], process["identity"]), []).append(n)

            for side, process, cpu in batch:
                row = {"phase": args.phase, "sample": n, "elapsed": elapsed, "side": side, "cpu_percent": cpu,
                       **{k: process[k] for k in ("component", "pid", "rss_bytes", "fds", "threads")}}
                process_rows.append(row)
                processes_csv.writerow(row)

            counts = resource_counts(runtime)
            resource_row = {"phase": args.phase, "sample": n, "elapsed": elapsed, **counts}
            resource_rows.append(resource_row)
            resources_csv.writerow(resource_row)
            pf.flush()
            rf.flush()

            print(f"  sample {n + 1:3d}/{samples} at {elapsed:6.1f} s: " +
                  ", ".join(f"{k} {v}" for k, v in counts.items()) +
                  f"; helper {mib(helper['rss_bytes'])}, {helper['fds']} fds", flush=True)

            if args.stop_file and args.stop_file.exists():
                break

    samples = len(resource_rows)
    components, ranges = summarize(process_rows, resource_rows)
    workers = worker_runs(sightings)

    summary = {
        "phase": args.phase,
        "started": started_at.isoformat(),
        "duration": args.duration,
        "interval": args.interval,
        "samples": samples,
        "actual_duration": resource_rows[-1]["elapsed"],
        "stopped_by": (
            "stop-file"
            if args.stop_file and args.stop_file.exists()
            else "duration"
        ),
        "endpoints": len(labels),
        "session_identity": {
            "instance": args.lima_instance,
            "helper": list(helper_identity),
            "controllers": identities,
        },
        "components": components,
        "counts": ranges,
        "workers": workers,
    }
    (out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")

    print("Components:")

    for component, entry in components.items():
        cpu = entry["cpu_percent"]
        cpu_text = f"cpu mean {cpu['mean']}%, max {cpu['max']}%" if cpu else "cpu n/a"
        print(f"  {component}: {entry['processes']} process(es); rss {mib(entry['rss_bytes']['first'])} -> "
              f"{mib(entry['rss_bytes']['last'])} (max {mib(entry['rss_bytes']['max'])}); fds "
              f"{entry['fds']['first']} -> {entry['fds']['last']} (max {entry['fds']['max']}); threads "
              f"{entry['threads']['first']} -> {entry['threads']['last']} (max {entry['threads']['max']}); {cpu_text}")

    print("Counts (min-max): " + ", ".join(f"{k} {v['min']}-{v['max']}" for k, v in ranges.items()))

    for kind, entry in workers.items():
        print(f"  {kind} workers: seen in {entry['samples_seen']} of {samples} samples, {entry['processes']} "
              f"process(es), longest run {entry['longest_run_samples']} sample(s)")

    print(f"Results: {out}")


if __name__ == "__main__":
    try:
        main()
    except BenchmarkFailure as e:
        print(f"FAIL: {e}", file=sys.stderr)
        sys.exit(1)
