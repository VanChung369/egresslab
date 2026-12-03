import contextlib
import copy
import csv
import io
import json
import runpy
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
SAMPLE = "1,51200,40,12,2,0,4242:9000\n"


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

    def tearDown(self):
        self.dir.cleanup()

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
                return test.samples.pop(0) if len(test.samples) > 1 else test.samples[0]

            @staticmethod
            def verify_owner(binary, options, *holds):
                test.assertEqual(options, ["-runtime", "wsl", "-wsl-distro", "Ubuntu-22.04"])
                test.owner_checks += 1

        return FakeRuntime

    def controller(self, binary, *args):
        self.assertEqual(args[0], "endpoint-credentials")
        return dict(CREDENTIALS[args[1]], **self.credential_changes.get(args[1], {}))

    def read_holds(self, binary):
        return copy.deepcopy(self.journal)

    def run_main(self, *extra, hours="0.1", sample=True):
        argv = ["dual-tunnel-soak.py", "--controller", "lab", "--wsl-distro", "Ubuntu-22.04",
                "--target", "profile-0", "proxy_a", "--target", "profile-1", "proxy_b",
                "--hours", hours, "--interval", "120", "--out", str(self.out), *extra]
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
                                        "probe": probe, "Runtime": runtime, "time": Clock}), \
                mock.patch.dict(multi_scope, {"read_holds": self.read_holds, "Runtime": runtime}), \
                mock.patch.object(scope["shutil"], "which", return_value="/usr/bin/curl"), \
                contextlib.redirect_stdout(io.StringIO()) as stdout:
            try:
                module["main"]()
            finally:
                self.stdout = stdout.getvalue()

        return self.stdout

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
        self.assertIn("PASS: 3 rounds, 6 requests", text)
        # Holds read once at the start, then every round.
        self.assertEqual(self.owner_checks, 1 + 3)

        for secret in ("aa11", "bb22", "cc33", "dd44", "8.8.4.", "127.0.0.1"):
            self.assertNotIn(secret, self.written() + text)

    def test_the_schedule_is_fixed_and_samples_come_between_rounds(self):
        self.run_main()

        start = self.round_starts[0]
        self.assertEqual([t - start for t in self.round_starts], [0, 120, 240])
        self.assertEqual([round(t - start) for t in self.sample_times], [0, 60, 120, 180, 240, 241])
        self.assertEqual(self.summary()["samples"], 6)

        with open(self.out / "samples.csv") as f:
            samples = list(csv.DictReader(f))
        self.assertEqual((samples[0]["helper_rss_kb"], samples[0]["helper_identity"]), ("51200", "4242:9000"))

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
        self.samples = ["1,51200,40,12,2,0,none\n"]

        with self.assertRaisesRegex(SmokeFailure, "Helper process identity unreadable"):
            self.run_main()

        self.assertEqual(self.summary()["completed_rounds"], 0)

    def test_a_new_helper_process_stops_the_run(self):
        self.samples = [SAMPLE, SAMPLE, "1,51200,40,12,2,0,4300:9100\n"]

        with self.assertRaisesRegex(SmokeFailure, "Helper process identity changed"):
            self.run_main()

        self.assertEqual(self.summary()["helper_identity"], "changed")
        self.assertFalse(self.summary()["pass"])

    def test_a_stopped_helper_or_a_lab_change_stops_the_run(self):
        for later, message in (("0,0,0,0,2,0,none\n", "Helper not running"),
                               ("1,51200,40,12,3,0,4242:9000\n", "Lab namespace count changed")):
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
                 (["--sample-every", "5"], "Invalid sample interval"))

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


class SampleTest(unittest.TestCase):
    def test_parse(self):
        self.assertEqual(parse_sample(SAMPLE)["helper_identity"], "4242:9000")
        self.assertEqual(parse_sample(SAMPLE)["helper_fds"], 40)

        for bad in ("", "1,2,3", "1,51200,40,12,2,x,4242:9000", "1,51200,40,12,2,0,4242:9000,extra"):
            with self.subTest(bad), self.assertRaisesRegex(SmokeFailure, "Unexpected resource sample"):
                parse_sample(bad)


if __name__ == "__main__":
    unittest.main()
