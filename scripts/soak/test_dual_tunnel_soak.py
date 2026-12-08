import contextlib
import copy
import csv
import io
import json
import os
import runpy
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

module = runpy.run_path(str(Path(__file__).with_name("dual-tunnel-soak.py")))
scope = module["main"].__globals__
multi_scope = module["verify_snapshot"].__globals__
SmokeFailure = module["SmokeFailure"]
parse_sample = module["parse_sample"]
read_endpoint = module["read_endpoint"]

HOLDS = [
    {
        "id": f"reservation-{i}",
        "ipv4": f"8.8.4.{10 + i}",
        "public_key_sha256": "test-key",
        "owner": {"profile_id": f"profile-{i}", "runtime_id": "runtime-a", "helper_epoch": "epoch-a",
                  "namespace": f"egresslab-lab-{i:016x}", "tunnel_generation": f"generation-{i}"},
    }
    for i in range(2)
]
CREDENTIALS = {
    "proxy_a": {"endpoint_id": "proxy_a", "protocol": "socks5", "listen": "127.0.0.1:1082", "username": "aa11",
                "password": "bb22"},
    "proxy_b": {"endpoint_id": "proxy_b", "protocol": "socks5", "listen": "127.0.0.1:1083", "username": "cc33",
                "password": "dd44"},
}
SAMPLE = "1,51200,40,12,2,0,2,4242:9000\n"


class FakeTime:
    def __init__(self):
        self.t = 1000.0
        # The wall clock is the monotonic one plus this; a host that sleeps moves only the wall clock.
        self.wall_offset = 1.7e9

    def monotonic(self):
        return self.t

    def sleep(self, seconds):
        self.t += seconds


class SoakTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.out = Path(self.dir.name) / "soak"
        self.clock = FakeTime()
        self.journal = {"authority": "a", "reservations": copy.deepcopy(HOLDS)}
        self.results = {}          # (label, round) -> result
        self.round_starts = []
        self.samples = []          # sample outputs in order; the last repeats
        self.sample_times = []
        self.owner_checks = 0
        self.on_round = {}         # round -> function run when that round starts
        self.round_seconds = 1.0
        self.credential_changes = {}
        self.on_sample = None      # run before each sample, with the seconds since the first round
        self.endpoints = None      # endpoint samples in order; the last repeats

    def probe(self, curl, job, n, sources, timeout, barrier):
        label, credentials, port, expected = job
        return {"profile": label, "round": n, "source": sources[0], "result": self.results.get((label, n), "match"),
                "started": "s", "ended": "e", "started_mono": self.clock.t, "ended_mono": self.clock.t + 0.5,
                "seconds": 0.5, "curl_exit": 0}

    def fake_runtime(self):
        test = self

        class FakeRuntime:
            controller_options = module["Runtime"].controller_options

            def __init__(self, args):
                test.runtime_args = args

            def run(self, *command):
                test.assertEqual(command[1:], ("/root/wsl-root.sh", "soak-sample"))
                test.sample_times.append(test.clock.t)
                if test.on_sample is not None:
                    test.on_sample(test.clock.t - (test.round_starts[0] if test.round_starts else test.clock.t))
                return test.samples.pop(0) if len(test.samples) > 1 else test.samples[0]

            @staticmethod
            def verify_owner(binary, options, *holds):
                test.assertEqual(options, ["-runtime", "wsl", "-wsl-distro", "Ubuntu-22.04"])
                test.owner_checks += 1
                hold = holds[0]
                owner = hold["owner"]
                return ({"authorization_configured": True, "runtime_id": owner["runtime_id"],
                         "helper_id": owner["helper_epoch"], "public_key_sha256": hold["public_key_sha256"],
                         "interface": 6},
                        [dict(owner, state="tunnel_configured", topology="double_hop")])

        return FakeRuntime

    def controller(self, binary, *args):
        self.assertEqual(args[0], "endpoint-credentials")
        return dict(CREDENTIALS[args[1]], **self.credential_changes.get(args[1], {}))

    def read_holds(self, binary):
        return copy.deepcopy(self.journal)

    def run_main(self, *extra, hours="0.1", sample=True, single=False):
        argv = ["dual-tunnel-soak.py", "--controller", "lab", "--wsl-distro", "Ubuntu-22.04",
                "--target", "profile-0", "proxy_a",
                "--hours", hours, "--interval", "120", "--out", str(self.out), *extra]
        argv += ["--single-double-hop"] if single else ["--target", "profile-1", "proxy_b"]
        if sample:
            argv += ["--root-script", "/root/wsl-root.sh"]
            self.samples = self.samples or [SAMPLE]

        clock = self.clock
        test = self

        class Clock:
            @staticmethod
            def monotonic():
                return clock.monotonic()

            @staticmethod
            def sleep(seconds):
                clock.sleep(seconds)

            @staticmethod
            def time():
                return clock.t + clock.wall_offset

        runtime = self.fake_runtime()

        def endpoint_sample(pids):
            test.assertEqual(pids, [111, 222])
            item = test.endpoints.pop(0) if len(test.endpoints) > 1 else test.endpoints[0]
            if isinstance(item, Exception):
                raise item
            return item

        def probe(curl, job, n, sources, timeout, barrier):
            if job[0] == "A":
                test.round_starts.append(clock.t)
                if n in test.on_round:
                    test.on_round[n]()
                row = test.probe(curl, job, n, sources, timeout, barrier)
                # Each round takes a second, so a schedule counted from each round's end would drift.
                clock.t += test.round_seconds
                return row
            return test.probe(curl, job, n, sources, timeout, barrier)

        with mock.patch.object(sys, "argv", argv), \
                mock.patch.dict(scope, {"read_holds": self.read_holds, "controller": self.controller,
                                        "probe": probe, "Runtime": runtime, "time": Clock,
                                        "endpoint_sample": endpoint_sample}), \
                mock.patch.dict(multi_scope, {"read_holds": self.read_holds, "Runtime": runtime}), \
                mock.patch.object(scope["shutil"], "which", return_value="/usr/bin/curl"), \
                contextlib.redirect_stdout(io.StringIO()) as stdout:
            try:
                module["main"]()
            finally:
                self.stdout = stdout.getvalue()

        return self.stdout

    def test_single_double_hop_soak_keeps_one_target(self):
        self.run_main(single=True)
        summary = self.summary()
        self.assertEqual(summary["workload_kind"], "single-double-hop")
        self.assertEqual((summary["planned_requests"], summary["requests"]), (3, 3))
        self.assertEqual(list(summary["counts"]), ["A"])
        self.assertEqual(self.owner_checks, 5)
        self.assertTrue(summary["pass"])

    def test_shared_controller_pid_is_sampled_once_and_checked_for_restarts(self):
        reads = [{"rss_kb": 120, "fds": 9, "threads": 3, "identity": "111:123"},
                 {"rss_kb": 122, "fds": 9, "threads": 3, "identity": "111:124"}]
        with mock.patch.dict(scope, {"read_endpoint": mock.Mock(side_effect=reads)}) as env:
            with self.assertRaisesRegex(SmokeFailure, "Controller process changed"):
                self.run_main("--controller-pid", "111")
            self.assertEqual(env["read_endpoint"].call_args_list, [
                mock.call(111, executable="egresslab-controller"),
                mock.call(111, executable="egresslab-controller"),
            ])
        with (self.out / "samples.csv").open() as f:
            samples = list(csv.DictReader(f))
        self.assertEqual([sample["controller_rss_kb"] for sample in samples], ["120", "122"])
        self.assertTrue(all(not sample["endpoint_a_rss_kb"] and not sample["endpoint_b_rss_kb"] for sample in samples))

    def summary(self):
        return json.loads((self.out / "summary.json").read_text())

    def rows(self):
        with open(self.out / "requests.csv") as f:
            return list(csv.DictReader(f))

    def written(self):
        return "".join((self.out / name).read_text() for name in ("requests.csv", "samples.csv", "summary.json"))

    def test_a_passing_soak(self):
        text = self.run_main()

        s = self.summary()
        self.assertTrue(s["pass"])
        self.assertEqual((s["planned_rounds"], s["completed_rounds"], s["planned_requests"], s["requests"]),
                         (3, 3, 6, 6))
        self.assertEqual(s["counts"]["A"]["match"], 3)
        self.assertEqual(s["exit_reason"], "completed")
        self.assertEqual(s["helper_identity"], "stable")
        self.assertEqual(len(self.rows()), 6)
        self.assertIn("PASS: 3 rounds, 6 requests over 0.10 h", text)
        self.assertEqual((s["duration_seconds"], s["elapsed_seconds"], s["wall_elapsed_seconds"]), (360, 360, 360))
        self.assertIsNone(s["endpoint_identity"])
        # Holds read once at the start, then every round, then once the duration is over.
        self.assertEqual(self.owner_checks, 1 + 3 + 1)

        for secret in ("aa11", "bb22", "cc33", "dd44", "8.8.4.", "127.0.0.1"):
            self.assertNotIn(secret, self.written() + text)

    def test_the_schedule_is_fixed_and_samples_come_between_rounds(self):
        self.run_main()

        start = self.round_starts[0]
        self.assertEqual([t - start for t in self.round_starts], [0, 120, 240])
        # The last round ends at 241 s; the run goes on, sampling, to its 360 s.
        self.assertEqual([round(t - start) for t in self.sample_times], [0, 60, 120, 180, 240, 300, 360])
        self.assertEqual(self.summary()["samples"], 7)

        with open(self.out / "samples.csv") as f:
            samples = list(csv.DictReader(f))
        self.assertEqual((samples[0]["helper_rss_kb"], samples[0]["underlay_tables"], samples[0]["helper_identity"]),
                         ("51200", "2", "4242:9000"))
        self.assertEqual(samples[0]["endpoint_a_rss_kb"], "")

    def test_a_duration_between_samples_ends_with_its_own_sample(self):
        self.run_main(hours="0.034")

        start = self.round_starts[0]
        self.assertEqual([round(t - start, 1) for t in self.sample_times], [0, 60, 120, 122.4])
        self.assertEqual((self.summary()["elapsed_seconds"], self.summary()["pass"]), (122.4, True))

    def test_without_samples_the_run_still_lasts_its_duration(self):
        self.run_main(sample=False)

        s = self.summary()
        self.assertTrue(s["pass"])
        self.assertEqual((s["elapsed_seconds"], s["samples"]), (360, 0))
        self.assertEqual(self.owner_checks, 1 + 3 + 1)

    def test_the_end_is_checked_like_a_round(self):
        def stop(elapsed):
            if elapsed >= 300:
                (self.out / "STOP").write_text("")

        def sleep(elapsed):
            if elapsed == 300:
                self.clock.wall_offset += 7200

        # Windows: the monotonic clock goes on while the host sleeps, so the wall clock stays with it.
        def windows_sleep(elapsed):
            if elapsed == 300:
                self.clock.t += 7200

        def authority(elapsed):
            if elapsed >= 300:
                self.journal["authority"] = "b"

        def lab(elapsed):
            if elapsed >= 300:
                self.samples = ["1,51200,40,12,2,0,3,4242:9000\n"]

        for hook, error, message in ((stop, module["Stopped"], "Stopped by"),
                                     (sleep, SmokeFailure, "At the end: the wall clock is 7200 s off the schedule"),
                                     (windows_sleep, SmokeFailure, "The end came 7140 s late"),
                                     (authority, SmokeFailure, "Reservation authority changed"),
                                     (lab, SmokeFailure, "Underlay table count changed")):
            with self.subTest(message):
                self.setUp()
                self.on_sample = hook

                with self.assertRaisesRegex(error, message):
                    self.run_main()

                s = self.summary()
                self.assertEqual((s["completed_rounds"], s["pass"], s["elapsed_seconds"]), (3, False, None))
                if hook is sleep:
                    self.assertEqual(s["max_wall_drift_seconds"], 7200)

    def test_a_run_that_ends_before_its_duration_is_no_pass(self):
        class Short(module["Soak"]):
            def run(self, planned_rounds):
                super().run(planned_rounds)
                self.report.summary["elapsed_seconds"] = 359.0

        with mock.patch.dict(scope, {"Soak": Short}), \
                self.assertRaisesRegex(SmokeFailure, "The run ended before its duration"):
            self.run_main()

        self.assertFalse(self.summary()["pass"])

    def test_endpoint_samples(self):
        def endpoint(a, b):
            return {"endpoint_a_rss_kb": 20480, "endpoint_a_fds": 9, "endpoint_a_threads": 11, "endpoint_a_identity": a,
                    "endpoint_b_rss_kb": 19000, "endpoint_b_fds": 8, "endpoint_b_threads": 10, "endpoint_b_identity": b}

        self.endpoints = [endpoint("111:s1", "222:s2")]
        self.run_main("--endpoint-pid", "111", "--endpoint-pid", "222")

        self.assertEqual(self.summary()["endpoint_identity"], "stable")
        with open(self.out / "samples.csv") as f:
            first = next(csv.DictReader(f))
        self.assertEqual((first["endpoint_a_rss_kb"], first["endpoint_b_identity"]), ("20480", "222:s2"))

        for later, error in ((endpoint("111:s1", "222:s9"), "Endpoint B process changed"),
                             (SmokeFailure("Endpoint process 111 is gone"), "Endpoint process 111 is gone")):
            with self.subTest(error):
                self.setUp()
                self.endpoints = [endpoint("111:s1", "222:s2"), endpoint("111:s1", "222:s2"), later]

                with self.assertRaisesRegex(SmokeFailure, error):
                    self.run_main("--endpoint-pid", "111", "--endpoint-pid", "222")

                self.assertFalse(self.summary()["pass"])
        self.assertEqual(self.summary()["endpoint_identity"], "stable")

    def test_4_1_hours_is_123_rounds(self):
        with mock.patch.dict(scope, {"Soak": mock.Mock()}), \
                self.assertRaisesRegex(SmokeFailure, "Not every round completed"):
            self.run_main(hours="4.1", sample=False)

        self.assertEqual(self.summary()["planned_rounds"], 123)

    def test_a_failure_before_the_rounds_still_writes_the_summary(self):
        self.journal["reservations"][1]["owner"]["helper_epoch"] = "epoch-b"

        with self.assertRaisesRegex(SmokeFailure, "Invalid multi-tunnel ownership"):
            self.run_main()

        s = self.summary()
        self.assertEqual((s["pass"], s["completed_rounds"], s["exit_reason"]),
                         (False, 0, "Invalid multi-tunnel ownership"))

    def test_an_output_directory_in_use_is_refused(self):
        self.out.mkdir()
        (self.out / "summary.json").write_text('{"pass": true}')

        with self.assertRaisesRegex(SmokeFailure, "The output directory is not empty"):
            self.run_main()

        self.assertEqual(self.summary(), {"pass": True})
        self.assertEqual(self.round_starts, [])

    def test_24_hours_is_720_rounds_and_a_short_run_is_no_pass(self):
        # A schedule that returns without running its rounds.
        with mock.patch.dict(scope, {"Soak": mock.Mock()}), \
                self.assertRaisesRegex(SmokeFailure, "Not every round completed"):
            self.run_main(hours="24", sample=False)

        s = self.summary()
        self.assertEqual((s["planned_rounds"], s["planned_requests"], s["completed_rounds"], s["pass"]),
                         (720, 1440, 0, False))

    def test_a_wrong_address_stops_at_once(self):
        self.results[("B", 2)] = "mismatch"

        with self.assertRaisesRegex(SmokeFailure, "Isolation validation failed in round 2"):
            self.run_main()

        s = self.summary()
        self.assertFalse(s["pass"])
        self.assertEqual((s["completed_rounds"], s["violations"]), (2, 1))
        self.assertEqual(s["exit_reason"], "Isolation validation failed in round 2")
        self.assertEqual(len(self.rows()), 4)

    def test_a_wrong_transport_stops_at_once(self):
        self.results[("A", 1)] = "unexpected-transport"

        with self.assertRaisesRegex(SmokeFailure, "Isolation validation failed in round 1"):
            self.run_main()

        self.assertEqual(self.summary()["completed_rounds"], 1)

    def test_a_lost_reservation_stops_at_once(self):
        def lose():
            self.journal["reservations"] = self.journal["reservations"][:1]

        self.on_round[2] = lose

        with self.assertRaisesRegex(SmokeFailure, "Expected exactly one reservation for profile-1"):
            self.run_main()

        self.assertEqual(self.summary()["completed_rounds"], 2)

    def test_a_changed_journal_or_generation_stops_at_once(self):
        def authority():
            self.journal["authority"] = "b"

        def generation():
            self.journal["reservations"][0]["owner"]["tunnel_generation"] = "generation-9"

        for change, message in ((authority, "Reservation authority changed"),
                                (generation, "Reservation changed during validation")):
            with self.subTest(message):
                self.setUp()
                self.on_round[1] = change

                with self.assertRaisesRegex(SmokeFailure, message):
                    self.run_main()

                self.assertFalse(self.summary()["pass"])
                self.assertEqual(self.summary()["exit_reason"], message)

    def test_changed_credentials_stop_at_once(self):
        self.on_round[2] = lambda: self.credential_changes.update(proxy_b={"password": "ee55"})

        with self.assertRaisesRegex(SmokeFailure, "Endpoint credentials changed"):
            self.run_main()

        self.assertEqual(self.summary()["completed_rounds"], 2)
        self.assertNotIn("ee55", self.written())

    def test_failed_requests_up_to_the_limit(self):
        self.results[("A", 2)] = "failed"

        with self.assertRaisesRegex(SmokeFailure, "1 failed requests, more than 0"):
            self.run_main()

        self.setUp()
        self.results[("A", 2)] = "failed"
        self.run_main("--max-failed", "1")
        self.assertTrue(self.summary()["pass"])
        self.assertEqual(self.summary()["failed"], 1)

    def test_one_profile_failing_twice_in_a_row_stops_the_run(self):
        self.results[("B", 1)] = "failed"
        self.results[("B", 2)] = "failed"

        with self.assertRaisesRegex(SmokeFailure, "B failed 2 rounds in a row"):
            self.run_main("--max-failed", "5")

        self.setUp()
        self.results[("B", 1)] = "failed"
        self.results[("B", 3)] = "failed"
        self.run_main("--max-failed", "5")
        self.assertTrue(self.summary()["pass"])

    def test_a_profile_never_matched_is_no_pass(self):
        self.results[("B", 1)] = "failed"

        with self.assertRaisesRegex(SmokeFailure, "No match for B"):
            self.run_main("--max-failed", "1", hours="0.034")

        self.assertEqual((self.summary()["completed_rounds"], self.summary()["pass"]), (1, False))

    def test_a_host_that_slept_stops_the_run(self):
        def sleep_two_hours():
            self.clock.wall_offset += 7200

        self.on_round[2] = sleep_two_hours

        with self.assertRaisesRegex(SmokeFailure, "Round 3: the wall clock is 7200 s off the schedule"):
            self.run_main()

        self.assertEqual(self.summary()["completed_rounds"], 2)

    def test_an_unreadable_helper_identity_stops_the_run(self):
        self.samples = ["1,51200,40,12,2,0,2,none\n"]

        with self.assertRaisesRegex(SmokeFailure, "Helper process identity unreadable"):
            self.run_main()

        self.assertEqual(self.summary()["completed_rounds"], 0)

    def test_a_new_helper_process_stops_the_run(self):
        self.samples = [SAMPLE, SAMPLE, "1,51200,40,12,2,0,2,4300:9100\n"]

        with self.assertRaisesRegex(SmokeFailure, "Helper process identity changed"):
            self.run_main()

        self.assertEqual(self.summary()["helper_identity"], "changed")
        self.assertFalse(self.summary()["pass"])

    def test_a_stopped_helper_or_a_lab_change_stops_the_run(self):
        for later, message in (("0,0,0,0,2,0,2,none\n", "Helper not running"),
                               ("2,0,0,0,2,0,2,multiple\n", "2 helpers running"),
                               ("1,51200,40,12,3,0,2,4242:9000\n", "Lab namespace count changed"),
                               ("1,51200,40,12,2,0,1,4242:9000\n", "Underlay table count changed")):
            with self.subTest(message):
                self.setUp()
                self.samples = [SAMPLE, later]

                with self.assertRaisesRegex(SmokeFailure, message):
                    self.run_main()

                self.assertEqual(self.summary()["exit_reason"], message)

    def test_a_late_round_fails(self):
        def stall():
            self.clock.t += 250

        self.on_round[1] = stall

        with self.assertRaisesRegex(SmokeFailure, "Round 2 started 131 s late"):
            self.run_main(sample=False)

    def test_the_stop_file_ends_the_run_with_a_summary(self):
        self.on_round[2] = lambda: (self.out / "STOP").write_text("")

        with self.assertRaisesRegex(module["Stopped"], "Stopped by"):
            self.run_main()

        s = self.summary()
        self.assertFalse(s["pass"])
        self.assertEqual(s["completed_rounds"], 2)
        self.assertTrue(s["exit_reason"].startswith("Stopped by"))

    def test_an_interrupt_still_writes_the_summary(self):
        def interrupt():
            raise KeyboardInterrupt

        self.on_round[2] = interrupt

        with self.assertRaises(KeyboardInterrupt):
            self.run_main()

        self.assertEqual((self.summary()["exit_reason"], self.summary()["pass"]), ("Interrupted", False))

    def test_argument_checks(self):
        cases = ((["--hours", "0"], "Invalid hours"), (["--interval", "5"], "Invalid interval"),
                 (["--timeout", "120"], "Invalid timeout"), (["--max-failed", "-1"], "Invalid failed request"),
                 (["--sample-every", "5"], "Invalid sample interval"),
                 (["--endpoint-pid", "111"], "--endpoint-pid needs"),
                 (["--endpoint-pid", "111", "--endpoint-pid", "111"], "--endpoint-pid needs"),
                 (["--endpoint-pid", "0", "--endpoint-pid", "111"], "--endpoint-pid needs"))

        for extra, message in cases:
            with self.subTest(message), self.assertRaises(SystemExit), \
                    contextlib.redirect_stderr(io.StringIO()) as err:
                self.run_main(*extra)
            self.assertIn(message, err.getvalue())

        argv = ["dual-tunnel-soak.py", "--controller", "lab", "--native", "--target", "profile-0", "proxy_a"]
        with mock.patch.object(sys, "argv", argv), self.assertRaises(SystemExit), \
                contextlib.redirect_stderr(io.StringIO()) as err:
            module["main"]()
        self.assertIn("Exactly two --target", err.getvalue())


    def test_endpoint_pids_need_the_root_script(self):
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()) as err:
            self.run_main("--endpoint-pid", "111", "--endpoint-pid", "222", sample=False)
        self.assertIn("--endpoint-pid needs --root-script", err.getvalue())


class SampleTest(unittest.TestCase):
    def test_parse(self):
        self.assertEqual(parse_sample(SAMPLE)["helper_identity"], "4242:9000")
        self.assertEqual((parse_sample(SAMPLE)["helper_fds"], parse_sample(SAMPLE)["underlay_tables"]), (40, 2))

        for bad in ("", "1,2,3", "1,51200,40,12,2,x,2,4242:9000", "1,51200,40,12,2,0,4242:9000",
                    "1,51200,40,12,2,0,2,4242:9000,extra", "1,51200,40,12,2,0,unreadable,4242:9000"):
            with self.subTest(bad), self.assertRaisesRegex(SmokeFailure, "Unexpected resource sample"):
                parse_sample(bad)


def done(stdout, code=0):
    return subprocess.CompletedProcess([], code, stdout, "")


class EndpointTest(unittest.TestCase):
    def read(self, platform, outputs, pid=4242, **kwargs):
        calls = []

        def command(*args):
            calls.append(args)
            return outputs[len(calls) - 1]

        with mock.patch.dict(read_endpoint.__globals__, {"host_command": command}):
            return read_endpoint(pid, platform, **kwargs), calls

    def test_desktop_controller_requires_the_sidecar_executable(self):
        desktop = {"executable": "egresslab-controller"}
        sample, _ = self.read("win32", [done("egresslab-controller,10240,151,12,134089407531234567\r\n")], **desktop)
        self.assertEqual(sample["fds"], 151)
        with self.assertRaisesRegex(SmokeFailure, "is not egresslab-controller"):
            self.read("win32", [done("egresslab-controller-lab,10240,151,12,134089407531234567\r\n")], **desktop)

    def test_macos(self):
        ps = done("  20480 Wed Dec  3 09:05:53 2026     /Users/x/bin/egresslab-controller-lab\n")
        threads = done("STAT\nS\nS\nS\n")
        lsof = done("p4242\nfcwd\nftxt\nf0\nf1\nf2\nf7\n")
        sample, calls = self.read("darwin", [ps, threads, lsof])

        self.assertEqual(sample, {"rss_kb": 20480, "fds": 4, "threads": 3, "identity": "4242:Wed-Dec-3-09:05:53-2026"})
        self.assertEqual(calls[0], ("ps", "-o", "rss=,lstart=,comm=", "-p", "4242"))

        for outputs, message in (([done("", 1)], "Endpoint process 4242 is gone"),
                                 ([done("  20480 Wed Dec  3 09:05:53 2026 /usr/bin/python3\n"), threads, lsof],
                                  "is not egresslab-controller-lab"),
                                 ([ps, threads, done("", 1)], "Endpoint process 4242 is gone")):
            with self.subTest(message), self.assertRaisesRegex(SmokeFailure, message):
                self.read("darwin", outputs)

    def test_windows(self):
        sample, calls = self.read("win32", [done("egresslab-controller-lab,10240,151,12,134089407531234567\r\n")])

        self.assertEqual(sample, {"rss_kb": 10240, "fds": 151, "threads": 12, "identity": "4242:134089407531234567"})
        self.assertEqual(calls[0][:4], ("powershell.exe", "-NoProfile", "-NonInteractive", "-Command"))
        self.assertIn("Get-Process -Id 4242 ", calls[0][4])

        for outputs, message in (([done("", 1)], "is gone"), ([done("egresslab-controller-lab,1,2,3,4\r\n", 1)], "is gone"),
                                 ([done("python,1,2,3,4\r\n")], "is not egresslab"),
                                 ([done("egresslab-controller-lab,,2,3,4\r\n")], "unreadable sample")):
            with self.subTest(message), self.assertRaisesRegex(SmokeFailure, message):
                self.read("win32", outputs)

    def test_linux(self):
        with tempfile.TemporaryDirectory() as proc:
            d = Path(proc) / "4242"
            (d / "fd").mkdir(parents=True)
            for n in range(5):
                (d / "fd" / str(n)).write_text("")
            try:
                os.symlink("/usr/local/bin/egresslab-controller-lab", d / "exe")
            except OSError:
                self.skipTest("this account cannot create symbolic links (Windows without the privilege)")
            (d / "status").write_text("Name:\tegresslab-contr\nVmRSS:\t   18000 kB\nThreads:\t9\n")
            (d / "stat").write_text("4242 (egresslab-contr) S 1 4242 4242 0 -1 4194560 " + " ".join(["0"] * 12) +
                                    " 51088234 0 0\n")

            self.assertEqual(read_endpoint(4242, "linux", proc),
                             {"rss_kb": 18000, "fds": 5, "threads": 9, "identity": "4242:51088234"})

            with self.assertRaisesRegex(SmokeFailure, "Endpoint process 4243 is gone"):
                read_endpoint(4243, "linux", proc)

    def test_both_endpoints_in_one_sample(self):
        sample = module["endpoint_sample"]([1, 2], read=lambda pid: {"rss_kb": pid, "fds": 0, "threads": 0,
                                                                     "identity": f"{pid}:x"})

        self.assertEqual((sample["endpoint_a_rss_kb"], sample["endpoint_b_identity"]), (1, "2:x"))
        self.assertEqual(set(sample), set(module["ENDPOINT_FIELDS"]))


if __name__ == "__main__":
    unittest.main()
