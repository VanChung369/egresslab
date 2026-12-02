#!/usr/bin/env python3
"""Check a controlled-origin run against the origin's log: each download came out at its own profile's address.

usage: verify-controlled-origin.py RUN_DIRECTORY ORIGIN_LOG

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

It exits 1 on any fault class, or when no row is verified. Origin IDs absent from the run belong to
other runs of the same log, and are only counted; so are connections the origin dropped before their
request with one of this run's tags. A cut last line of the log is skipped. The result, with the
origin-side close timings by mode and how the origin saw each client end, goes to
origin-verification.json in the run directory.
"""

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
CLIENT_ENDS = ("client-close-notify", "client-fin", "client-eof", "client-extra-data", "client-end-timeout",
               "client-read-error")
TIMESTAMP = re.compile(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z")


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


def close_seconds(mine):
    """From body-sent to close-start, on the origin's own clock only."""
    times = {e.get("event"): parse_at(e.get("at")) for e in mine}

    if times.get("body-sent") is None or times.get("close-start") is None:
        return None

    return times["close-start"] - times["body-sent"]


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

    for row in rows:
        mine = events.get(row["request_id"], [])
        result = classify(row, mine, expected, mode)
        counts[result] += 1
        by_profile[row["profile"]][result] += 1

        if result in FAULTS:
            faults.append({"profile": row["profile"], "round": row["round"], "client": row["client"],
                           "request_id": row["request_id"], "class": result})

        if result == "verified":
            seconds = close_seconds(mine)
            if seconds is not None:
                closes[mine[0].get("mode")].append(seconds)

            ends.update(e["event"] for e in mine if e.get("event") in CLIENT_ENDS)

    tags = set(expected.values())
    dropped = sum(1 for e in events.get("", []) if e.get("event") == "refused-pending" and e.get("peer_tag") in tags)

    report = {
        "rows": len(rows),
        "classes": counts,
        "profiles": by_profile,
        "faults": faults,
        "other_origin_requests": len(set(events) - set(ids) - {""}),
        "pending_refusals_with_run_tags": dropped,
        "origin_close_s": {m: {"n": len(v), "median": round(statistics.median(v), 3), "max": round(max(v), 3)}
                           for m, v in closes.items()},
        "client_end_seen_at_origin": dict(ends),
    }

    (run / "origin-verification.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")

    return report


def main(argv):
    if len(argv) != 3:
        print(__doc__.splitlines()[2], file=sys.stderr)
        return 2

    try:
        report = verify(argv[1], argv[2])
    except (VerifyFailure, OSError, ValueError, KeyError) as e:
        print(f"FAIL: {e}", file=sys.stderr)
        return 1

    classes = report["classes"]
    print(f"{report['rows']} rows: " + ", ".join(f"{k} {v}" for k, v in classes.items() if v) +
          f"; {report['other_origin_requests']} origin request(s) from other runs")

    for mode, entry in report["origin_close_s"].items():
        print(f"  {mode}: closed {entry['median']} s after the body (median, origin clock), at most {entry['max']} s")

    if report["client_end_seen_at_origin"]:
        print("  client end seen by the origin: " +
              ", ".join(f"{k} {v}" for k, v in report["client_end_seen_at_origin"].items()))

    if report["pending_refusals_with_run_tags"]:
        print(f"  WARNING: the origin dropped {report['pending_refusals_with_run_tags']} connection(s) of this "
              "run's addresses before their request (this log may span other runs)")

    bad = sum(classes[k] for k in FAULTS)

    if bad:
        print(f"FAIL: {bad} row(s) without verified egress", file=sys.stderr)
        return 1

    if not classes["verified"]:
        print("FAIL: no row verified at the origin", file=sys.stderr)
        return 1

    print(f"PASS: {classes['verified']} rows with egress verified at the origin, {classes['not-reached']} did not "
          "reach it")

    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
