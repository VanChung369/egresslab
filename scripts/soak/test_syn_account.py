import contextlib
import datetime
import io
import json
import runpy
import tempfile
import unittest
from pathlib import Path

acc = runpy.run_path(str(Path(__file__).with_name("syn-account.py")))

T0 = datetime.datetime(2026, 12, 2, 23, 0, 0)


def epoch(seconds):
    return (T0 + datetime.timedelta(seconds=seconds)).astimezone().timestamp()


def stamp(seconds):
    return (T0 + datetime.timedelta(seconds=seconds)).strftime("%Y-%m-%dT%H:%M:%S")


def conn(label, first, syns, synacks):
    return {"label": label, "first": epoch(first), "syns_ms": syns, "synacks_ms": synacks}


class AccountTest(unittest.TestCase):
    def test_run(self):
        with tempfile.TemporaryDirectory() as d:
            run = Path(d)
            (run / "events.log").write_text("﻿" + "\n".join([
                f"{stamp(0)} phase P1 start", f"{stamp(100)} phase P1 exit 1 (helper log lines 1-2) : x",
                f"{stamp(200)} phase P2 start", f"{stamp(300)} phase P2 exit 0 (helper log lines 3-4) : y"]) + "\n",
                encoding="utf-8")
            for phase in ("P1", "P2"):
                (run / phase).mkdir()
                (run / phase / "summary.json").write_text(json.dumps({"expected_peer_tags": {"A": "ta", "B": "tb"}}))
            lab = [{"mode": "lab"},
                   conn("A", 10, [0], [300]), conn("A", 20, [0, 1000], [1300]), conn("A", 30, [0, 1000, 2000], []),
                   conn("B", 40, [0], [80]), conn("A", 250, [0], [300])]
            origin = [{"mode": "origin"},
                      conn("ta", 10.1, [0], [0]), conn("ta", 21.1, [0], [0]),        # A: 3 of 6 SYNs got there
                      conn("ta", 32.1, [0], [0, 1000]),                              # its SYN-ACKs lost on the way down
                      conn("tb", 40.04, [0], [0]), conn("other", 50, [0], [0]), conn("ta", 250.1, [0], [0])]
            (run / "lab.jsonl").write_text("\n".join(json.dumps(x) for x in lab) + "\n")
            (run / "origin.jsonl").write_text("\n".join(json.dumps(x) for x in origin) + "\n")

            with contextlib.redirect_stdout(io.StringIO()) as out:
                code = acc["main"](["syn-account.py", str(run), str(run / "lab.jsonl"), str(run / "origin.jsonl")])

            self.assertEqual(code, 0)
            report = json.loads((run / "syn-account.json").read_text())
            a = report["P1"]["A"]
            self.assertEqual((a["lab_connections"], a["lab_syns"], a["lab_synacks"]), (3, 6, 2))
            self.assertEqual((a["origin_connections"], a["origin_syns"], a["origin_synacks"]), (3, 3, 4))
            self.assertEqual((a["lost_up"], a["lost_down"]), (0.5, 0.5))
            self.assertEqual(a["syns_before_answer"], {"1": 1, "2": 1, "unanswered": 1})
            self.assertEqual(report["P1"]["B"]["lost_up"], 0.0)
            self.assertEqual(report["P2"]["A"]["lab_connections"], 1)
            self.assertIn("== P2", out.getvalue())

    def test_needs_both_counts_in_order(self):
        with tempfile.TemporaryDirectory() as d:
            run = Path(d)
            (run / "events.log").write_text("")
            (run / "x.jsonl").write_text(json.dumps({"mode": "origin"}) + "\n")
            with contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(acc["main"](["s", str(run), str(run / "x.jsonl"), str(run / "x.jsonl")]), 1)
                self.assertEqual(acc["main"](["s"]), 2)


if __name__ == "__main__":
    unittest.main()
