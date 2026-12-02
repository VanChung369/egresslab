import contextlib
import csv
import io
import json
import runpy
import tempfile
import unittest
from pathlib import Path

compare_phases = runpy.run_path(str(Path(__file__).with_name("compare-resource-phases.py")))
main = compare_phases["main"]

PROCESS_FIELDS = ("phase", "sample", "elapsed", "side", "component", "pid", "cpu_percent", "rss_bytes", "fds",
                  "threads")
RESOURCE_FIELDS = ("phase", "sample", "elapsed", "helpers", "proxy_workers", "probe_workers", "namespaces",
                   "underlay_tables")
IDENTITY = {"instance": "egresslab", "helper": ["boot-1", 50, "h"], "controllers": {"11": "started"}}


class CompareTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.root = Path(self.dir.name)

    def tearDown(self):
        self.dir.cleanup()

    def phase(self, name, samples=8, fds=8, proxy=lambda n: 0, identity=IDENTITY, rss=12_000_000):
        directory = self.root / name
        directory.mkdir()
        (directory / "summary.json").write_text(json.dumps({"phase": name, "session_identity": identity}))

        with open(directory / "processes.csv", "w", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=PROCESS_FIELDS)
            writer.writeheader()

            for n in range(samples):
                writer.writerow({"phase": name, "sample": n, "elapsed": n * 10, "side": "runtime",
                                 "component": "helper", "pid": 50, "cpu_percent": "", "rss_bytes": rss,
                                 "fds": fds(n) if callable(fds) else fds, "threads": 9})
                writer.writerow({"phase": name, "sample": n, "elapsed": n * 10, "side": "host",
                                 "component": "controller-a", "pid": 11, "cpu_percent": "", "rss_bytes": 5_000_000,
                                 "fds": 7, "threads": 9})

                if proxy(n):
                    writer.writerow({"phase": name, "sample": n, "elapsed": n * 10, "side": "runtime",
                                     "component": "proxy", "pid": 70 + n, "cpu_percent": "", "rss_bytes": 1,
                                     "fds": 1, "threads": 1})

        with open(directory / "resources.csv", "w", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=RESOURCE_FIELDS)
            writer.writeheader()

            for n in range(samples):
                writer.writerow({"phase": name, "sample": n, "elapsed": n * 10, "helpers": 1,
                                 "proxy_workers": proxy(n), "probe_workers": 0, "namespaces": 2,
                                 "underlay_tables": 2})

        return str(directory)

    def run_main(self, directories):
        with contextlib.redirect_stdout(io.StringIO()) as stdout, contextlib.redirect_stderr(io.StringIO()) as stderr:
            code = main(directories)

        return code, stdout.getvalue(), stderr.getvalue()

    def test_one_drained_session_passes(self):
        directories = [self.phase("idle"), self.phase("active", fds=40, proxy=lambda n: 30, rss=30_000_000),
                       self.phase("drain", proxy=lambda n: 3 if n < 2 else 0)]

        code, out, _ = self.run_main(directories)

        self.assertEqual(code, 0)
        self.assertIn("PASS: one session, drained", out)
        self.assertIn("proxy workers: peak 30 while active, 0 at the end of the drain", out)
        self.assertIn("helper         active_peak      28.6     40        9", out)
        self.assertNotIn("INVESTIGATE", out)

    def test_a_changed_identity_fails(self):
        for changed in ({**IDENTITY, "helper": ["boot-1", 51, "h2"]}, {**IDENTITY, "helper": ["boot-2", 50, "h"]},
                        {**IDENTITY, "controllers": {"11": "other"}}, None):
            with self.subTest(changed=changed):
                self.tearDown()
                self.setUp()
                directories = [self.phase("idle"), self.phase("active", identity=changed), self.phase("drain")]

                code, _, err = self.run_main(directories)

                self.assertEqual(code, 1)
                self.assertIn("changed between phases", err)

    def test_phases_in_order(self):
        directories = [self.phase("active"), self.phase("idle"), self.phase("drain")]

        code, _, err = self.run_main(directories)

        self.assertEqual(code, 1)
        self.assertIn("in that order", err)

    def test_proxy_workers_left_after_the_drain(self):
        directories = [self.phase("idle"), self.phase("active"), self.phase("drain", proxy=lambda n: 1 if n == 7 else 0)]

        code, _, err = self.run_main(directories)

        self.assertEqual(code, 1)
        self.assertIn("1 proxy worker(s) left at the end of the drain", err)

    def test_more_descriptors_after_the_drain_need_investigation(self):
        directories = [self.phase("idle"), self.phase("active"), self.phase("drain", fds=lambda n: 8 if n < 2 else 10)]

        code, out, _ = self.run_main(directories)

        self.assertEqual(code, 0)
        self.assertIn("INVESTIGATE: helper fds: idle 8, drain 10", out)

    def test_the_tail_is_the_last_six_samples(self):
        directories = [self.phase("idle", fds=lambda n: n), self.phase("active"),
                       self.phase("drain", fds=lambda n: n, proxy=lambda n: 1 if n == 1 else 0)]

        code, out, _ = self.run_main(directories)

        self.assertEqual(code, 0)
        self.assertIn("helper         idle_tail        11.4    4.5        9", out)

    def test_a_worker_inside_the_tail_fails(self):
        directories = [self.phase("idle"), self.phase("active"), self.phase("drain", proxy=lambda n: 1 if n == 2 else 0)]

        code, _, err = self.run_main(directories)

        self.assertEqual(code, 1)
        self.assertIn("1 proxy worker(s) left", err)

    def test_too_few_samples(self):
        directories = [self.phase("idle", samples=5), self.phase("active"), self.phase("drain")]

        code, _, err = self.run_main(directories)

        self.assertEqual(code, 1)
        self.assertIn("Not enough samples", err)

    def test_usage(self):
        code, _, err = self.run_main(["a", "b"])

        self.assertEqual(code, 2)
        self.assertIn("usage", err)


if __name__ == "__main__":
    unittest.main()
