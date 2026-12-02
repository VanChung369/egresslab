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
REACHED = {"ok": ("200", "0.4"), "incomplete": ("200", "0.4"), "failed": ("000", ""), "refused": ("000", "0.4"),
           "status": ("503", "")}


def rid(n):
    return f"{n:032x}"


def event(n, name, tag=TAG_A, mode="close", at="2026-12-02T12:00:00.000000001Z"):
    return {"request_id": rid(n), "mode": mode, "event": name, "peer_tag": tag, "at": at}


def served(n, tag, mode="close", close_after=0, ends=()):
    """An accepted request's events, its close close_after seconds after its body, in Go's 9-digit form."""
    return [event(n, "accepted", tag, mode), event(n, "body-sent", tag, mode, "2026-12-02T12:00:01.123456789Z"),
            *(event(n, end, tag, mode, "2026-12-02T12:00:01.2Z") for end in ends),
            event(n, "close-start", tag, mode, f"2026-12-02T12:00:{1 + close_after:02d}.623456789Z"),
            event(n, "close-return", tag, mode, f"2026-12-02T12:00:{1 + close_after:02d}.7Z")]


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
        (self.run / "summary.json").write_text(json.dumps(self.summary))

        with open(self.run / "requests.csv", "w", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=FIELDS)
            writer.writeheader()
            for profile, n, kind in rows:
                http, tls = REACHED[kind]
                result = kind if kind in ("ok", "incomplete") else "failed"
                writer.writerow({"profile": profile, "round": 1, "client": n, "result": result, "http_code": http,
                                 "tls_ready_s": tls, "request_id": rid(n)})

        self.log.write_text(bom + "".join(json.dumps(e) + "\n" for e in events) + tail, encoding="utf-8")

    def main(self):
        with contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()) as err:
            code = verifier["main"](["verify", str(self.run), str(self.log)])

        return code, out.getvalue() + err.getvalue()

    def report(self):
        return json.loads((self.run / "origin-verification.json").read_text())

    def test_every_row_verified_with_nanosecond_timestamps(self):
        self.write([("A", 1, "ok"), ("B", 2, "ok")], served(1, TAG_A, close_after=2) + served(2, TAG_B, close_after=2))

        code, text = self.main()

        self.assertEqual(code, 0, text)
        self.assertEqual(self.report()["classes"]["verified"], 2)
        self.assertEqual(self.report()["origin_close_s"]["close"], {"n": 2, "median": 2.5, "max": 2.5})
        self.assertIn("PASS: 2 rows with egress verified", text)

    def test_parse_at(self):
        parse_at = verifier["parse_at"]

        self.assertAlmostEqual(parse_at("2026-12-02T12:00:01.123456789Z") - parse_at("2026-12-02T12:00:01Z"),
                               0.123456789, places=6)
        self.assertAlmostEqual(parse_at("2026-12-02T12:00:01.5Z") - parse_at("2026-12-02T12:00:00Z"), 1.5)

        for bad in ("", None, "2026-12-02T12:00:01", "2026-12-02T12:00:01.1234567890Z", "2026-12-02 12:00:01Z",
                    "2026-12-02T12:00:01+07:00"):
            with self.subTest(bad):
                self.assertIsNone(parse_at(bad))

    def test_wrong_egress_and_unproven_rows_fail(self):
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
                self.write(rows + [("B", 2, "ok")], events + served(2, TAG_B))

                code, text = self.main()

                self.assertEqual(code, 1, text)
                self.assertEqual(self.report()["classes"][name], 1)
                self.assertEqual(self.report()["faults"][0]["class"], name)
                self.assertIn("FAIL: 1 row(s) without verified egress", text)

    def test_a_dial_failure_is_not_an_egress_fault(self):
        self.write([("A", 1, "ok"), ("B", 2, "failed")], served(1, TAG_A))

        code, text = self.main()

        self.assertEqual(code, 0, text)
        self.assertEqual((self.report()["classes"]["verified"], self.report()["classes"]["not-reached"]), (1, 1))

    def test_nothing_verified_fails(self):
        self.write([("A", 1, "failed"), ("B", 2, "failed")], [])

        code, text = self.main()

        self.assertEqual(code, 1)
        self.assertIn("no row verified", text)

    def test_an_incomplete_download_with_the_right_tag_is_verified_egress(self):
        self.write([("A", 1, "incomplete")], served(1, TAG_A))

        self.assertEqual(self.main()[0], 0)

    def test_other_runs_drops_a_cut_last_line_and_a_bom(self):
        dropped = [event(0, "refused-pending", TAG_A, ""), event(0, "refused-pending", TAG_OTHER, "")]
        for item in dropped:
            item["request_id"] = ""

        self.write([("A", 1, "ok")], served(1, TAG_A) + served(99, TAG_B) + dropped, tail='{"request_id": "0',
                   bom="﻿")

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

    def test_close_timings_and_client_ends_by_mode(self):
        self.summary["controlled_mode"] = "hold"
        self.write([("A", 1, "ok"), ("B", 2, "ok")],
                   served(1, TAG_A, "hold", 30, ("client-close-notify",)) + served(2, TAG_B, "hold", 30, ("client-fin",)))

        code, text = self.main()

        self.assertEqual(code, 0, text)
        self.assertEqual(self.report()["origin_close_s"]["hold"]["median"], 30.5)
        self.assertEqual(self.report()["client_end_seen_at_origin"], {"client-close-notify": 1, "client-fin": 1})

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
                self.assertIn("no expected peer tags", text)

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
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(verifier["main"](["verify"]), 2)


if __name__ == "__main__":
    unittest.main()
