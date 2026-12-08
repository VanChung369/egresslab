import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("route-kernel-acceptance.py")
SPEC = importlib.util.spec_from_file_location("route_kernel_acceptance", SCRIPT)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class KernelAcceptanceTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)

    def create_run(self, number=1, *, skip=None, missing=None, exit_code=0,
                   before="", after="", events=(), package_status="pass", elapsed=1.5):
        prefix = self.directory / f"run-{number:03d}"
        prefix.with_suffix(".exit").write_text(str(exit_code), encoding="utf-8")
        prefix.with_suffix(".netns-before").write_text(before, encoding="utf-8")
        prefix.with_suffix(".netns-after").write_text(after, encoding="utf-8")
        prefix.with_suffix(".stderr").write_text("", encoding="utf-8")
        test_events = [
            {"Action": "skip" if name == skip else "pass", "Test": name, "Elapsed": elapsed}
            for name in sorted(MODULE.REQUIRED_TESTS) if name != missing
        ]
        test_events.extend(events)
        if package_status:
            test_events.append({"Action": package_status})
        prefix.with_suffix(".jsonl").write_text(
            "".join(json.dumps({"Package": "egresslab-kernel", **event}) + "\n"
                    for event in test_events),
            encoding="utf-8",
        )
        return prefix

    def test_successful_runs_and_subtest_timings(self):
        subtest = "TestManagedRouteRealKernel/route"
        self.create_run(events=({"Action": "pass", "Test": subtest, "Elapsed": 0.25},))
        self.create_run(2, events=({"Action": "pass", "Test": subtest, "Elapsed": 0.75},))
        report = MODULE.analyze(self.directory, 2)
        self.assertTrue(report["passed"])
        self.assertEqual(report["statuses"], {"pass": 2, "fail": 0})
        self.assertEqual(report["timings_seconds"][subtest], {
            "samples": 2, "p50": 0.25, "p95": 0.75, "p99": 0.75, "max": 0.75,
        })

    def test_failed_attempt_is_retained_despite_subsequent_pass(self):
        self.create_run(exit_code=2)
        self.create_run(2)
        report = MODULE.analyze(self.directory, 2)
        self.assertFalse(report["passed"])
        self.assertEqual(report["statuses"], {"pass": 1, "fail": 1})
        self.assertIn("test exit code: 2", report["runs"][0]["errors"])

    def test_missing_and_unexpected_attempts_are_distinct(self):
        self.create_run()
        (self.directory / "run-003.netns-before").write_text("leftover\n", encoding="utf-8")
        report = MODULE.analyze(self.directory, 2)
        self.assertFalse(report["passed"])
        self.assertEqual(report["missing_runs"], ["run-002"])
        self.assertEqual(report["unexpected_runs"], ["run-003"])
        self.assertEqual(report["runs_observed"], 2)
        self.assertIn("namespace inventory before is not empty", report["runs"][1]["errors"])

    def test_required_test_skip_and_missing_fail_acceptance(self):
        skip, missing = sorted(MODULE.REQUIRED_TESTS)[:2]
        self.create_run(skip=skip, missing=missing)
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertIn(f"{skip}: skip", report["runs"][0]["errors"])
        self.assertIn(f"missing required test: {missing}", report["runs"][0]["errors"])
        self.assertNotIn(skip, report["timings_seconds"])

    def test_failed_skipped_and_unfinished_subtests(self):
        test = "TestManagedRouteRealKernel"
        self.create_run(events=(
            {"Action": "fail", "Test": f"{test}/failed"},
            {"Action": "skip", "Test": f"{test}/skipped"},
            {"Action": "run", "Test": f"{test}/unfinished"},
        ))
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        for error in (f"{test}/failed: fail", f"{test}/skipped: skip",
                      f"missing terminal event: {test}/unfinished"):
            self.assertIn(error, report["runs"][0]["errors"])

    def test_namespace_inventories_must_exist_and_be_empty(self):
        prefix = self.create_run(before="stray-before\n", after="stray-after (id: 2)\n")
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertEqual(report["runs"][0]["namespace_inventory"],
                         {"before": ["stray-before"], "after": ["stray-after (id: 2)"]})
        prefix.with_suffix(".netns-after").unlink()
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertTrue(any("run-001.netns-after:" in error for error in report["runs"][0]["errors"]))

    def test_partial_inventory_cannot_count_as_complete(self):
        prefix = self.create_run()
        prefix.with_suffix(".netns-before.partial").write_text("", encoding="utf-8")
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertIn("namespace inventory before collection did not complete",
                      report["runs"][0]["errors"])

    def test_required_route_subtest_cannot_be_omitted(self):
        name = "TestManagedRouteRealKernel/restricted_entry_worker"
        self.create_run(missing=name)
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertIn(f"missing required test: {name}", report["runs"][0]["errors"])

    def test_race_warning_from_test_events_or_stderr(self):
        prefix = self.create_run(events=({"Action": "output", "Output": "WARNING: DATA RACE\n"},))
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertIn("race detector reported a race", report["runs"][0]["errors"])
        prefix = self.create_run()
        prefix.with_suffix(".stderr").write_text("WARNING: DATA RACE\n", encoding="utf-8")
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertIn("race detector reported a race", report["runs"][0]["errors"])

    def test_corrupt_log_duplicate_terminal_events_and_wrong_packages(self):
        name = sorted(MODULE.REQUIRED_TESTS)[0]
        prefix = self.create_run(events=(
            {"Action": "pass", "Test": name},
            {"Action": "pass", "Package": "other"},
            {"Action": "output", "Package": None},
            {"Action": "pass"},
            {"Action": "output", "Output": "late output"},
        ))
        line_count = len(prefix.with_suffix(".jsonl").read_text(encoding="utf-8").splitlines())
        with prefix.with_suffix(".jsonl").open("a", encoding="utf-8") as stream:
            stream.write("truncated{\n")
            stream.write("[" * 2000 + "0" + "]" * 2000 + "\n")
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        errors = report["runs"][0]["errors"]
        self.assertIn(f"duplicate terminal event: {name}", errors)
        self.assertIn("duplicate package terminal event", errors)
        self.assertEqual(sum("expected package egresslab-kernel" in error for error in errors), 2)
        self.assertTrue(any("event after package terminal event" in error for error in errors))
        for number in (line_count + 1, line_count + 2):
            self.assertTrue(any(error.startswith(f"run-001.jsonl:{number}:") for error in errors))

    def test_missing_stderr_and_build_failure(self):
        prefix = self.create_run(events=({"Action": "build-fail", "ImportPath": "example"},))
        prefix.with_suffix(".stderr").unlink()
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        errors = report["runs"][0]["errors"]
        self.assertTrue(any("build failed" in error for error in errors))
        self.assertTrue(any(error.startswith("run-001.stderr:") for error in errors))

    def test_converter_diagnostic_fails_even_with_zero_exit(self):
        prefix = self.create_run()
        prefix.with_suffix(".stderr").write_text("test2json: signal: killed\n", encoding="utf-8")
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertIn("test2json wrote to stderr", report["runs"][0]["errors"])

    def test_missing_exit_and_missing_or_failed_package(self):
        prefix = self.create_run(package_status=None)
        prefix.with_suffix(".exit").unlink()
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertIn("invalid exit code", report["runs"][0]["errors"])
        self.assertIn("package status: None", report["runs"][0]["errors"])
        self.create_run(package_status="fail")
        report = MODULE.analyze(self.directory, 1)
        self.assertFalse(report["passed"])
        self.assertIn("package status: fail", report["runs"][0]["errors"])

    def test_invalid_timings_are_excluded_and_zero_is_kept(self):
        for number, value in enumerate((None, True, -0.1, float("nan"), float("inf"), 0), 1):
            self.create_run(number, elapsed=value)
        report = MODULE.analyze(self.directory, 6)
        for item in report["timings_seconds"].values():
            self.assertEqual(item, {"samples": 1, "p50": 0, "p95": 0, "p99": 0, "max": 0})
        json.dumps(report, allow_nan=False)

    def test_cli_returns_json_and_exit_status(self):
        command = [sys.executable, str(SCRIPT), str(self.directory), "--runs", "1"]
        incomplete = subprocess.run(command, stdin=subprocess.DEVNULL, capture_output=True, text=True)
        self.assertEqual(incomplete.returncode, 1)
        self.assertEqual(json.loads(incomplete.stdout)["missing_runs"], ["run-001"])
        self.create_run()
        complete = subprocess.run(command, stdin=subprocess.DEVNULL, capture_output=True, text=True)
        self.assertEqual(complete.returncode, 0)
        self.assertTrue(json.loads(complete.stdout)["passed"])


if __name__ == "__main__":
    unittest.main()
