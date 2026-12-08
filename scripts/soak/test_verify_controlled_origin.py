import contextlib
import csv
import io
import json
import runpy
import tempfile
import unittest
from pathlib import Path

verifier = runpy.run_path(str(Path(__file__).with_name("verify-controlled-origin.py")))

TAG_A, TAG_B, TAG_OTHER = "a" * 64, "b" * 64, "c" * 64
FIELDS = ("profile", "round", "client", "result", "http_code", "tls_ready_s", "request_id")
BYTES = 65536
REACHED = {"ok": ("200", "0.4"), "incomplete": ("200", "0.4"), "failed": ("000", ""), "refused": ("000", "0.4"),
           "status": ("503", "")}


def planned(n):
    return [{"round": k} for k in range(1, n + 1)]


def rid(n):
    return f"{n:032x}"


def stamp(seconds):
    """12:00:00 UTC plus seconds, in Go's 9-digit RFC3339Nano form."""
    whole, nanos = divmod(round(seconds * 1e9), 10**9)
    return f"2026-12-02T12:{whole // 60:02d}:{whole % 60:02d}.{nanos:09d}Z"


def event(n, name, tag=TAG_A, mode="close", at=0.000000001):
    return {"request_id": rid(n), "mode": mode, "event": name, "peer_tag": tag, "at": stamp(at)}


def served(n, tag, mode="close", end="client-close-notify", close_s=None, hold_s=75.001):
    """A served request's events in its mode's order. close_s is body-sent to close-start (close, delay)."""
    body = 1.123456789
    steps = [("accepted", 0.5), ("body-sent", body)]

    if mode == "close":
        close = body + (0.5 if close_s is None else close_s)
    elif mode == "delay":
        steps.append((end, body + 0.3))
        close = body + (2.001 if close_s is None else close_s)
    else:
        steps += [(end, body + 0.3), ("hold-start", body + 0.3), ("hold-end", body + 0.3 + hold_s)]
        close = body + 0.3 + hold_s + 0.001

    steps += [("close-start", close), ("close-return", close + 0.01)]

    return [event(n, name, tag, mode, at) for name, at in steps]


class VerifyTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.run = Path(self.dir.name) / "run"
        self.run.mkdir()
        self.log = Path(self.dir.name) / "origin.jsonl"
        self.summary = {"controlled_mode": "close", "expected_peer_tags": {"A": TAG_A, "B": TAG_B}}

    def tearDown(self):
        self.dir.cleanup()

    def write(self, rows, events, tail="", bom=""):
        """rows are (profile, n, kind), n naming the request; each takes its profile's next client in round 1
        and the shape is the rows' own, unless a row gives (..., round, client) or the summary its shape."""
        layout = [sum(1 for row in rows if row[0] == label) for label in ("A", "B")]
        shape = {"layout": layout, "rounds": planned(1), "bytes": BYTES, "planned_bytes": sum(layout) * BYTES,
                 "completed_requests": len(rows), "validation_pass": True}
        summary = {**shape, **self.summary}
        try:
            summary.setdefault("planned_requests", sum(summary["layout"]) * len(summary["rounds"]))
        except TypeError:
            pass
        (self.run / "summary.json").write_text(json.dumps(summary))
        clients = {"A": iter(range(1, layout[0] + 1)), "B": iter(range(layout[0] + 1, sum(layout) + 1))}

        with open(self.run / "requests.csv", "w", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=FIELDS)
            writer.writeheader()
            for profile, n, kind, *place in rows:
                round_number, client = place or (1, next(clients[profile]))
                http, tls = REACHED[kind]
                result = kind if kind in ("ok", "incomplete") else "failed"
                writer.writerow({"profile": profile, "round": round_number, "client": client, "result": result,
                                 "http_code": http, "tls_ready_s": tls, "request_id": rid(n)})

        self.log.write_text(bom + "".join(json.dumps(e) + "\n" for e in events) + tail, encoding="utf-8")


    def main(self, *options):
        with contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()) as err:
            code = verifier["main"](["verify", *options, str(self.run), str(self.log)])

        return code, out.getvalue() + err.getvalue()

    def report(self):
        return json.loads((self.run / "origin-verification.json").read_text())

    def verdicts(self):
        return {name: entry["pass"] for name, entry in self.report()["verdicts"].items()}

    def test_every_row_verified_with_nanosecond_timestamps(self):
        self.write([("A", 1, "ok"), ("B", 2, "ok")], served(1, TAG_A) + served(2, TAG_B))

        code, text = self.main()

        self.assertEqual(code, 0, text)
        self.assertEqual(self.report()["classes"]["verified"], 2)
        self.assertEqual(self.report()["origin_close_s"]["close"], {"n": 2, "median": 0.5, "max": 0.5})
        self.assertEqual(self.verdicts(), {"isolation": True, "workload": True, "lifecycle": True})
        self.assertEqual([self.report()[f"{name}_pass"] for name in ("isolation", "workload", "lifecycle")],
                         [True, True, True])
        self.assertIn("PASS: isolation, workload, lifecycle", text)

    def test_single_double_hop_requires_the_whole_workload_and_origin_lifecycle(self):
        self.summary.update(workload_kind="single-double-hop", expected_peer_tags={"A": TAG_A},
                            layout=[2], planned_bytes=2 * BYTES)
        cases = (
            ([("A", 1, "ok"), ("A", 2, "ok")], served(1, TAG_A) + served(2, TAG_A), (True, True, True)),
            ([("A", 1, "ok")], served(1, TAG_A), (True, False, True)),
            ([("A", 1, "ok"), ("A", 2, "ok")], served(1, TAG_A) + served(2, TAG_OTHER), (False, False, True)),
            ([("A", 1, "ok"), ("A", 2, "failed")], served(1, TAG_A), (True, False, True)),
            ([("A", 1, "ok"), ("A", 2, "ok")], served(1, TAG_A) + served(2, TAG_A)[:-1], (True, True, False)),
        )
        for rows, events, want in cases:
            with self.subTest(want=want, rows=rows):
                self.write(rows, events)
                code, text = self.main()
                self.assertEqual(code, 0 if all(want) else 1, text)
                self.assertEqual(tuple(self.verdicts().values()), want)

    def test_the_workload_must_be_the_whole_plan(self):
        ok = served(1, TAG_A) + served(2, TAG_B) + served(3, TAG_A) + served(4, TAG_B)
        cases = [
            ("missing round", {"rounds": planned(2)}, [("A", 1, "ok"), ("B", 2, "ok")],
             "Missing, duplicate or unexpected"),
            # Every planned row is there; one is there twice.
            ("duplicate client", {"layout": [1, 1], "planned_bytes": 2 * BYTES},
             [("A", 1, "ok", 1, 1), ("A", 3, "ok", 1, 1), ("B", 2, "ok", 1, 2)], "Missing, duplicate or unexpected"),
            ("missing profile", {"layout": [2, 1], "planned_bytes": 3 * BYTES}, [("A", 1, "ok"), ("A", 3, "ok")],
             "Missing, duplicate or unexpected"),
            ("client of the other profile", {}, [("A", 1, "ok", 1, 2), ("B", 2, "ok", 1, 1)],
             "Missing, duplicate or unexpected"),
            ("extra round", {"layout": [1, 1], "planned_bytes": 2 * BYTES},
             [("A", 1, "ok", 1, 1), ("B", 2, "ok", 1, 2), ("A", 3, "ok", 2, 1), ("B", 4, "ok", 2, 2)],
             "Missing, duplicate or unexpected"),
            ("no layout", {"layout": None}, [("A", 1, "ok"), ("B", 2, "ok")], "Invalid workload shape"),
            ("layout as text", {"layout": "1:1"}, [("A", 1, "ok"), ("B", 2, "ok")], "Invalid workload shape"),
            ("empty profile", {"layout": [2, 0]}, [("A", 1, "ok"), ("A", 3, "ok")], "Invalid workload shape"),
            ("rounds as a number", {"rounds": 1}, [("A", 1, "ok"), ("B", 2, "ok")], "Invalid workload shape"),
            ("no rounds", {"rounds": []}, [("A", 1, "ok"), ("B", 2, "ok")], "Invalid workload shape"),
            ("rounds out of order", {"rounds": [{"round": 2}]}, [("A", 1, "ok"), ("B", 2, "ok")],
             "Invalid workload shape"),
            ("planned bytes", {"planned_bytes": BYTES}, [("A", 1, "ok"), ("B", 2, "ok")], "Invalid planned byte count"),
            ("planned requests", {"planned_requests": 3}, [("A", 1, "ok"), ("B", 2, "ok")],
             "Planned or completed request count"),
            ("completed requests", {"completed_requests": 1}, [("A", 1, "ok"), ("B", 2, "ok")],
             "Planned or completed request count"),
            ("the load's own checks failed", {"validation_pass": False}, [("A", 1, "ok"), ("B", 2, "ok")],
             "the load did not pass its own final checks"),
            ("a run from before validation_pass", {"validation_pass": None}, [("A", 1, "ok"), ("B", 2, "ok")],
             "the load did not pass its own final checks"),
        ]

        for name, shape, rows, fault in cases:
            with self.subTest(name):
                self.summary = {"controlled_mode": "close", "expected_peer_tags": {"A": TAG_A, "B": TAG_B}, **shape}
                self.write(rows, ok)

                code, text = self.main()

                self.assertEqual(code, 1, text)
                self.assertFalse(self.verdicts()["workload"])
                self.assertFalse(self.report()["workload_pass"])
                self.assertIn(f"workload: FAIL - {fault}", text)

        self.summary = {"controlled_mode": "close", "expected_peer_tags": {"A": TAG_A, "B": TAG_B},
                        "layout": [1, 1], "rounds": planned(2), "planned_bytes": 4 * BYTES}
        self.write([("A", 1, "ok", 1, 1), ("B", 2, "ok", 1, 2), ("A", 3, "ok", 2, 1), ("B", 4, "ok", 2, 2)], ok)
        code, text = self.main()
        self.assertEqual(code, 0, text)
        self.assertIn("workload: PASS - all 4 planned row(s)", text)

    def test_each_mode_passes_with_its_own_sequence_and_timing(self):
        for mode in ("close", "delay", "hold"):
            with self.subTest(mode):
                self.summary["controlled_mode"] = mode
                self.write([("A", 1, "ok"), ("B", 2, "ok")], served(1, TAG_A, mode) + served(2, TAG_B, mode, "client-fin"))

                code, text = self.main()

                self.assertEqual(code, 0, text)
                self.assertEqual(self.report()["lifecycle_faults"], [])

    def test_parse_at(self):
        parse_at = verifier["parse_at"]

        self.assertAlmostEqual(parse_at("2026-12-02T12:00:01.123456789Z") - parse_at("2026-12-02T12:00:01Z"),
                               0.123456789, places=6)
        self.assertAlmostEqual(parse_at("2026-12-02T12:00:01.5Z") - parse_at("2026-12-02T12:00:00Z"), 1.5)

        for bad in ("", None, "2026-12-02T12:00:01", "2026-12-02T12:00:01.1234567890Z", "2026-12-02 12:00:01Z",
                    "2026-12-02T12:00:01+07:00"):
            with self.subTest(bad):
                self.assertIsNone(parse_at(bad))

    def test_wrong_egress_and_unproven_rows_fail_isolation(self):
        cases = [
            ("cross-route", [("A", 1, "ok")], served(1, TAG_B)),
            ("cross-route", [("A", 1, "ok")], served(1, TAG_B, "hold")),
            ("unknown-egress", [("A", 1, "ok")], served(1, TAG_OTHER)),
            ("duplicate", [("A", 1, "ok")], served(1, TAG_A) + served(1, TAG_A)),
            ("wrong-mode", [("A", 1, "ok")], served(1, TAG_A, "hold")),
            ("origin-refused", [("A", 1, "refused")], [event(1, "refused-budget")]),
            ("origin-refused", [("A", 1, "refused")], [event(1, "refused-capacity")]),
            ("missing-evidence", [("A", 1, "ok")], []),
            ("missing-evidence", [("A", 1, "refused")], []),
            ("missing-evidence", [("A", 1, "status")], []),
            ("missing-evidence", [("A", 1, "incomplete")], []),
        ]

        for name, rows, events in cases:
            with self.subTest(name, rows=rows):
                self.write(rows + [("A", 3, "ok"), ("B", 2, "ok")], events + served(3, TAG_A) + served(2, TAG_B))

                code, text = self.main()

                self.assertEqual(code, 1, text)
                self.assertEqual(self.report()["classes"][name], 1)
                self.assertEqual(self.report()["faults"][0]["class"], name)
                self.assertEqual(self.verdicts(), {"isolation": False, "workload": False, "lifecycle": True})
                self.assertIn(f"isolation: FAIL - 1 row(s) without verified egress ({name} 1)", text)

                self.assertEqual(self.main("--require", "lifecycle")[0], 0)

    def test_dial_failures_fail_the_workload_only(self):
        self.summary.update(layout=[8, 1], rounds=planned(71), planned_bytes=639 * BYTES)
        rows = [("A" if client <= 8 else "B", (n - 1) * 9 + client,
                 "ok" if n == 1 and client in (1, 9) else "failed", n, client)
                for n in range(1, 72) for client in range(1, 10)]
        self.write(rows, served(1, TAG_A) + served(9, TAG_B))

        code, text = self.main()

        self.assertEqual(code, 1, text)
        self.assertEqual((self.report()["classes"]["verified"], self.report()["classes"]["not-reached"]), (2, 637))
        self.assertEqual(self.verdicts(), {"isolation": True, "workload": False, "lifecycle": True})
        self.assertEqual([self.report()[f"{name}_pass"] for name in ("isolation", "workload", "lifecycle")],
                         [True, False, True])
        self.assertIn("workload: FAIL - 637 of 639 row(s) not downloaded in full", text)
        self.assertIn("FAIL: workload", text)

        code, text = self.main("--require", "isolation,lifecycle")

        self.assertEqual(code, 0, text)
        self.assertIn("PASS: isolation, lifecycle (not required, failing: workload; the step is not complete)", text)

    def test_isolation_needs_a_verified_row_for_each_profile(self):
        self.write([("A", 1, "ok"), ("B", 2, "failed")], served(1, TAG_A))

        code, text = self.main("--require", "isolation")

        self.assertEqual(code, 1, text)
        self.assertIn("isolation: FAIL - no verified row for profile B", text)

    def test_nothing_verified_fails_every_verdict(self):
        self.write([("A", 1, "failed"), ("B", 2, "failed")], [])

        code, text = self.main()

        self.assertEqual(code, 1)
        self.assertEqual(self.verdicts(), {"isolation": False, "workload": False, "lifecycle": False})
        self.assertIn("no verified row for profile A, B", text)
        self.assertIn("no completed verified row to check", text)

    def test_lifecycle_faults(self):
        def drop(events, name):
            return [e for e in events if e["event"] != name]

        def swap(events, first, second):
            names = [e["event"] for e in events]
            i, j = names.index(first), names.index(second)
            events[i], events[j] = events[j], events[i]
            return events

        def bad_stamp(events):
            events[1]["at"] = "2026-12-02T12:00:01"
            return events

        cases = [
            ("close", served(1, TAG_A, close_s=1.2), "timing body-sent to close-start 1.200 s"),
            ("close", drop(served(1, TAG_A), "body-sent"), "sequence accepted,close-start,close-return"),
            ("close", drop(served(1, TAG_A), "close-return"), "sequence"),
            ("close", served(1, TAG_A) + [event(1, "body-write-error")], "sequence"),
            ("delay", served(1, TAG_A, "delay", close_s=1.5), "timing body-sent to close-start 1.500 s"),
            ("delay", served(1, TAG_A, "delay", close_s=3.5), "timing"),
            ("delay", drop(served(1, TAG_A, "delay"), "client-close-notify"), "sequence"),
            ("hold", served(1, TAG_A, "hold", hold_s=30), "timing hold-start to hold-end 30.000 s"),
            ("hold", drop(served(1, TAG_A, "hold"), "hold-end"), "sequence"),
            ("hold", served(1, TAG_A, "hold")[:-3], "open: no close logged yet"),
            ("hold", swap(served(1, TAG_A, "hold"), "hold-start", "hold-end"), "sequence"),
            ("close", bad_stamp(served(1, TAG_A)), "timestamp"),
        ]

        for mode, events, reason in cases:
            with self.subTest(mode=mode, reason=reason):
                self.summary["controlled_mode"] = mode
                self.write([("A", 1, "ok"), ("A", 3, "ok"), ("B", 2, "ok")],
                           events + served(3, TAG_A, mode) + served(2, TAG_B, mode))

                code, text = self.main()

                self.assertEqual(code, 1, text)
                self.assertEqual(self.verdicts(), {"isolation": True, "workload": True, "lifecycle": False})
                faults = self.report()["lifecycle_faults"]
                self.assertEqual(len(faults), 1)
                self.assertEqual((faults[0]["request_id"], faults[0]["mode"]), (rid(1), mode))
                self.assertTrue(faults[0]["reason"].startswith(reason), faults[0]["reason"])
                self.assertIn("lifecycle: FAIL - 1 verified row(s) off their mode's sequence or timing", text)

    def test_an_incomplete_row_needs_only_its_accept_and_close(self):
        partial = [event(1, "accepted"), event(1, "body-write-error"), event(1, "close-start"),
                   event(1, "close-return")]
        self.write([("A", 1, "incomplete"), ("B", 2, "ok")], partial + served(2, TAG_B))

        code, text = self.main("--require", "isolation,lifecycle")

        self.assertEqual(code, 0, text)
        self.assertEqual(self.verdicts(), {"isolation": True, "workload": False, "lifecycle": True})

        self.write([("A", 1, "incomplete"), ("B", 2, "ok")], partial[:-1] + served(2, TAG_B))

        self.assertEqual(self.main("--require", "lifecycle")[0], 1)
        self.assertTrue(self.report()["lifecycle_faults"][0]["reason"].startswith("sequence"))

    def test_lifecycle_needs_a_completed_row(self):
        self.write([("A", 1, "incomplete"), ("B", 2, "incomplete")], served(1, TAG_A) + served(2, TAG_B))

        code, text = self.main("--require", "lifecycle")

        self.assertEqual(code, 1, text)
        self.assertIn("lifecycle: FAIL - no completed verified row to check", text)

    def test_other_runs_drops_a_cut_last_line_and_a_bom(self):
        dropped = [event(0, "refused-pending", TAG_A, ""), event(0, "refused-pending", TAG_OTHER, "")]
        for item in dropped:
            item["request_id"] = ""

        self.write([("A", 1, "ok"), ("B", 2, "ok")], served(1, TAG_A) + served(2, TAG_B) + served(99, TAG_B) + dropped,
                   tail='{"request_id": "0', bom="﻿")

        code, text = self.main()

        self.assertEqual(code, 0, text)
        self.assertEqual((self.report()["other_origin_requests"], self.report()["pending_refusals_with_run_tags"]),
                         (1, 1))
        self.assertIn("WARNING: the origin dropped 1 connection(s)", text)

    def test_a_corrupt_line_before_the_end_fails(self):
        self.write([("A", 1, "ok")], [])
        self.log.write_text("not json\n" + "".join(json.dumps(e) + "\n" for e in served(1, TAG_A)))

        code, text = self.main()

        self.assertEqual(code, 1)
        self.assertIn("Origin log line 1 is not an event", text)

    def test_close_timings_and_inferred_client_ends(self):
        self.summary["controlled_mode"] = "hold"
        self.write([("A", 1, "ok"), ("B", 2, "ok")],
                   served(1, TAG_A, "hold", "client-close-notify") + served(2, TAG_B, "hold", "client-fin"))

        code, text = self.main()

        self.assertEqual(code, 0, text)
        self.assertEqual(self.report()["origin_close_s"]["hold"]["median"], 75.302)
        self.assertEqual(self.report()["client_end_inferred_at_origin"], {"client-close-notify": 1, "client-fin": 1})
        self.assertIn("client end as the origin inferred it (diagnostic, not proof)", text)

    def test_refused_inputs(self):
        for name, change in (("no tags", lambda s: s.pop("expected_peer_tags")),
                             ("one tag", lambda s: s.update(expected_peer_tags={"A": TAG_A})),
                             ("same tags", lambda s: s.update(expected_peer_tags={"A": TAG_A, "B": TAG_A}))):
            with self.subTest(name):
                self.summary = {"controlled_mode": "close", "expected_peer_tags": {"A": TAG_A, "B": TAG_B}}
                change(self.summary)
                self.write([("A", 1, "ok")], served(1, TAG_A))

                code, text = self.main()

                self.assertEqual(code, 1)
                self.assertIn("Invalid expected peer tags", text)

    def test_rows_need_their_own_request_ids(self):
        (self.run / "summary.json").write_text(json.dumps(self.summary))
        self.log.write_text("")

        def row(profile, client, request_id):
            return {"profile": profile, "round": 1, "client": client, "result": "ok", "http_code": "200",
                    "tls_ready_s": "0.4", "request_id": request_id}

        for rows in ([row("A", 1, "")], [row("A", n, rid(1)) for n in (1, 2)], [row("C", 1, rid(1))], []):
            with self.subTest(rows=rows):
                with open(self.run / "requests.csv", "w", newline="") as f:
                    writer = csv.DictWriter(f, fieldnames=FIELDS)
                    writer.writeheader()
                    writer.writerows(rows)

                code, text = self.main()

                self.assertEqual(code, 1)
                self.assertIn("request ID of its own", text)

    def test_usage(self):
        with contextlib.redirect_stderr(io.StringIO()) as err:
            self.assertEqual(verifier["main"](["verify"]), 2)
            self.assertEqual(verifier["main"](["verify", "--require", "speed", "run", "log"]), 2)
            self.assertEqual(verifier["main"](["verify", "--require", ",", "run", "log"]), 2)

        self.assertIn("expected a comma list of isolation, workload, lifecycle", err.getvalue())


if __name__ == "__main__":
    unittest.main()
