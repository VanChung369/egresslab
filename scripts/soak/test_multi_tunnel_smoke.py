import contextlib
import copy
import io
import ipaddress
import runpy
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock

SCRIPT = Path(__file__).with_name("multi-tunnel-smoke.py")
module = runpy.run_path(str(SCRIPT))
scope = module["probe"].__globals__

check_ownership = module["check_ownership"]
common_overlap = module["common_overlap"]
verify_snapshot = module["verify_snapshot"]
check_results = module["check_results"]
probe = module["probe"]
write_report = module["write_report"]
SmokeFailure = module["SmokeFailure"]


def make_holds(count):
    return [
        {
            "id": f"reservation-{i}",
            "ipv4": f"8.8.4.{10 + i}",
            "public_key_sha256": "test-key",
            "owner": {
                "profile_id": f"profile-{i}",
                "runtime_id": "runtime-a",
                "helper_epoch": "epoch-a",
                "namespace": f"namespace-{i}",
                "tunnel_generation": f"generation-{i}",
            },
        }
        for i in range(count)
    ]


def quiet(function, *args):
    with contextlib.redirect_stdout(io.StringIO()):
        return function(*args)


def make_rows(labels, rounds, result="match"):
    return [
        {"profile": label, "round": n, "result": result, "started_mono": n * 10.0, "ended_mono": n * 10.0 + 1}
        for n in range(1, rounds + 1)
        for label in labels
    ]


class OwnershipTests(unittest.TestCase):
    def test_valid_ownership(self):
        for count in (4, 8):
            holds = make_holds(count)
            self.assertEqual(quiet(check_ownership, holds),
                             [ipaddress.ip_address(hold["ipv4"]) for hold in holds])

    def test_invalid_ownership(self):
        def runtime(holds):
            holds[2]["owner"]["runtime_id"] = "runtime-b"

        def epoch(holds):
            holds[3]["owner"]["helper_epoch"] = "epoch-b"

        def field(key):
            def change(holds):
                holds[3]["owner"][key] = holds[0]["owner"][key]

            return change

        def address(holds):
            holds[3]["ipv4"] = holds[1]["ipv4"]

        def reservation(holds):
            holds[3]["id"] = holds[0]["id"]

        cases = {
            "another runtime": runtime,
            "another helper epoch": epoch,
            "shared profile": field("profile_id"),
            "shared namespace": field("namespace"),
            "shared generation": field("tunnel_generation"),
            "shared address": address,
            "shared reservation": reservation,
        }

        for count in (4, 8):
            for name, change in cases.items():
                with self.subTest(count=count, case=name):
                    holds = make_holds(count)
                    change(holds)

                    with self.assertRaises(SmokeFailure):
                        quiet(check_ownership, holds)


class OverlapTests(unittest.TestCase):
    def test_every_request_in_flight(self):
        rows = [{"started_mono": 1.0 + i / 100, "ended_mono": 2.0 + i} for i in range(8)]
        self.assertTrue(common_overlap(rows))

    def test_one_request_ended_before_the_last_started(self):
        rows = [{"started_mono": 1.0, "ended_mono": 5.0} for _ in range(7)]
        rows.append({"started_mono": 1.0, "ended_mono": 1.5})
        rows.append({"started_mono": 2.0, "ended_mono": 3.0})
        self.assertFalse(common_overlap(rows))

    def test_touching_is_not_overlap(self):
        rows = [{"started_mono": 1.0, "ended_mono": 2.0}, {"started_mono": 2.0, "ended_mono": 3.0}]
        self.assertFalse(common_overlap(rows))

    def test_no_rows(self):
        self.assertFalse(common_overlap([]))


class SnapshotTests(unittest.TestCase):
    def setUp(self):
        self.holds = make_holds(4)
        self.before = {"authority": {"id": "authority-a"}, "reservations": self.holds}
        self.owned = []

        runtime = type("Runtime", (), {"verify_owner": staticmethod(lambda *a: self.owned.append(a))})
        patcher = mock.patch.dict(scope, {"Runtime": runtime})
        patcher.start()
        self.addCleanup(patcher.stop)

    def verify(self, current):
        with mock.patch.dict(scope, {"read_holds": lambda binary: current}):
            verify_snapshot("controller", ["-runtime", "native"], self.before, self.holds)

    def test_unchanged(self):
        self.verify(copy.deepcopy(self.before))
        self.assertEqual(self.owned, [("controller", ["-runtime", "native"], *self.holds)])

    def test_double_hop_snapshot_needs_exactly_one_reservation(self):
        for holds in ([], self.holds):
            with self.subTest(count=len(holds)), self.assertRaisesRegex(SmokeFailure, "exactly one reservation"):
                verify_snapshot("controller", ["-runtime", "native"], self.before, holds, double_hop=True)
        self.assertFalse(self.owned)

    def test_changed_authority(self):
        current = copy.deepcopy(self.before)
        current["authority"]["id"] = "authority-b"

        with self.assertRaises(SmokeFailure):
            self.verify(current)

    def test_recovered_into_another_generation(self):
        for key in ("tunnel_generation", "namespace", "helper_epoch"):
            with self.subTest(key=key):
                current = copy.deepcopy(self.before)
                current["reservations"][2]["owner"][key] = "replacement"

                with self.assertRaises(SmokeFailure):
                    self.verify(current)

    def test_replaced_reservation(self):
        current = copy.deepcopy(self.before)
        current["reservations"][1]["id"] = "reservation-new"

        with self.assertRaises(SmokeFailure):
            self.verify(current)

    def test_released_hold(self):
        current = copy.deepcopy(self.before)
        del current["reservations"][3]

        with self.assertRaises(SmokeFailure):
            self.verify(current)

        self.assertEqual(self.owned, [])


class ResultTests(unittest.TestCase):
    labels = [f"T{i + 1}" for i in range(4)]

    def test_every_request_matched(self):
        self.assertEqual(check_results(make_rows(self.labels, 20), self.labels, 20), 20)

    def test_any_failure_fails(self):
        for result in ("failed", "mismatch", "unexpected-transport"):
            with self.subTest(result=result):
                rows = make_rows(self.labels, 20)
                rows[37]["result"] = result

                with self.assertRaises(SmokeFailure):
                    check_results(rows, self.labels, 20)

    def test_missing_request(self):
        rows = make_rows(self.labels, 20)
        del rows[5]

        with self.assertRaises(SmokeFailure):
            check_results(rows, self.labels, 20)

    def test_request_counted_twice(self):
        rows = make_rows(self.labels, 20)
        rows[5]["profile"] = rows[4]["profile"]

        with self.assertRaises(SmokeFailure):
            check_results(rows, self.labels, 20)

    def test_no_round_in_flight_at_once(self):
        rows = make_rows(self.labels, 3)
        for row in rows:
            if row["profile"] == "T4":
                row["started_mono"] = row["ended_mono"] + 1
                row["ended_mono"] += 2

        with self.assertRaises(SmokeFailure):
            check_results(rows, self.labels, 3)


class ProbeTests(unittest.TestCase):
    credentials = {"listen": "127.0.0.1:1080", "username": "aa11cc", "password": "bb22dd"}

    job = ("T1", credentials, "1080", ipaddress.ip_address("8.8.4.10"))

    def run_probe(self, body, port="1080", round_number=1):
        answer = (0, ["200", "127.0.0.1", port], body)

        with mock.patch.dict(scope, {"request": lambda *a: answer}):
            return probe("curl", self.job, round_number, ("https://a.example", "https://b.example"), 5,
                         threading.Barrier(1))

    def test_classification(self):
        self.assertEqual(self.run_probe("8.8.4.10")["result"], "match")
        self.assertEqual(self.run_probe("8.8.4.11")["result"], "mismatch")
        self.assertEqual(self.run_probe("8.8.4.10", port="1081")["result"], "unexpected-transport")

    def test_rounds_alternate_sources(self):
        sources = [self.run_probe("8.8.4.10", round_number=n)["source"] for n in (1, 2, 3)]
        self.assertEqual(sources, ["https://a.example", "https://b.example", "https://a.example"])

    def test_waits_for_the_whole_round(self):
        sent = threading.Event()

        def request(*args):
            sent.set()
            return 0, ["200", "127.0.0.1", "1080"], "8.8.4.10"

        barrier = threading.Barrier(2)

        with mock.patch.dict(scope, {"request": request}):
            worker = threading.Thread(target=probe, args=("curl", self.job, 1, ("https://a.example",), 5, barrier))
            worker.start()

            self.assertFalse(sent.wait(0.2))
            barrier.wait(timeout=5)
            self.assertTrue(sent.wait(5))
            worker.join(5)

    def test_report_holds_no_address_or_credentials(self):
        rows = [self.run_probe("8.8.4.10"), self.run_probe("8.8.4.11")]

        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory) / "report.csv"
            write_report(out, rows)
            text = out.read_text()

        for secret in ("8.8.4.10", "8.8.4.11", "aa11cc", "bb22dd"):
            self.assertNotIn(secret, text)

        self.assertEqual(len(text.splitlines()), 3)


class ArgumentTests(unittest.TestCase):
    def run_script(self, *args):
        return subprocess.run([sys.executable, str(SCRIPT), "--controller", "/nonexistent", "--native", *args],
                              capture_output=True, text=True, timeout=30)

    def targets(self, count):
        return [arg for i in range(count) for arg in ("--target", f"profile-{i}", f"endpoint-{i}")]

    def test_target_count_must_match_slots(self):
        result = self.run_script("--slots", "4", *self.targets(3))
        self.assertEqual(result.returncode, 1)
        self.assertIn("Wrong target count", result.stderr)

    def test_targets_must_be_distinct(self):
        args = self.targets(4)
        args[-1] = args[2]
        result = self.run_script("--slots", "4", *args)
        self.assertEqual(result.returncode, 1)
        self.assertIn("must be distinct", result.stderr)

    def test_only_four_or_eight(self):
        result = self.run_script("--slots", "2", *self.targets(2))
        self.assertEqual(result.returncode, 2)


if __name__ == "__main__":
    unittest.main()
