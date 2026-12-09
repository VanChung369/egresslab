#!/usr/bin/env python3
"""Summarize the helper's "proxy dial trace:" lines (egresslab-helper -trace-proxy-dial).

usage: dial-trace-summary.py [--lines FROM:TO] [--destination-port PORT] [--json OUT] HELPER_LOG

Prints, by result, each stage's percentiles (internal/dialtrace) and a histogram of connect times.
--lines takes a 1-based, inclusive range of log lines, such as one load phase's (wsl-root.sh loglines).
A gap in the seq numbers is a line the helper's detached log dropped, counted before the port filter.
--destination-port keeps one port's requests, such as the origin's, without a client's DNS or egress
checks. inflight counts dial workers running over every port, not SYNs outstanding. No address is read
or written.

The worker connects with a 3 s limit inside the helper's 4 s dial. Linux 6.5 and later (WSL2's 6.6)
sends a lost SYN again 1 s, 2 s and 3 s after the first; older kernels after 1 s and 3 s. A connect of
about 1 s or 2 s plus the round trip points to one or two lost SYNs (or SYN-ACKs), and a timeout at 3 s
to the worker's own limit.
"""

import argparse
import json
import re
import statistics
import sys
from collections import Counter, defaultdict

STAGES = (
    "admit",
    "window_wait",
    "authorize",
    "verify",
    "spawn",
    "exec",
    "init",
    "connect",
    "handoff",
    "exit",
    "dial",
    "ack",
    "total",
)
BUCKETS = (
    (100, "<100 ms"),
    (900, "100-900 ms"),
    (1900, "900-1900 ms (one SYN again)"),
    (2900, "1900-2900 ms (two SYNs again)"),
    (float("inf"), ">=2900 ms (the worker's 3 s limit)"),
)
INFLIGHT = ((8, "1-8"), (16, "9-16"), (32, "17-32"), (float("inf"), ">32"))
LINE = re.compile(r"proxy dial trace: (.*)$")


def parse_line(text):
    match = LINE.search(text)

    if match is None:
        return None

    fields = {}

    for field in match.group(1).split():
        key, sep, value = field.partition("=")
        if not sep:
            raise ValueError(f"malformed trace field {field!r}")
        fields[key] = value

    if "seq" not in fields or "result" not in fields:
        raise ValueError("trace line without seq or result")

    return fields


def number(value):
    try:
        return float(value)
    except (TypeError, ValueError):
        return None


def percentile(values, q):
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, max(0, round(q * (len(ordered) - 1))))]


def stats(values):
    if not values:
        return None

    return {
        "n": len(values),
        "p50": round(statistics.median(values), 1),
        "p90": round(percentile(values, 0.9), 1),
        "p95": round(percentile(values, 0.95), 1),
        "p99": round(percentile(values, 0.99), 1),
        "max": round(max(values), 1),
    }


def bucket(ms):
    return next(label for limit, label in BUCKETS if ms < limit)


def summarize(lines, destination_port=None):
    every = [t for t in (parse_line(line) for line in lines) if t is not None]
    seqs = sorted(int(t["seq"]) for t in every)
    missing = (seqs[-1] - seqs[0] + 1 - len(set(seqs))) if seqs else 0

    traces = every
    if destination_port is not None:
        if any("dest_port" not in t for t in every):
            raise ValueError("Trace does not contain destination ports")
        traces = [t for t in every if t["dest_port"] == str(destination_port)]

    by_result = defaultdict(list)
    for t in traces:
        by_result[t["result"]].append(t)

    def stage_stats(group):
        return {
            stage: s
            for stage in STAGES
            if (
                s := stats(
                    [v for t in group if (v := number(t.get(stage))) is not None]
                )
            )
        }

    connect_hist = defaultdict(Counter)
    for t in traces:
        ms = number(t.get("connect"))
        if ms is not None:
            connect_hist[t.get("connect_result", "-")][bucket(ms)] += 1

    inflight = defaultdict(list)
    by_profile = defaultdict(list)
    for t in traces:
        ms, n = number(t.get("connect")), number(t.get("inflight"))
        if ms is not None and n:
            inflight[next(label for limit, label in INFLIGHT if n <= limit)].append(ms)
        if ms is not None:
            by_profile[t.get("profile", "-")].append(ms)

    return {
        "all_lines": len(every),
        "destination_port": destination_port,
        "lines": len(traces),
        "seq_first": seqs[0] if seqs else None,
        "seq_last": seqs[-1] if seqs else None,
        "seq_missing": missing,
        "results": dict(Counter(t["result"] for t in traces)),
        "reached": dict(Counter(t.get("reached", "-") for t in traces)),
        "connect_result": dict(Counter(t.get("connect_result", "-") for t in traces)),
        "worker_lines": dict(Counter(t.get("worker_lines", "-") for t in traces)),
        "profiles": {
            p: dict(Counter(t["result"] for t in traces if t.get("profile") == p))
            for p in sorted({t.get("profile", "-") for t in traces})
        },
        "stages_by_result": {
            result: stage_stats(group) for result, group in sorted(by_result.items())
        },
        "connect_ms_by_connect_result": {
            r: dict(c) for r, c in sorted(connect_hist.items())
        },
        "connect_ms_by_inflight": {
            label: stats(inflight[label]) for _, label in INFLIGHT if label in inflight
        },
        "connect_ms_by_profile": {
            p: {**stats(v), "buckets": dict(Counter(bucket(ms) for ms in v))}
            for p, v in sorted(by_profile.items())
        },
    }


def read_lines(path, span):
    with open(path, encoding="utf-8", errors="replace") as f:
        lines = f.read().splitlines()

    if span is None:
        return lines

    first, last = span
    return lines[first - 1 : last]


def line_span(value):
    first, sep, last = value.partition(":")

    try:
        span = (int(first), int(last))
    except ValueError:
        raise argparse.ArgumentTypeError("expected FROM:TO line numbers") from None

    if not sep or span[0] < 1 or span[1] < span[0]:
        raise argparse.ArgumentTypeError("expected FROM:TO with 1 <= FROM <= TO")

    return span


def print_summary(s):
    scope = (
        f" for destination port {s['destination_port']}, of {s['all_lines']} in all"
        if s["destination_port"]
        else ""
    )
    print(
        f"{s['lines']} trace lines{scope}, seq {s['seq_first']}..{s['seq_last']}, {s['seq_missing']} missing"
    )

    for key in ("results", "reached", "connect_result", "worker_lines"):
        print(
            f"  {key}: "
            + ", ".join(
                f"{k} {v}" for k, v in sorted(s[key].items(), key=lambda kv: -kv[1])
            )
        )

    for result, stages in s["stages_by_result"].items():
        print(f"\n{result}: stage ms    n      p50      p90      p95      p99      max")
        for stage, v in stages.items():
            print(
                f"  {stage:<12} {v['n']:>6} {v['p50']:>8} {v['p90']:>8} {v['p95']:>8} {v['p99']:>8} {v['max']:>8}"
            )

    print("\nconnect ms by the worker's connect result:")
    for result, hist in s["connect_ms_by_connect_result"].items():
        print(
            f"  {result}: "
            + ", ".join(
                f"{label} {hist[label]}" for _, label in BUCKETS if label in hist
            )
        )

    if s["connect_ms_by_inflight"]:
        print(
            "\nconnect ms by traced dials in progress at the start (every port, workers, not SYNs):"
        )
        for k, v in s["connect_ms_by_inflight"].items():
            print(
                f"  {k:<6} n {v['n']}, p50 {v['p50']}, p90 {v['p90']}, max {v['max']}"
            )

    if s["connect_ms_by_profile"]:
        print("\nconnect ms by profile:")
        for profile, v in s["connect_ms_by_profile"].items():
            print(
                f"  {profile} n {v['n']}, p50 {v['p50']}, p90 {v['p90']}, max {v['max']}: "
                + ", ".join(
                    f"{label} {v['buckets'][label]}"
                    for _, label in BUCKETS
                    if label in v["buckets"]
                )
            )


def main(argv):
    parser = argparse.ArgumentParser(
        prog="dial-trace-summary.py", description="Summarize proxy dial trace lines."
    )
    parser.add_argument(
        "--lines", type=line_span, help="FROM:TO, 1-based and inclusive"
    )
    parser.add_argument(
        "--destination-port", help="only the requests for this port, 1-65535"
    )
    parser.add_argument("--json", help="also write the summary here")
    parser.add_argument("log")

    try:
        args = parser.parse_args(argv[1:])
        port = args.destination_port
        if port is not None and not (
            re.fullmatch(r"[0-9]{1,5}", port) and 1 <= int(port) <= 65535
        ):
            parser.error("Invalid destination port")
    except SystemExit as e:
        return e.code

    try:
        summary = summarize(
            read_lines(args.log, args.lines), None if port is None else int(port)
        )
    except (OSError, ValueError) as e:
        print(f"FAIL: {e}", file=sys.stderr)
        return 1

    if not summary["all_lines"]:
        print(
            "FAIL: no proxy dial trace lines (was the helper started with -trace-proxy-dial?)",
            file=sys.stderr,
        )
        return 1

    if not summary["lines"]:
        print(
            f"FAIL: no proxy dial trace line for destination port {port}",
            file=sys.stderr,
        )
        return 1

    print_summary(summary)

    if args.json:
        with open(args.json, "w", encoding="utf-8") as f:
            json.dump(summary, f, indent=2)
            f.write("\n")

    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
