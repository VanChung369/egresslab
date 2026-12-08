#!/usr/bin/env python3
"""Summarize one runtime and load cohort's isolated kernel test results."""

import argparse
from collections import Counter, defaultdict
import json
import math
from pathlib import Path
import re


REQUIRED_TESTS = frozenset({
    "TestManagedRouteRealKernel",
    "TestManagedRouteRealKernel/capture_socket_evidence",
    "TestManagedRouteRealKernel/entry_probe_window_lifecycle",
    "TestManagedRouteRealKernel/mixed_traffic_windows_and_cleanup",
    "TestManagedRouteRealKernel/persist_socket_observation",
    "TestManagedRouteRealKernel/restricted_entry_worker",
    "TestManagedRouteRealKernel/route_exit_monitor_overlay",
    "TestManagedRouteRealKernel/route_recovery_with_a_fresh_lab",
    "TestManagedRouteRealKernel/socket_retirement_before_namespace_retirement",
    "TestManagedTunnelRegistryRealKernel",
    "TestNetNSRollbackAfterAttachRealKernel",
    "TestNetNSRetirementRealKernel",
    "TestUDPCookiePortReuseRealKernel",
})
TERMINAL_ACTIONS = {"pass", "fail", "skip"}
ARTIFACT = re.compile(r"(run-[0-9]+)\.(?:exit|jsonl|netns-(?:before|after)(?:\.partial)?|stderr)")
PACKAGE = "egresslab-kernel"
RACE_WARNING = "WARNING: DATA RACE"


def elapsed_seconds(value):
    if type(value) in (float, int):
        try:
            if value >= 0 and math.isfinite(value):
                return value
        except OverflowError:
            pass
    return None


def read_artifact(prefix, suffix, errors):
    path = prefix.with_suffix(suffix)
    try:
        return path.read_text(encoding="utf-8")
    except (OSError, UnicodeError) as exc:
        errors.append(f"{path.name}: {exc}")
        return ""


def collect_events(path, tests, errors):
    package_status = None
    started = set()
    race_reported = False
    try:
        with path.open(encoding="utf-8") as stream:
            for number, line in enumerate(stream, 1):
                try:
                    event = json.loads(line)
                except (ValueError, RecursionError) as exc:
                    errors.append(f"{path.name}:{number}: {exc}")
                    continue
                if not isinstance(event, dict) or not isinstance(event.get("Action"), str):
                    errors.append(f"{path.name}:{number}: invalid test event")
                    continue
                action = event["Action"]
                name = event.get("Test")
                output = event.get("Output", "")
                if ((name is not None and not isinstance(name, str))
                        or not isinstance(output, str)):
                    errors.append(f"{path.name}:{number}: invalid test event fields")
                    continue
                race_reported |= RACE_WARNING in output
                if action == "build-fail":
                    errors.append(f"{path.name}:{number}: build failed")
                    continue
                if event.get("Package") != PACKAGE:
                    errors.append(f"{path.name}:{number}: expected package {PACKAGE}")
                    continue
                if package_status is not None and (name or action not in TERMINAL_ACTIONS):
                    errors.append(f"{path.name}:{number}: event after package terminal event")
                if action == "run" and name:
                    started.add(name)
                if action not in TERMINAL_ACTIONS:
                    continue
                if not name:
                    if package_status is not None:
                        errors.append("duplicate package terminal event")
                    else:
                        package_status = action
                elif name in tests:
                    errors.append(f"duplicate terminal event: {name}")
                else:
                    tests[name] = {
                        "status": action,
                        "elapsed": elapsed_seconds(event.get("Elapsed")),
                    }
                    if action != "pass":
                        errors.append(f"{name}: {action}")
    except (OSError, UnicodeError) as exc:
        errors.append(f"{path.name}: {exc}")

    if package_status != "pass":
        errors.append(f"package status: {package_status}")
    for name in sorted(REQUIRED_TESTS - tests.keys()):
        errors.append(f"missing required test: {name}")
    for name in sorted(started - tests.keys()):
        errors.append(f"missing terminal event: {name}")
    return package_status, race_reported


def analyze_run(prefix):
    errors = []
    tests = {}
    exit_code = None
    exit_text = read_artifact(prefix, ".exit", errors).strip()
    if re.fullmatch(r"0|[1-9][0-9]{0,2}", exit_text):
        exit_code = int(exit_text)
        if exit_code != 0:
            errors.append(f"test exit code: {exit_code}")
    else:
        errors.append("invalid exit code")

    inventory = {}
    for point in ("before", "after"):
        if prefix.with_suffix(f".netns-{point}.partial").exists():
            errors.append(f"namespace inventory {point} collection did not complete")
        rows = read_artifact(prefix, f".netns-{point}", errors).splitlines()
        inventory[point] = [row.strip() for row in rows if row.strip()]
        if inventory[point]:
            errors.append(f"namespace inventory {point} is not empty")

    package_status, race_reported = collect_events(prefix.with_suffix(".jsonl"), tests, errors)
    stderr = read_artifact(prefix, ".stderr", errors)
    race_reported |= RACE_WARNING in stderr
    if race_reported:
        errors.append("race detector reported a race")
    if stderr.strip() and RACE_WARNING not in stderr:
        errors.append("test2json wrote to stderr")

    return {
        "run": prefix.name,
        "passed": not errors,
        "exit_code": exit_code,
        "package_status": package_status,
        "namespace_inventory": inventory,
        "tests": tests,
        "errors": errors,
    }


def summarize(reports):
    timings = defaultdict(list)
    statuses = Counter({"pass": 0, "fail": 0})
    for report in reports:
        statuses["pass" if report["passed"] else "fail"] += 1
        for name, result in report["tests"].items():
            if result["status"] == "pass" and result["elapsed"] is not None:
                timings[name].append(result["elapsed"])

    percentiles = {}
    for name, samples in timings.items():
        samples.sort()
        percentiles[name] = {
            "samples": len(samples),
            **{f"p{pct}": samples[math.ceil(pct * len(samples) / 100) - 1]
               for pct in (50, 95, 99)},
            "max": samples[-1],
        }
    return dict(statuses), percentiles


def analyze(directory, run_count):
    errors = []
    observed = set()
    try:
        for artifact in directory.iterdir():
            match = ARTIFACT.fullmatch(artifact.name)
            if match:
                observed.add(match[1])
    except OSError as exc:
        errors.append(str(exc))
    expected = {f"run-{i:03d}" for i in range(1, run_count + 1)}
    missing = sorted(expected - observed)
    unexpected = sorted(observed - expected)
    reports = [analyze_run(directory / name) for name in sorted(observed)]
    statuses, timings = summarize(reports)
    return {
        "passed": not (errors or missing or unexpected or statuses["fail"]),
        "runs_expected": run_count,
        "runs_observed": len(reports),
        "missing_runs": missing,
        "unexpected_runs": unexpected,
        "statuses": statuses,
        "timing_sample_rule": "passing test events with a finite elapsed time, including from failed runs",
        "timings_seconds": timings,
        "runs": reports,
        "errors": errors,
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path, help="artifacts for a single runtime/load cohort")
    parser.add_argument("--runs", default=10, type=int, help="required number of attempts (default 10)")
    args = parser.parse_args(argv)
    if args.runs < 1:
        parser.error("--runs must be positive")
    report = analyze(args.results, args.runs)
    print(json.dumps(report, indent=2, sort_keys=True, allow_nan=False))
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
