#!/usr/bin/env python3
"""Check a controlled-origin run against the origin's log: each download came out at its own profile's
address, completed, and was served the way its mode says.

usage: verify-controlled-origin.py [--require isolation,workload,lifecycle] RUN_DIRECTORY ORIGIN_LOG

The run's summary.json (dual-tunnel-load.py --controlled) holds each profile's expected peer tag, an
HMAC of its reserved address, and requests.csv one request ID per row. The origin log is
controlled-origin's stdout: JSON lines with the tag it saw for each ID. Neither an address nor the
token is read or printed here.

Each row is one of:
  verified          accepted once, with its own profile's tag;
  cross-route       accepted with the other profile's tag;
  unknown-egress    accepted with neither profile's tag;
  duplicate         accepted more than once;
  wrong-mode        accepted, with its own tag, under another mode than the run's;
  origin-refused    refused by the origin after its token was checked (capacity, budget): the run is void;
  missing-evidence  reached the origin (an HTTP status or a TLS handshake) or downloaded, but never logged;
  not-reached       failed with no HTTP status and no TLS handshake, a dial failure for one: not an egress fault.

Three verdicts, each PASS or FAIL:
  isolation  no row in a fault class, and each profile has a verified row;
  workload   the rows are the run's whole plan, each client of its profile once a round (A clients
             1..layout[0], B the rest), planned_bytes their total and planned_requests and
             completed_requests their count; the load passed every final check of its own
             (validation_pass, absent from runs before Step 46D.6F); and every row downloaded in full
             with verified egress;
  lifecycle  every verified row has the origin's accept and close (close-start, then close-return), and
             every completed one its mode's whole sequence and timing on the origin's clock: close, the
             close within 1 s of body-sent; delay, the client's end, then the close 2 s after body-sent;
             hold, the client's end, hold-start, 75 s to hold-end, then the close. At least one
             completed row is needed.

The step is complete only when all three pass. The exit code follows --require (all three by default):
a capacity run, where dial failures are expected, can still check isolation and lifecycle. Origin IDs
absent from the run belong to other runs of the same log, and are only counted; so are connections the
origin dropped before their request with one of this run's tags. A cut last line of the log is skipped.
A verified row without close-start yet is reported as open: verify a hold run once its 75 s holds have
ended. The report, with isolation_pass, workload_pass and lifecycle_pass, goes to origin-verification.json
in the run directory.

How the origin saw the client end (client-close-notify, client-fin, ...) is inferred from whether raw
bytes arrived during its last read. TLS may already have read a close_notify along with the request,
and another record may come before a bare FIN, so it is a diagnostic, never proof of how the client
closed.
"""

import argparse
import csv
import json
import re
import statistics
import sys
from collections import Counter, defaultdict
from datetime import datetime, timezone
from pathlib import Path

FAULTS = ("cross-route", "unknown-egress", "duplicate", "wrong-mode", "origin-refused", "missing-evidence")
CLASSES = ("verified", "not-reached", *FAULTS)
VERDICTS = ("isolation", "workload", "lifecycle")
CLIENT_ENDS = ("client-close-notify", "client-fin", "client-eof", "client-extra-data", "client-end-timeout",
               "client-read-error")
TIMESTAMP = re.compile(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z")

# The origin's delayFor, holdFor and endReadFor; LATE_S allows for scheduling after a deadline, EARLY_S
# for a small wall-clock correction before one.
DELAY_S, HOLD_S, END_READ_S = 2.0, 75.0, 10.0
LATE_S, EARLY_S = 1.0, 0.1

SEQUENCES = {
    "close": ("accepted", "body-sent", "close-start", "close-return"),
    "delay": ("accepted", "body-sent", "client-end", "close-start", "close-return"),
    "hold": ("accepted", "body-sent", "client-end", "hold-start", "hold-end", "close-start", "close-return"),
}
TIMINGS = {
    "close": (("body-sent", "close-start", -EARLY_S, LATE_S),),
    "delay": (("body-sent", "close-start", DELAY_S - EARLY_S, DELAY_S + LATE_S),),
    "hold": (("body-sent", "hold-start", -EARLY_S, END_READ_S + LATE_S),
             ("hold-start", "hold-end", HOLD_S - EARLY_S, HOLD_S + LATE_S),
             ("hold-end", "close-start", -EARLY_S, LATE_S)),
}


class VerifyFailure(Exception):
    pass


def parse_at(value):
    """Go's RFC3339Nano in UTC, which may carry 9 fractional digits; fromisoformat takes them only from 3.11."""
    match = TIMESTAMP.fullmatch(value or "")

    if match is None:
        return None

    stamp = datetime.strptime(match.group(1), "%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc)

    return stamp.timestamp() + int((match.group(2) or "0").ljust(9, "0")) / 1e9


def load_events(path):
    """Events by request ID. Only the last line may be unreadable: the origin may still be writing it."""
    lines = Path(path).read_text(encoding="utf-8-sig").splitlines()
    events = defaultdict(list)

    for number, line in enumerate(lines, 1):
        if not line.strip():
            continue

        try:
            event = json.loads(line)
            events[event["request_id"]].append(event)
        except (ValueError, KeyError, TypeError):
            if number == len(lines):
                continue

            raise VerifyFailure(f"Origin log line {number} is not an event")

    return events


def reached(row):
    """An HTTP status or a finished TLS handshake: the connection got to the origin."""
    try:
        handshake = float(row.get("tls_ready_s") or 0) > 0
    except ValueError:
        handshake = False

    return row.get("http_code") not in (None, "", "000") or handshake


def classify(row, mine, expected, mode):
    label = row["profile"]
    accepted = [e for e in mine if e.get("event") == "accepted"]

    if not accepted:
        if any(str(e.get("event", "")).startswith("refused-") for e in mine):
            return "origin-refused"

        return "missing-evidence" if row["result"] == "ok" or reached(row) else "not-reached"

    if len(accepted) > 1:
        return "duplicate"

    tag = accepted[0].get("peer_tag")

    if tag != expected[label]:
        return "cross-route" if tag in expected.values() else "unknown-egress"

    if mode is not None and accepted[0].get("mode") != mode:
        return "wrong-mode"

    return "verified"


def lifecycle_fault(row, mine):
    """None when the origin's events for a verified row follow its mode, otherwise why not. Log order is
    the origin's order within one request; the timing is on its wall clock."""
    names = tuple("client-end" if e.get("event") in CLIENT_ENDS else e.get("event") for e in mine)
    sequence = "sequence " + ",".join(map(str, names))

    if "close-start" not in names:
        return "open: no close logged yet (a hold lasts 75 s; verify once the origin has closed)"

    if row["result"] != "ok":
        # The body may have stopped part way; the accept and the deferred close are always logged.
        closed = names[-2:] == ("close-start", "close-return") and names.count("close-start") == 1
        return None if names[0] == "accepted" and closed else sequence

    mode = mine[0].get("mode")

    if names != SEQUENCES.get(mode):
        return sequence

    at = {name: parse_at(e.get("at")) for name, e in zip(names, mine)}

    if None in at.values():
        return "timestamp"

    for start, end, low, high in TIMINGS[mode]:
        seconds = at[end] - at[start]

        if not low <= seconds <= high:
            return f"timing {start} to {end} {seconds:.3f} s"

    return None


def close_seconds(mine):
    """From body-sent to close-start, on the origin's own clock only."""
    times = {e.get("event"): parse_at(e.get("at")) for e in mine}

    if times.get("body-sent") is None or times.get("close-start") is None:
        return None

    return times["close-start"] - times["body-sent"]


def workload_shape_fault(summary, rows):
    # rounds is the summary's per-round list, one entry for each planned round in order.
    layout, rounds, size = summary.get("layout"), summary.get("rounds"), summary.get("bytes")

    if (not isinstance(layout, list) or len(layout) != 2 or any(type(n) is not int or n < 1 for n in layout)
            or not isinstance(rounds, list) or not rounds
            or [r.get("round") if isinstance(r, dict) else None for r in rounds] != list(range(1, len(rounds) + 1))
            or type(size) is not int or size < 1):
        return "Invalid workload shape"

    rounds = len(rounds)
    clients = {"A": range(1, layout[0] + 1), "B": range(layout[0] + 1, sum(layout) + 1)}
    expected = Counter((str(n), label, str(client)) for n in range(1, rounds + 1)
                       for label, numbers in clients.items() for client in numbers)

    if Counter((row["round"], row["profile"], row["client"]) for row in rows) != expected:
        return "Missing, duplicate or unexpected workload row"

    if summary.get("planned_bytes") != sum(layout) * rounds * size:
        return "Invalid planned byte count"

    if summary.get("planned_requests") != sum(layout) * rounds or summary.get("completed_requests") != len(rows):
        return "Planned or completed request count does not match the rows"

    return None


def verdict(problems, fine):
    return {"pass": not problems, "detail": "; ".join(problems) or fine}


def verify(run_directory, origin_log):
    run = Path(run_directory)
    summary = json.loads((run / "summary.json").read_text(encoding="utf-8"))
    expected = summary.get("expected_peer_tags")

    if not isinstance(expected, dict) or len(expected) != 2 or len(set(expected.values())) != 2:
        raise VerifyFailure("The run has no expected peer tags: was it run with --controlled?")

    with (run / "requests.csv").open(encoding="utf-8", newline="") as f:
        rows = list(csv.DictReader(f))

    ids = [row.get("request_id") or "" for row in rows]

    if not rows or "" in ids or len(set(ids)) != len(ids) or any(row["profile"] not in expected for row in rows):
        raise VerifyFailure("Every row needs a request ID of its own and a known profile")

    events = load_events(origin_log)
    mode = summary.get("controlled_mode")
    counts = dict.fromkeys(CLASSES, 0)
    by_profile = {label: dict.fromkeys(CLASSES, 0) for label in expected}
    closes = defaultdict(list)
    ends = Counter()
    faults = []
    lifecycle_faults = []
    completed = 0
    short = 0

    for row in rows:
        mine = events.get(row["request_id"], [])
        result = classify(row, mine, expected, mode)
        counts[result] += 1
        by_profile[row["profile"]][result] += 1
        where = {"profile": row["profile"], "round": row["round"], "client": row["client"],
                 "request_id": row["request_id"]}

        if result in FAULTS:
            faults.append({**where, "class": result})

        if result != "verified" or row["result"] != "ok":
            short += 1

        if result != "verified":
            continue

        completed += row["result"] == "ok"
        reason = lifecycle_fault(row, mine)

        if reason:
            lifecycle_faults.append({**where, "result": row["result"], "mode": mine[0].get("mode"), "reason": reason})

        seconds = close_seconds(mine)
        if seconds is not None:
            closes[mine[0].get("mode")].append(seconds)

        ends.update(e["event"] for e in mine if e.get("event") in CLIENT_ENDS)

    tags = set(expected.values())
    dropped = sum(1 for e in events.get("", []) if e.get("event") == "refused-pending" and e.get("peer_tag") in tags)
    bad = sum(counts[k] for k in FAULTS)
    unproven = [label for label in expected if not by_profile[label]["verified"]]

    isolation = []
    if bad:
        isolation.append(f"{bad} row(s) without verified egress (" +
                         ", ".join(f"{k} {counts[k]}" for k in FAULTS if counts[k]) + ")")
    if unproven:
        isolation.append(f"no verified row for profile {', '.join(unproven)}")

    lifecycle = []
    if lifecycle_faults:
        lifecycle.append(f"{len(lifecycle_faults)} verified row(s) off their mode's sequence or timing")
    if not completed:
        lifecycle.append("no completed verified row to check")

    workload = [fault for fault in (workload_shape_fault(summary, rows),) if fault]
    if summary.get("validation_pass") is not True:
        workload.append("the load did not pass its own final checks")
    if short:
        workload.append(f"{short} of {len(rows)} row(s) not downloaded in full with verified egress")

    report = {
        "rows": len(rows),
        "classes": counts,
        "profiles": by_profile,
        "isolation_pass": not isolation,
        "workload_pass": not workload,
        "lifecycle_pass": not lifecycle,
        "verdicts": {
            "isolation": verdict(isolation, f"{counts['verified']} row(s) verified, each at its own profile's "
                                            "address"),
            "workload": verdict(workload, f"all {len(rows)} planned row(s) downloaded in full with verified egress"),
            "lifecycle": verdict(lifecycle, f"{completed} completed row(s) with their mode's events and timing"),
        },
        "faults": faults,
        "lifecycle_faults": lifecycle_faults,
        "other_origin_requests": len(set(events) - set(ids) - {""}),
        "pending_refusals_with_run_tags": dropped,
        "origin_close_s": {m: {"n": len(v), "median": round(statistics.median(v), 3), "max": round(max(v), 3)}
                           for m, v in closes.items()},
        "client_end_inferred_at_origin": dict(ends),
    }

    (run / "origin-verification.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")

    return report


def verdict_list(value):
    names = [name.strip() for name in value.split(",") if name.strip()]

    if not names or any(name not in VERDICTS for name in names):
        raise argparse.ArgumentTypeError(f"expected a comma list of {', '.join(VERDICTS)}")

    return list(dict.fromkeys(names))


def main(argv):
    parser = argparse.ArgumentParser(prog="verify-controlled-origin.py",
                                     description="Check a controlled-origin run against the origin's log.")
    parser.add_argument("--require", type=verdict_list, default=list(VERDICTS),
                        help="the verdicts the exit code follows (default: all three)")
    parser.add_argument("run_directory")
    parser.add_argument("origin_log")

    try:
        args = parser.parse_args(argv[1:])
    except SystemExit as e:
        return e.code

    try:
        report = verify(args.run_directory, args.origin_log)
    except (VerifyFailure, OSError, ValueError, KeyError) as e:
        print(f"FAIL: {e}", file=sys.stderr)
        return 1

    classes = report["classes"]
    print(f"{report['rows']} rows: " + ", ".join(f"{k} {v}" for k, v in classes.items() if v) +
          f"; {report['other_origin_requests']} origin request(s) from other runs")

    for mode, entry in report["origin_close_s"].items():
        print(f"  {mode}: closed {entry['median']} s after the body (median, origin clock), at most {entry['max']} s")

    if report["client_end_inferred_at_origin"]:
        print("  client end as the origin inferred it (diagnostic, not proof): " +
              ", ".join(f"{k} {v}" for k, v in report["client_end_inferred_at_origin"].items()))

    if report["lifecycle_faults"]:
        reasons = Counter(fault["reason"].split()[0] for fault in report["lifecycle_faults"])
        print("  lifecycle faults: " + ", ".join(f"{k} {v}" for k, v in reasons.items()) +
              " (origin-verification.json lists them)")

    if report["pending_refusals_with_run_tags"]:
        print(f"  WARNING: the origin dropped {report['pending_refusals_with_run_tags']} connection(s) of this "
              "run's addresses before their request (this log may span other runs)")

    for name in VERDICTS:
        entry = report["verdicts"][name]
        print(f"{name}: {'PASS' if entry['pass'] else 'FAIL'} - {entry['detail']}")

    failed = [name for name in args.require if not report["verdicts"][name]["pass"]]

    if failed:
        print(f"FAIL: {', '.join(failed)}", file=sys.stderr)
        return 1

    others = [name for name in VERDICTS if not report["verdicts"][name]["pass"]]
    print(f"PASS: {', '.join(args.require)}" +
          (f" (not required, failing: {', '.join(others)}; the step is not complete)" if others else ""))

    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
