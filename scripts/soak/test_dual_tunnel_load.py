import argparse
import contextlib
import csv
import datetime
import hashlib
import io
import json
import math
import os
import re
import runpy
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

SCRIPT = Path(__file__).with_name("dual-tunnel-load.py")
load = runpy.run_path(str(SCRIPT))
scope = load["main"].__globals__

SmokeFailure = load["SmokeFailure"]
parse_layout = load["parse_layout"]
parse_download = load["parse_download"]
percentile = load["percentile"]

URL = "https://speed.example.net/__down?bytes=262144"
TOKEN = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
ORIGIN = "https://origin.example.net:8443"
CONTROLLED_URL = ORIGIN + "/close/262144"
CREDENTIALS = [
    {"endpoint_id": "proxy_a", "protocol": "socks5", "listen": "127.0.0.1:1082", "username": "aa11", "password": "bb22"},
    {"endpoint_id": "proxy_b", "protocol": "socks5", "listen": "127.0.0.1:1083", "username": "cc33", "password": "dd44"},
]


def output(http="200", remote="127.0.0.1", port="1082", size="262144", timings=("0.001", "0.9", "1.2", "8.5"),
           local_port="53000", http_version="2"):
    return "|".join([http, remote, port, size, *timings, local_port, http_version])


def hold(i):
    return {
        "id": f"reservation-{i}",
        "ipv4": f"8.8.4.{10 + i}",
        "public_key_sha256": "key",
        "owner": {"profile_id": f"profile-{i}", "runtime_id": "runtime", "helper_epoch": "epoch",
                  "namespace": f"ns-{i}", "tunnel_generation": f"gen-{i}"},
    }


class LayoutTest(unittest.TestCase):
    def test_accepts_the_guide_layouts(self):
        for value, expected in (("1:1", (1, 1)), ("4:4", (4, 4)), ("16:16", (16, 16)), ("24:8", (24, 8)),
                                ("8:24", (8, 24))):
            self.assertEqual(parse_layout(value), expected)

    def test_refuses_layouts_beyond_the_helper(self):
        for value in ("25:1", "16:17", "24:9", "0:4", "4:0", "-1:2", "a:b", "1:2:3", "4", ""):
            with self.subTest(value), self.assertRaises(argparse.ArgumentTypeError):
                parse_layout(value)


class UrlTest(unittest.TestCase):
    def test_accepts_https_with_a_query(self):
        load["validate_url"](URL)

    def test_refusals(self):
        for url in ("http://speed.example.net/x", "https://user:pw@speed.example.net/x", "https:///x",
                    "https://api4.ipify.org/", "https://ifconfig.co/ip", "https://speed.example.net:99999/x",
                    "https://speed.example.net/x#frag"):
            with self.subTest(url), self.assertRaises(SmokeFailure):
                load["validate_url"](url)


class DownloadParseTest(unittest.TestCase):
    def test_a_complete_download(self):
        self.assertEqual(parse_download(0, output() + "\n", "1082", 262144), {
            "result": "ok", "curl_exit": 0, "http_code": "200", "bytes": 262144, "connect_s": 0.001,
            "tls_ready_s": 0.9, "ttfb_s": 1.2, "total_s": 8.5, "local_port": 53000, "http_version": "2",
        })

    def test_the_local_port_and_version_never_change_the_result(self):
        for local_port, http_version, expected in (("0", "0", (None, None)), ("x", "1.1", (None, "1.1")),
                                                   ("65536", "2", (None, "2")), ("", "h2", (None, None)),
                                                   ("65535", "1.1", (65535, "1.1"))):
            with self.subTest(local_port=local_port, http_version=http_version):
                result = parse_download(0, output(local_port=local_port, http_version=http_version), "1082", 262144)
                self.assertEqual((result["result"], result["local_port"], result["http_version"]), ("ok", *expected))

        refused = parse_download(97, output(http="000", remote="", port="0", size="0", local_port="53624",
                                            http_version="0"), "1082", 262144)
        self.assertEqual((refused["result"], refused["local_port"]), ("failed", 53624))

    def test_the_wrong_transport(self):
        for remote, port in (("10.0.0.1", "1082"), ("127.0.0.1", "1083"), ("8.8.8.8", "443")):
            with self.subTest(remote=remote, port=port):
                self.assertEqual(parse_download(0, output(remote=remote, port=port), "1082", 262144)["result"],
                                 "unexpected-transport")

    def test_missing_bytes(self):
        for exit_code, size in ((0, "262143"), (18, "131072"), (28, "1"), (0, "262145")):
            with self.subTest(exit_code=exit_code, size=size):
                result = parse_download(exit_code, output(size=size), "1082", 262144)
                self.assertEqual((result["result"], result["bytes"]), ("incomplete", int(size)))

    def test_failures(self):
        cases = [
            (0, output(http="503", size="0")),
            (0, output(http="404", size="262144")),
            (97, output(http="000", remote="", port="0", size="0", timings=("0.001", "0", "0", "0.01"))),
            (7, output(http="000", remote="", port="0", size="0")),
            (0, output(remote="", port="0")),
            (56, output()),
            (23, output()),
        ]

        for exit_code, text in cases:
            with self.subTest(text=text):
                self.assertEqual(parse_download(exit_code, text, "1082", 262144)["result"], "failed")

    def test_malformed_output(self):
        for text in ("", "200|127.0.0.1|1082|262144", output() + "|extra", output(size="x"), output(size="-1"),
                     "200|127.0.0.1|1082|262144|0.001|0.9|1.2|8.5",
                     output(timings=("0.1", "nan", "1", "2")), output(timings=("0.1", "-1", "1", "2")),
                     output(timings=("0.1", "inf", "1", "2"))):
            with self.subTest(text=text):
                result = parse_download(0, text, "1082", 262144)
                self.assertEqual((result["result"], result["bytes"], result["total_s"]), ("failed", 0, None))


class StatsTest(unittest.TestCase):
    def test_percentile(self):
        values = list(range(1, 101))

        self.assertIsNone(percentile([], 0.5))
        self.assertEqual(percentile([7.123456], 0.95), 7.1235)
        self.assertEqual(percentile(values, 0.50), 50)
        self.assertEqual(percentile(values, 0.95), 95)
        self.assertEqual(percentile(values, 1.0), 100)
        self.assertEqual(percentile([3, 1, 2], 0.5), 2)
        self.assertEqual(percentile([4, 1, 3, 2], 0.5), 2)

    def test_latency_stats_skip_missing_values(self):
        rows = [{"t": None}, {"t": 2.0}, {"t": 1.0}, {"t": 4.0}]

        self.assertEqual(load["latency_stats"](rows, "t"), {"n": 3, "p50": 2.0, "p95": 4.0, "p99": 4.0, "max": 4.0})
        self.assertEqual(load["latency_stats"]([{"t": None}], "t"),
                         {"n": 0, "p50": None, "p95": None, "p99": None, "max": None})

    def test_peaks(self):
        rows = [
            {"started_mono": 0.0, "ended_mono": 10.0, "tls_ready_s": 1.0},
            {"started_mono": 1.0, "ended_mono": 5.0, "tls_ready_s": 0.5},
            {"started_mono": 5.0, "ended_mono": 9.0, "tls_ready_s": None},
            {"started_mono": 9.5, "ended_mono": 12.0, "tls_ready_s": 0.0},
        ]

        self.assertEqual(load["peak_inflight"](rows), 2)
        self.assertEqual(load["peak_inflight"](rows[:3] + [{"started_mono": 2.0, "ended_mono": 3.0}]), 3)
        self.assertEqual(load["peak_inflight"]([]), 0)
        self.assertEqual(load["peak_established"](rows), 2)
        self.assertEqual(load["peak_established"](rows[2:]), 0)

        waited = [{"started_mono": 0.0, "ended_mono": 4.0, "tls_ready_s": 0.5},
                  {"started_mono": 1.0, "ended_mono": 6.0, "tls_ready_s": 3.5}]
        self.assertEqual(load["peak_inflight"](waited), 2)
        self.assertEqual(load["peak_established"](waited), 1)

    def test_throughput(self):
        rows = [{"started_mono": 0.0, "ended_mono": 4.0, "bytes": 500000},
                {"started_mono": 2.0, "ended_mono": 8.0, "bytes": 500000}]

        self.assertEqual(load["throughput_mbps"](rows), 1.0)
        self.assertIsNone(load["throughput_mbps"]([]))

    def test_summarize(self):
        def row(profile, n, result, total, started, ended):
            return {"profile": profile, "round": n, "result": result, "bytes": 262144 if result == "ok" else 0,
                    "connect_s": 0.001, "tls_ready_s": 1.0, "ttfb_s": 1.5, "total_s": total,
                    "started_mono": started, "ended_mono": ended}

        rows = [row("A", 1, "ok", 8.0, 0, 8), row("A", 1, "ok", 9.0, 0, 9), row("B", 1, "failed", 2.0, 0, 2),
                row("A", 2, "ok", 8.0, 20, 28), row("A", 2, "ok", 8.0, 20, 28), row("B", 2, "ok", 8.0, 20, 28)]

        summary = load["summarize"](rows, (2, 1), 2)

        self.assertEqual(summary["results"], {"ok": 5, "incomplete": 0, "unexpected-transport": 0, "failed": 1})
        self.assertEqual(summary["profiles"]["A"]["results"]["ok"], 4)
        self.assertEqual(summary["profiles"]["A"]["clients"], 2)
        self.assertEqual(summary["profiles"]["B"]["total_s"], {"n": 1, "p50": 8.0, "p95": 8.0, "p99": 8.0, "max": 8.0})
        self.assertEqual([r["ok"] for r in summary["rounds"]], [2, 3])
        self.assertEqual([r["peak_in_flight"] for r in summary["rounds"]], [3, 3])
        self.assertEqual(summary["rounds"][1]["throughput_mbps"], round(3 * 262144 * 8 / 8 / 1e6, 3))
        self.assertTrue(summary["rounds"][0]["all_in_flight_at_once"])


class CurlTest(unittest.TestCase):
    def run_download(self, rate, completed, *extra):
        run = mock.Mock(return_value=completed) if not isinstance(completed, Exception) else \
            mock.Mock(side_effect=completed)

        with mock.patch.object(scope["subprocess"], "run", run):
            result = load["download"]("/usr/bin/curl", CREDENTIALS[0], "1082", URL, 262144, rate, 90, *extra)

        return run, result

    def test_credentials_only_on_stdin(self):
        run, result = self.run_download(32, subprocess.CompletedProcess([], 0, stdout=output()))
        argv = run.call_args.args[0]

        self.assertEqual(result["result"], "ok")
        self.assertEqual(argv[-1], URL)
        self.assertNotIn("aa11", " ".join(argv))
        self.assertNotIn("bb22", " ".join(argv))
        self.assertIn('proxy-user = "aa11:bb22"', run.call_args.kwargs["input"])
        self.assertIn('proxy = "socks5h://127.0.0.1:1082"', run.call_args.kwargs["input"])
        self.assertEqual(argv[argv.index("--limit-rate") + 1], "32k")
        self.assertEqual(argv[argv.index("--max-time") + 1], "90")
        self.assertEqual(argv[argv.index("--max-filesize") + 1], "262144")
        self.assertEqual(argv[argv.index("--write-out") + 1], scope["WRITE_OUT"])
        self.assertIn("-q", argv)
        self.assertNotIn("--http1.1", argv)
        self.assertNotIn("Connection: close", argv)

    def test_connection_close_mode(self):
        run, _ = self.run_download(0, subprocess.CompletedProcess([], 0, stdout=output()), True)
        argv = run.call_args.args[0]

        self.assertIn("--http1.1", argv)
        self.assertEqual(argv[argv.index("--header") + 1], "Connection: close")
        self.assertEqual(argv[-1], URL)

    def test_unlimited_rate(self):
        run, _ = self.run_download(0, subprocess.CompletedProcess([], 0, stdout=output()))
        self.assertNotIn("--limit-rate", run.call_args.args[0])

    def test_a_hung_curl_fails(self):
        _, result = self.run_download(32, subprocess.TimeoutExpired("curl", 105))
        self.assertEqual((result["result"], result["curl_exit"]), ("failed", -1))


class ControlledTest(unittest.TestCase):
    # The same vector is in controlled-origin/main_test.go.
    def test_peer_fingerprint_vector(self):
        self.assertEqual(load["peer_fingerprint"](TOKEN, "203.0.113.7"),
                         "b3378fbbbc358caa9763f534a333c7a579f7d2f9b5fb03e8c6593308b16c6d5c")

        with self.assertRaises(ValueError):
            load["peer_fingerprint"](TOKEN, "2001:db8::1")

    def test_controlled_mode(self):
        for url, size, mode in ((ORIGIN + "/close/65536", 65536, "close"), (ORIGIN + "/hold/262144", 262144, "hold"),
                                (ORIGIN + "/delay/65536", 65536, "delay")):
            with self.subTest(url):
                self.assertEqual(load["controlled_mode"](ORIGIN, url, size), mode)

        for origin, url, size in (("http://origin.example.net", "http://origin.example.net/close/65536", 65536),
                                  (ORIGIN, "https://other.example.net/close/65536", 65536),
                                  (ORIGIN, ORIGIN + ".evil.net/close/65536", 65536),
                                  (ORIGIN, ORIGIN + "/close/65536", 262144),
                                  (ORIGIN, ORIGIN + "/close/131072", 131072),
                                  (ORIGIN, ORIGIN + "/stream/65536", 65536),
                                  (ORIGIN, ORIGIN + "/close/65536?x=1", 65536),
                                  (ORIGIN, ORIGIN + "/close/065536", 65536),
                                  ("", "/close/65536", 65536),
                                  (ORIGIN + "/base", ORIGIN + "/base/close/65536", 65536),
                                  (ORIGIN + "?x=1", ORIGIN + "?x=1/close/65536", 65536),
                                  ("https://u:p@origin.example.net", "https://u:p@origin.example.net/close/65536", 65536)):
            with self.subTest(url=url, size=size), self.assertRaises(SmokeFailure):
                load["controlled_mode"](origin, url, size)

    def test_the_token_only_on_stdin_and_never_in_the_environment(self):
        run = mock.Mock(return_value=subprocess.CompletedProcess([], 0, stdout=output()))

        with mock.patch.object(scope["subprocess"], "run", run), \
                mock.patch.dict(os.environ, {"EGRESSLAB_BENCH_TOKEN": TOKEN}):
            result = load["download"]("/usr/bin/curl", CREDENTIALS[0], "1082", CONTROLLED_URL, 262144, 0, 90, False,
                                      TOKEN, "0123456789abcdef0123456789abcdef")

        argv, kwargs = run.call_args.args[0], run.call_args.kwargs

        self.assertEqual(result["result"], "ok")
        self.assertEqual(argv[-2:], ["--url", CONTROLLED_URL])
        self.assertIn("--http1.1", argv)
        self.assertNotIn(TOKEN, " ".join(argv))
        self.assertIn(f'header = "X-EgressLab-Benchmark-Token: {TOKEN}"', kwargs["input"])
        self.assertIn('header = "X-EgressLab-Benchmark-ID: 0123456789abcdef0123456789abcdef"', kwargs["input"])
        self.assertNotIn("EGRESSLAB_BENCH_TOKEN", kwargs["env"])

    def test_origin_cacert_reaches_curl_only_when_given(self):
        run = mock.Mock(return_value=subprocess.CompletedProcess([], 0, stdout=output()))

        with mock.patch.object(scope["subprocess"], "run", run):
            load["download"]("/usr/bin/curl", CREDENTIALS[0], "1082", CONTROLLED_URL, 262144, 0, 90, False, TOKEN,
                             "0123456789abcdef0123456789abcdef", cacert="/tmp/origin-ca.crt")
            with_ca = run.call_args.args[0]
            load["download"]("/usr/bin/curl", CREDENTIALS[0], "1082", CONTROLLED_URL, 262144, 0, 90, False, TOKEN,
                             "0123456789abcdef0123456789abcdef")
            without = run.call_args.args[0]

        i = with_ca.index("--cacert")
        self.assertEqual(with_ca[i:i + 3], ["--cacert", "/tmp/origin-ca.crt", "--ssl-revoke-best-effort"])
        self.assertNotIn("--cacert", without)
        self.assertNotIn("--ssl-revoke-best-effort", without)

    def test_no_token_no_header(self):
        run = mock.Mock(return_value=subprocess.CompletedProcess([], 0, stdout=output()))

        with mock.patch.object(scope["subprocess"], "run", run):
            load["download"]("/usr/bin/curl", CREDENTIALS[0], "1082", URL, 262144, 0, 90)

        self.assertNotIn("X-EgressLab", run.call_args.kwargs["input"])
        self.assertNotIn("--http1.1", run.call_args.args[0])

    def test_fetch_gives_each_controlled_request_an_id(self):
        calls = []

        def download(*args, **kwargs):
            calls.append(args)
            return parse_download(0, output(), "1082", 262144)

        barrier = mock.Mock()

        with mock.patch.dict(scope, {"download": download}):
            plain = load["fetch"]("curl", ("A", CREDENTIALS[0], "1082"), 1, 1, URL, 262144, 0, 90, barrier, False)
            first = load["fetch"]("curl", ("A", CREDENTIALS[0], "1082"), 1, 1, CONTROLLED_URL, 262144, 0, 90, barrier,
                                  False, TOKEN)
            second = load["fetch"]("curl", ("A", CREDENTIALS[0], "1082"), 1, 2, CONTROLLED_URL, 262144, 0, 90, barrier,
                                   False, TOKEN)

        self.assertEqual(plain["request_id"], "")
        self.assertEqual(len(calls[0]), 8)
        self.assertRegex(first["request_id"], r"^[0-9a-f]{32}$")
        self.assertNotEqual(first["request_id"], second["request_id"])
        self.assertEqual(calls[1][-2:], (TOKEN, first["request_id"]))


class EgressTest(unittest.TestCase):
    def test_every_source_must_match(self):
        answers = iter([(0, ["200", "127.0.0.1", "1082"], "8.8.4.10"), (0, ["200", "127.0.0.1", "1082"], "8.8.4.10"),
                        (0, ["200", "127.0.0.1", "1083"], "8.8.4.11"), (0, ["200", "127.0.0.1", "1083"], "8.8.4.99")])

        with mock.patch.dict(load["smoke"], {"request": lambda *a: next(answers)}), \
                self.assertRaisesRegex(SmokeFailure, "Profile 2: egress check mismatch"):
            load["verify_egress"]("curl", CREDENTIALS, ["1082", "1083"], [hold(0), hold(1)], 30)

    def test_wrong_transport_and_timeouts(self):
        def wrong(*a):
            return 0, ["200", "127.0.0.1", "1083"], "8.8.4.10"

        def hang(*a):
            raise subprocess.TimeoutExpired("curl", 45)

        for request, message in ((wrong, "unexpected-transport"), (hang, "failed")):
            with self.subTest(message), mock.patch.dict(load["smoke"], {"request": request}), \
                    self.assertRaisesRegex(SmokeFailure, message):
                load["verify_egress"]("curl", CREDENTIALS, ["1082", "1083"], [hold(0), hold(1)], 30)


class MainTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.out = Path(self.dir.name) / "load"
        self.snapshots = 0
        self.egress = 0
        self.results = None
        self.modes = set()
        self.tokens = []
        self.cacerts = set()
        self.expected_options = ["-runtime", "lima", "-lima-instance", "egresslab"]
        self.snapshot_fault = None
        self.egress_fault = None

    def tearDown(self):
        self.dir.cleanup()

    def controller(self, binary, *args):
        self.assertEqual(args[0], "endpoint-credentials")
        return dict(CREDENTIALS[0] if args[1] == "proxy_a" else CREDENTIALS[1])

    def download(self, curl, credentials, port, url, expected, rate, timeout, connection_close, token=None,
                 request_id=None, cacert=None):
        self.modes.add(connection_close)
        self.tokens.append((token, request_id))
        self.cacerts.add(cacert)
        result = self.results(port) if self.results else "ok"
        return parse_download(0, output(port=port, size="262144" if result == "ok" else "1000"), port, expected)

    def run_main(self, *extra, targets=None, workload=None):
        holds = {"authority": "a", "reservations": [hold(0), hold(1)]}

        def verify_snapshot(binary, options, before, current, *, double_hop):
            self.assertEqual(options, self.expected_options)
            self.assertEqual(double_hop, workload is not None and "--single-clients" in workload)
            self.assertEqual(len(current), 1 if double_hop else 2)
            self.snapshots += 1
            if self.snapshots == self.snapshot_fault:
                raise SmokeFailure("Reservation changed during validation")

        def verify_egress(*a):
            self.egress += 1
            if self.egress == self.egress_fault:
                raise SmokeFailure("Profile 2: egress check mismatch")

        targets = targets or ["--target", "profile-0", "proxy_a", "--target", "profile-1", "proxy_b"]
        argv = ["dual-tunnel-load.py", "--controller", "lab", *targets, *(workload or ["--layout", "2:1"]),
                "--url", URL, "--rounds", "2", "--gap", "0", "--out",
                str(self.out), *extra]

        with mock.patch.object(sys, "argv", argv), \
                mock.patch.dict(scope, {"read_holds": lambda binary: holds, "controller": self.controller,
                                        "verify_snapshot": verify_snapshot, "verify_egress": verify_egress,
                                        "download": self.download}), \
                mock.patch.object(scope["shutil"], "which", return_value="/usr/bin/curl"), \
                contextlib.redirect_stdout(io.StringIO()) as stdout:
            load["main"]()

        return stdout.getvalue()

    def test_one_double_hop_target_can_fill_its_24_stream_share(self):
        self.run_main("--rounds", "1", targets=["--target", "profile-0", "proxy_a"],
                      workload=["--single-clients", "24"])
        summary = json.loads((self.out / "summary.json").read_text())
        self.assertEqual(summary["workload_kind"], "single-double-hop")
        self.assertEqual(summary["layout"], [24])
        self.assertEqual(summary["results"]["ok"], 24)
        self.assertEqual(list(summary["profiles"]), ["A"])
        self.assertEqual(self.snapshots, 3)

    def test_single_workload_rejects_capacity_and_target_mismatches(self):
        with self.assertRaisesRegex(SmokeFailure, "1-24 clients"):
            self.run_main(workload=["--single-clients", "25"], targets=["--target", "profile-0", "proxy_a"])
        with self.assertRaisesRegex(SmokeFailure, "Expected one target"):
            self.run_main(workload=["--single-clients", "24"])

    def test_single_workload_binds_the_trusted_double_hop(self):
        reservation = hold(0)
        owner = reservation["owner"]
        info = {"authorization_configured": True, "runtime_id": owner["runtime_id"],
                "helper_id": owner["helper_epoch"], "public_key_sha256": reservation["public_key_sha256"],
                "interface": 6}
        lab = {"profile_id": owner["profile_id"], "namespace": owner["namespace"],
               "topology": "double_hop", "state": "tunnel_configured"}
        verify_route = load["multi"]["verify_double_hop"]
        verify_route(info, [lab], reservation)
        for bad_info, bad_labs in ((dict(info, interface=5), [lab]),
                                   (dict(info, interface="6"), [lab]),
                                   (dict(info, helper_id="restarted"), [lab]),
                                   (info, [dict(lab, topology="single_hop")]),
                                   (info, [lab, lab])):
            with self.subTest(helper=bad_info, labs=bad_labs), self.assertRaises(SmokeFailure):
                verify_route(bad_info, bad_labs, reservation)

    def test_a_passing_run(self):
        output_text = self.run_main()

        with open(self.out / "requests.csv") as f:
            rows = list(csv.DictReader(f))
        summary = json.loads((self.out / "summary.json").read_text())
        written = (self.out / "requests.csv").read_text() + (self.out / "summary.json").read_text()

        self.assertEqual(len(rows), 6)
        self.assertEqual(sorted({(r["profile"], r["client"]) for r in rows}), [("A", "1"), ("A", "2"), ("B", "3")])
        self.assertEqual(summary["results"]["ok"], 6)
        self.assertEqual(summary["layout"], [2, 1])
        self.assertEqual((self.snapshots, self.egress), (4, 2))
        self.assertEqual((summary["connection_close"], summary["budget_mib"], summary["planned_bytes"]),
                         (False, 64, 2 * 3 * 262144))
        self.assertEqual(self.modes, {False})
        self.assertEqual({r["local_port"] for r in rows}, {"53000"})

        for r in rows:
            started = datetime.datetime.fromisoformat(r["started_utc"])
            ended = datetime.datetime.fromisoformat(r["ended_utc"])
            self.assertEqual(started.utcoffset(), datetime.timedelta(0))
            self.assertLessEqual(started, ended)

        for secret in ("aa11", "bb22", "cc33", "dd44", "speed.example.net", "8.8.4.", "127.0.0.1"):
            self.assertNotIn(secret, written)

        self.assertIn("PASS: 6 downloads, layout 2:1", output_text)
        self.assertEqual((summary["planned_requests"], summary["completed_requests"], summary["validation_pass"]),
                         (6, 6, True))

    def test_any_incomplete_download_fails_after_the_summary(self):
        self.results = lambda port: "short" if port == "1083" else "ok"

        with self.assertRaisesRegex(SmokeFailure, "2 of 6 downloads did not complete"):
            self.run_main()

        summary = json.loads((self.out / "summary.json").read_text())
        self.assertEqual(summary["results"]["incomplete"], 2)
        self.assertFalse(summary["validation_pass"])

    def test_a_run_cut_midway_is_not_a_pass(self):
        # The first is read before the load, the third after its second round.
        self.snapshot_fault = 3

        with self.assertRaisesRegex(SmokeFailure, "Reservation changed"):
            self.run_main("--rounds", "3")

        summary = json.loads((self.out / "summary.json").read_text())
        self.assertEqual((summary["planned_requests"], summary["completed_requests"], summary["validation_pass"]),
                         (9, 6, False))

    def test_a_failed_check_after_the_load_is_not_a_pass(self):
        # The second check, after the load.
        self.egress_fault = 2

        with self.assertRaisesRegex(SmokeFailure, "egress check mismatch"):
            self.run_main()

        summary = json.loads((self.out / "summary.json").read_text())
        self.assertEqual((summary["completed_requests"], summary["results"]["ok"], summary["validation_pass"]),
                         (6, 6, False))

    def test_a_run_exactly_at_the_budget(self):
        def download(curl, credentials, port, url, expected, rate, timeout, connection_close):
            return parse_download(0, output(port=port, size=str(expected)), port, expected)

        self.download = download

        self.assertIn("PASS: 9 downloads", self.run_main("--bytes", "4194304", "--rounds", "3", "--budget-mib", "36"))

    def test_connection_close_reaches_every_download(self):
        self.run_main("--connection-close")

        self.assertEqual(self.modes, {True})
        self.assertTrue(json.loads((self.out / "summary.json").read_text())["connection_close"])

    def test_a_wrong_listener_stops_the_run(self):
        def download(curl, credentials, port, url, expected, rate, timeout, connection_close):
            return parse_download(0, output(port="9999"), port, expected)

        self.download = download

        with self.assertRaisesRegex(SmokeFailure, "did not go through its own endpoint"):
            self.run_main()

        summary = json.loads((self.out / "summary.json").read_text())
        self.assertEqual(summary["results"]["unexpected-transport"], 3)

    def test_argument_checks(self):
        for extra, message in ((["--rounds", "0"], "Invalid rounds"), (["--timeout", "9"], "Invalid timeout"),
                               (["--bytes", "65535"], "Invalid byte count"), (["--rate-kib", "-1"], "Invalid rate"),
                               (["--gap", "61"], "Invalid gap"), (["--budget-mib", "0"], "Invalid budget"),
                               (["--bytes", "8388608", "--rounds", "3"], "plans 72 MiB, over the 64 MiB budget"),
                               (["--bytes", "4194304", "--rounds", "3", "--budget-mib", "35"],
                                "plans 36 MiB, over the 35 MiB budget")):
            with self.subTest(message), self.assertRaisesRegex(SmokeFailure, message):
                self.run_main(*extra)

            self.assertFalse(self.out.exists())

    def test_wsl_runtime(self):
        self.expected_options = ["-runtime", "wsl", "-wsl-distro", "Ubuntu-22.04"]

        self.assertIn("PASS: 6 downloads", self.run_main("--wsl-distro", "Ubuntu-22.04"))

    def test_lima_instance(self):
        self.expected_options = ["-runtime", "lima", "-lima-instance", "other"]

        self.assertIn("PASS: 6 downloads", self.run_main("--lima-instance", "other"))

    def test_an_empty_runtime_name(self):
        for extra in (["--wsl-distro", ""], ["--lima-instance", ""]):
            with self.subTest(extra), self.assertRaisesRegex(SmokeFailure, "Empty runtime name"):
                self.run_main(*extra)

            self.assertFalse(self.out.exists())

    def test_no_key_log_for_curl(self):
        run = mock.Mock(return_value=subprocess.CompletedProcess([], 0, stdout=output()))

        with mock.patch.object(scope["subprocess"], "run", run),                 mock.patch.dict(os.environ, {"SSLKEYLOGFILE": "keys.log"}):
            load["download"]("/usr/bin/curl", CREDENTIALS[0], "1082", URL, 262144, 0, 90)

        self.assertNotIn("SSLKEYLOGFILE", run.call_args.kwargs["env"])

    def test_one_runtime_only(self):
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()):
            self.run_main("--lima-instance", "egresslab", "--wsl-distro", "Ubuntu-22.04")

        self.assertFalse(self.out.exists())

    def run_controlled(self, token=TOKEN, origin=ORIGIN, url=CONTROLLED_URL, *extra):
        env = {"EGRESSLAB_BENCH_TOKEN": token, "EGRESSLAB_BENCH_ORIGIN": origin}

        with mock.patch.dict(os.environ, env):
            text = self.run_main("--controlled", "--url", url, *extra)
            left = os.environ.get("EGRESSLAB_BENCH_TOKEN")

        return text, left

    def test_a_controlled_run(self):
        text, left = self.run_controlled()

        with open(self.out / "requests.csv") as f:
            rows = list(csv.DictReader(f))
        summary = json.loads((self.out / "summary.json").read_text())
        written = (self.out / "requests.csv").read_text() + (self.out / "summary.json").read_text()

        self.assertIsNone(left, "the token stayed in the environment")
        self.assertEqual(summary["controlled_mode"], "close")
        self.assertEqual(summary["expected_peer_tags"], {"A": load["peer_fingerprint"](TOKEN, "8.8.4.10"),
                                                         "B": load["peer_fingerprint"](TOKEN, "8.8.4.11")})
        self.assertEqual(len({r["request_id"] for r in rows}), 6)
        self.assertTrue(all(re.fullmatch(r"[0-9a-f]{32}", r["request_id"]) for r in rows))
        self.assertEqual({token for token, _ in self.tokens}, {TOKEN})
        self.assertEqual(sorted(request_id for _, request_id in self.tokens), sorted(r["request_id"] for r in rows))

        for secret in (TOKEN, "origin.example.net", "8.8.4.", "aa11", "bb22"):
            self.assertNotIn(secret, written + text)

        self.assertIn("controlled origin, mode close", text)

    def test_a_plain_run_sends_no_token(self):
        with mock.patch.dict(os.environ, {"EGRESSLAB_BENCH_TOKEN": TOKEN}):
            self.run_main()
            self.assertNotIn("EGRESSLAB_BENCH_TOKEN", os.environ)

        summary = json.loads((self.out / "summary.json").read_text())

        self.assertEqual({token for token, _ in self.tokens}, {None})
        self.assertNotIn("expected_peer_tags", summary)
        self.assertIsNone(summary["controlled_mode"])

    def test_controlled_refusals(self):
        for token, origin, url, message in (
                ("", ORIGIN, CONTROLLED_URL, "Invalid benchmark token"),
                (TOKEN.upper(), ORIGIN, CONTROLLED_URL, "Invalid benchmark token"),
                (TOKEN[:-1], ORIGIN, CONTROLLED_URL, "Invalid benchmark token"),
                (TOKEN, "", CONTROLLED_URL, "benchmark origin must be"),
                (TOKEN, "https://other.example.net", CONTROLLED_URL, "not the approved benchmark origin"),
                (TOKEN, ORIGIN, ORIGIN + "/close/65536", "must be /close, /hold or /delay")):
            with self.subTest(message=message, url=url), self.assertRaisesRegex(SmokeFailure, message):
                self.run_controlled(token, origin, url)

            self.assertFalse(self.out.exists())

    def test_origin_cacert(self):
        ca = self.out.parent / "origin-ca.crt"
        ca.write_bytes(b"-----BEGIN CERTIFICATE-----\r\nMIIB\r\n-----END CERTIFICATE-----\r\n")

        self.run_controlled(TOKEN, ORIGIN, CONTROLLED_URL, "--origin-cacert", str(ca))

        summary = json.loads((self.out / "summary.json").read_text())
        self.assertEqual(self.cacerts, {str(ca.resolve())})
        self.assertEqual(summary["origin_cacert_sha256"], hashlib.sha256(ca.read_bytes()).hexdigest()[:16])

    def test_origin_cacert_refusals(self):
        key = self.out.parent / "with-key.pem"
        key.write_text("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
                       "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n", encoding="ascii")
        missing = self.out.parent / "missing.pem"

        for path, message in ((key, "certificates only"), (missing, "Cannot read")):
            with self.subTest(message), self.assertRaisesRegex(SmokeFailure, message):
                self.run_controlled(TOKEN, ORIGIN, CONTROLLED_URL, "--origin-cacert", str(path))

            self.assertFalse(self.out.exists())

        with self.assertRaisesRegex(SmokeFailure, "needs --controlled"):
            self.run_main("--origin-cacert", str(key))

    def test_never_overwrites_a_run(self):
        self.out.mkdir()

        with self.assertRaisesRegex(SmokeFailure, "already exists"):
            self.run_main()


if __name__ == "__main__":
    unittest.main()
