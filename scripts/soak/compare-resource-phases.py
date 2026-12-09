#!/usr/bin/env python3
"""Compare the idle, active and drain phases of one resource benchmark session.

usage: python3 -I compare-resource-phases.py IDLE_DIR ACTIVE_DIR DRAIN_DIR

Each phase must come from the same helper, boot and endpoint processes. A phase's tail is its last
six samples. No proxy worker may remain in the drain's tail. Descriptors or threads above the idle
tail, and memory, are reported for investigation rather than failed: Go may keep a heap it has
grown for reuse, so memory is judged by its trend across runs, not by one return to the start.
"""

import csv
import json
import statistics
import sys
from pathlib import Path

PHASES = ("idle", "active", "drain")
TAIL = 6
STATS = ("rss_bytes", "fds", "threads")
WORKERS = ("proxy", "probe")


def load_phase(directory):
    directory = Path(directory)

    summary = json.loads((directory / "summary.json").read_text())

    with (directory / "processes.csv").open() as f:
        processes = list(csv.DictReader(f))

    with (directory / "resources.csv").open() as f:
        resources = list(csv.DictReader(f))

    if len(resources) < TAIL:
        raise ValueError("Not enough samples")

    return summary, processes, resources


def tail_metrics(processes, resources, component):
    samples = {row["sample"] for row in resources[-TAIL:]}

    rows = [
        row
        for row in processes
        if row["sample"] in samples and row["component"] == component
    ]

    if not rows:
        return None

    return {
        field: statistics.median(int(row[field]) for row in rows) for field in STATS
    }


def peak_metrics(processes, component):
    rows = [row for row in processes if row["component"] == component]

    if not rows:
        return None

    return {field: max(int(row[field]) for row in rows) for field in STATS}


def check_session(summaries):
    if [summary["phase"] for summary in summaries] != list(PHASES):
        raise ValueError("Expected the idle, active and drain phases in that order")

    identities = [summary.get("session_identity") for summary in summaries]

    if identities[0] is None or any(
        identity != identities[0] for identity in identities
    ):
        raise ValueError("The helper or an endpoint changed between phases")


def compare(phases):
    summaries = [summary for summary, _, _ in phases]
    check_session(summaries)

    (_, idle_p, idle_r), (_, active_p, active_r), (_, drain_p, drain_r) = phases
    components = sorted({row["component"] for row in idle_p} - set(WORKERS))
    report = {"components": {}, "investigate": [], "failures": []}

    for component in components:
        idle = tail_metrics(idle_p, idle_r, component)
        drain = tail_metrics(drain_p, drain_r, component)

        report["components"][component] = {
            "idle_tail": idle,
            "active_peak": peak_metrics(active_p, component),
            "active_tail": tail_metrics(active_p, active_r, component),
            "drain_tail": drain,
        }

        if idle is None or drain is None:
            report["failures"].append(f"{component} has no tail in every phase")
            continue

        for field in ("fds", "threads"):
            if drain[field] > idle[field]:
                report["investigate"].append(
                    f"{component} {field}: idle {idle[field]:g}, drain {drain[field]:g}"
                )

    workers = max(int(row["proxy_workers"]) for row in drain_r[-TAIL:])
    report["drain_proxy_workers"] = workers

    if workers:
        report["failures"].append(
            f"{workers} proxy worker(s) left at the end of the drain"
        )

    report["peak_proxy_workers"] = max(int(row["proxy_workers"]) for row in active_r)

    return report


def mib(value):
    return f"{value / 1048576:.1f}"


def main(directories):
    if len(directories) != 3:
        print(__doc__.strip().splitlines()[2], file=sys.stderr)
        return 2

    try:
        report = compare([load_phase(directory) for directory in directories])
    except (OSError, ValueError, KeyError) as e:
        print(f"FAIL: {e}", file=sys.stderr)
        return 1

    print(f"{'component':14} {'phase':12} {'rss MiB':>8} {'fds':>6} {'threads':>8}")

    for component, entry in report["components"].items():
        for phase in ("idle_tail", "active_peak", "active_tail", "drain_tail"):
            m = entry[phase]

            if m is not None:
                print(
                    f"{component:14} {phase:12} {mib(m['rss_bytes']):>8} {m['fds']:>6g} {m['threads']:>8g}"
                )

    print(
        f"proxy workers: peak {report['peak_proxy_workers']} while active, {report['drain_proxy_workers']} at the "
        f"end of the drain"
    )

    for item in report["investigate"]:
        print(f"INVESTIGATE: {item}")

    for item in report["failures"]:
        print(f"FAIL: {item}", file=sys.stderr)

    if report["failures"]:
        return 1

    print("PASS: one session, drained")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
