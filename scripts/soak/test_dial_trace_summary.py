import contextlib
import io
import json
import runpy
import tempfile
import unittest
from pathlib import Path

summary = runpy.run_path(str(Path(__file__).with_name("dial-trace-summary.py")))

PROFILE_A, PROFILE_B = "profile_" + "a" * 16, "profile_" + "b" * 16


def trace(seq, result="ok", connect="32.0", connect_result="ok", profile=PROFILE_A, inflight=1, reached="dialed",
          dest_port=None):
    port = "" if dest_port is None else f"dest_port={dest_port} "
    return (f"2026/12/02 21:28:50 proxy dial trace: seq={seq} profile={profile} {port}result={result} reached={reached} "
            f"admit=0.4 window_wait=120.0 authorize=0.1 verify=0.1 spawn=2.0 exec=21.0 init=1.5 connect={connect} "
            f"connect_result={connect_result} handoff=0.6 exit=1.2 dial=60.0 ack=0.2 total=180.0 budget=6000.0 "
            f"window_left=9000.0 inflight={inflight} worker_lines=ok")


class SummaryTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.log = Path(self.dir.name) / "helper.log"

    def tearDown(self):
        self.dir.cleanup()

    def run_main(self, lines, *options):
        self.log.write_text("\n".join(lines) + "\n", encoding="utf-8")

        with contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()) as err:
            code = summary["main"](["summary", *options, str(self.log)])

        return code, out.getvalue() + err.getvalue()

    def test_stages_buckets_and_gaps(self):
        lines = [
            "2026/12/02 21:28:49 EgressLab helper listening",
            trace(1),
            trace(2, connect="1032.5", inflight=12),
            trace(4, "RUNTIME_UNAVAILABLE", "3001.0", "timeout", PROFILE_B, inflight=24),
            trace(5, "LAB_BUSY", "-", "-", reached="arrived"),
            "2026/12/02 21:28:51 proxy stream: managed proxy dial failed: DESTINATION_UNREACHABLE",
        ]
        out = Path(self.dir.name) / "summary.json"

        code, text = self.run_main(lines, "--json", str(out))

        self.assertEqual(code, 0, text)
        s = json.loads(out.read_text(encoding="utf-8"))
        self.assertEqual((s["lines"], s["seq_first"], s["seq_last"], s["seq_missing"]), (4, 1, 5, 1))
        self.assertEqual(s["results"], {"ok": 2, "RUNTIME_UNAVAILABLE": 1, "LAB_BUSY": 1})
        self.assertEqual(s["connect_result"], {"ok": 2, "timeout": 1, "-": 1})
        self.assertEqual(s["connect_ms_by_connect_result"],
                         {"ok": {"<100 ms": 1, "900-1900 ms (one SYN again)": 1},
                          "timeout": {">=2900 ms (the worker's 3 s limit)": 1}})
        self.assertEqual(s["stages_by_result"]["ok"]["connect"],
                         {"n": 2, "p50": 532.2, "p90": 1032.5, "p95": 1032.5, "p99": 1032.5, "max": 1032.5})
        self.assertNotIn("connect", s["stages_by_result"]["LAB_BUSY"])
        self.assertEqual(list(s["connect_ms_by_inflight"]), ["1-8", "9-16", "17-32"])
        self.assertEqual(s["connect_ms_by_inflight"]["17-32"]["n"], 1)
        self.assertEqual(s["profiles"][PROFILE_B], {"RUNTIME_UNAVAILABLE": 1})
        self.assertEqual(s["connect_ms_by_profile"][PROFILE_A]["buckets"],
                         {"<100 ms": 1, "900-1900 ms (one SYN again)": 1})
        self.assertEqual(s["connect_ms_by_profile"][PROFILE_B]["n"], 1)
        self.assertNotIn("-", s["connect_ms_by_profile"])
        self.assertIn("4 trace lines, seq 1..5, 1 missing", text)
        self.assertIn(f"  {PROFILE_B} n 1, p50 3001.0", text)

    def test_destination_port(self):
        lines = [
            trace(1, dest_port=11451),
            trace(2, connect="1032.5", dest_port=53),
            trace(4, "RUNTIME_UNAVAILABLE", "3001.0", "timeout", PROFILE_B, dest_port=11451),
            trace(5, "AUTHORIZATION_DENIED", "-", "-", reached="arrived", dest_port=0),
        ]
        out = Path(self.dir.name) / "summary.json"

        code, text = self.run_main(lines, "--destination-port", "11451", "--json", str(out))

        self.assertEqual(code, 0, text)
        s = json.loads(out.read_text(encoding="utf-8"))
        # The gaps are the whole range's: the other ports' lines are no gap.
        self.assertEqual((s["all_lines"], s["destination_port"], s["lines"], s["seq_missing"]), (4, 11451, 2, 1))
        self.assertEqual(s["results"], {"ok": 1, "RUNTIME_UNAVAILABLE": 1})
        self.assertEqual(s["connect_ms_by_connect_result"],
                         {"ok": {"<100 ms": 1}, "timeout": {">=2900 ms (the worker's 3 s limit)": 1}})
        self.assertIn("2 trace lines for destination port 11451, of 4 in all, seq 1..5, 1 missing", text)

        code, text = self.run_main(lines, "--json", str(out))
        s = json.loads(out.read_text(encoding="utf-8"))
        self.assertEqual((code, s["all_lines"], s["lines"], s["destination_port"]), (0, 4, 4, None))

        code, text = self.run_main(lines, "--destination-port", "8443")
        self.assertEqual(code, 1)
        self.assertIn("no proxy dial trace line for destination port 8443", text)

    def test_destination_port_needs_it_in_every_line(self):
        code, text = self.run_main([trace(1, dest_port=11451), trace(2)], "--destination-port", "11451")

        self.assertEqual(code, 1)
        self.assertIn("Trace does not contain destination ports", text)

        self.assertEqual(self.run_main([trace(1), trace(2)])[0], 0)

    def test_bad_destination_port(self):
        self.log.write_text(trace(1, dest_port=11451) + "\n", encoding="utf-8")

        for bad in ("0", "65536", "-1", "x", "", "1e3", "+80", "١٢"):
            with self.subTest(bad), contextlib.redirect_stderr(io.StringIO()) as err:
                self.assertEqual(summary["main"](["summary", "--destination-port", bad, str(self.log)]), 2)
                self.assertIn("Invalid destination port", err.getvalue())

        for good in ("1", "65535"):
            with self.subTest(good):
                self.assertEqual(self.run_main([trace(1, dest_port=good)], "--destination-port", good)[0], 0)

    def test_line_range(self):
        code, text = self.run_main([trace(1), trace(2), trace(3)], "--lines", "2:3")

        self.assertEqual(code, 0, text)
        self.assertIn("2 trace lines, seq 2..3", text)

    def test_no_trace_lines_fails(self):
        code, text = self.run_main(["2026/12/02 21:28:49 EgressLab helper listening"])

        self.assertEqual(code, 1)
        self.assertIn("no proxy dial trace lines", text)

    def test_malformed_line_fails(self):
        code, text = self.run_main([trace(1), "2026/12/02 proxy dial trace: seq=2 result=ok broken"])

        self.assertEqual(code, 1)
        self.assertIn("malformed trace field", text)

    def test_bad_range(self):
        for bad in ("3:2", "0:1", "x:2", "5"):
            with self.subTest(bad), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(summary["main"](["summary", "--lines", bad, str(self.log)]), 2)


if __name__ == "__main__":
    unittest.main()
