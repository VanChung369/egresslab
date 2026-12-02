#!/usr/bin/env python3
"""Where the SYNs of a dual-wsl-run.ps1 -CountSyn run were lost (Step 46D.6D).

usage: syn-account.py RUN_DIRECTORY LAB_SYN ORIGIN_SYN

LAB_SYN and ORIGIN_SYN are syn-count.py's outputs. Each phase's window is its start to its exit
(plus 5 s) in RUN_DIRECTORY/events.log; its summary.json's expected_peer_tags name each profile's
peer tag at the origin. Per phase and profile, the lab's connections, SYNs sent and SYN-ACKs got,
against the origin's SYNs got and SYN-ACKs sent:

  lost on the way up    1 - origin SYNs / lab SYNs
  lost on the way down  1 - lab SYN-ACKs / origin SYN-ACKs

and how many SYNs each lab connection sent before its first SYN-ACK. The clocks are three (Windows,
the guest, the origin's host) and not compared closer than a phase.
"""

import datetime
import json
import re
import sys
from collections import Counter
from pathlib import Path

EVENT = re.compile(r"^(\S+) phase (\S+) (start|exit)")
MARGIN_S = 5.0


def read_jsonl(path):
    lines = Path(path).read_text(encoding="utf-8-sig").splitlines()
    return json.loads(lines[0]), [json.loads(line) for line in lines[1:] if line.strip()]


def phase_windows(events_text):
    starts, windows = {}, {}
    for line in events_text.splitlines():
        m = EVENT.match(line.lstrip("﻿"))
        if m:
            at = datetime.datetime.fromisoformat(m[1]).astimezone().timestamp()
            if m[3] == "start":
                starts[m[2]] = at
            elif m[2] in starts:
                windows[m[2]] = (starts[m[2]] - 1.0, at + MARGIN_S)
    return windows


def syns_before_answer(record):
    if not record["synacks_ms"]:
        return "unanswered"
    first_answer = record["synacks_ms"][0]
    return str(sum(1 for t in record["syns_ms"] if t <= first_answer))


def account(windows, tags, lab, origin):
    report = {}
    for phase, (start, end) in windows.items():
        names = {tag: profile for profile, tag in tags.get(phase, {}).items()}
        rows = {}
        for profile in sorted(set(names.values()) | {r["label"] for r in lab}):
            mine = [r for r in lab if r["label"] == profile and start <= r["first"] <= end]
            theirs = [r for r in origin if names.get(r["label"]) == profile and start <= r["first"] <= end]
            lab_syns, lab_synacks = sum(len(r["syns_ms"]) for r in mine), sum(len(r["synacks_ms"]) for r in mine)
            origin_syns, origin_synacks = (sum(len(r["syns_ms"]) for r in theirs),
                                           sum(len(r["synacks_ms"]) for r in theirs))
            rows[profile] = {
                "lab_connections": len(mine), "lab_syns": lab_syns, "lab_synacks": lab_synacks,
                "origin_connections": len(theirs), "origin_syns": origin_syns, "origin_synacks": origin_synacks,
                "lost_up": round(1 - origin_syns / lab_syns, 3) if lab_syns else None,
                "lost_down": round(1 - lab_synacks / origin_synacks, 3) if origin_synacks else None,
                "syns_before_answer": dict(sorted(Counter(syns_before_answer(r) for r in mine).items())),
            }
        report[phase] = rows
    return report


def main(argv):
    if len(argv) != 4:
        print(__doc__.split("\n\n")[1], file=sys.stderr)
        return 2

    run = Path(argv[1])
    windows = phase_windows((run / "events.log").read_text(encoding="utf-8-sig"))
    tags = {}
    for phase in windows:
        summary = run / phase / "summary.json"
        if summary.exists():
            tags[phase] = json.loads(summary.read_text(encoding="utf-8-sig")).get("expected_peer_tags", {})
    lab_header, lab = read_jsonl(argv[2])
    origin_header, origin = read_jsonl(argv[3])
    if lab_header.get("mode") != "lab" or origin_header.get("mode") != "origin":
        print("FAIL: expected a lab count, then an origin count", file=sys.stderr)
        return 1

    report = account(windows, tags, lab, origin)
    (run / "syn-account.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")

    for phase, rows in report.items():
        print(f"== {phase}")
        for profile, r in rows.items():
            print(f"  {profile}: lab {r['lab_connections']} conns, {r['lab_syns']} SYNs out, {r['lab_synacks']} SYN-ACKs in;"
                  f" origin {r['origin_connections']} conns, {r['origin_syns']} SYNs in, {r['origin_synacks']} SYN-ACKs out;"
                  f" lost up {r['lost_up']}, down {r['lost_down']}; SYNs before the answer {r['syns_before_answer']}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
