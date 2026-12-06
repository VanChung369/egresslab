import contextlib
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

HERE = Path(__file__).parent
collector = runpy.run_path(str(HERE / "resource-snapshot-linux.py"))
bench = runpy.run_path(str(HERE / "resource-benchmark.py"))
cscope = collector["read_process"].__globals__
bscope = bench["main"].__globals__

BenchmarkFailure = bench["BenchmarkFailure"]


def stat_line(pid, name, utime, stime, threads, starttime, rss_pages):
    fields = [str(100 + i) for i in range(40)]
    fields[0] = "S"
    fields[11], fields[12], fields[17], fields[19], fields[21] = (str(utime), str(stime), str(threads),
                                                                  str(starttime), str(rss_pages))
    return f"{pid} ({name}) " + " ".join(fields) + "\n"


def fake_process(proc, pid, executable, name="egresslab-help", fds=3, **stat):
    path = proc / str(pid)
    (path / "fd").mkdir(parents=True)

    for i in range(fds):
        (path / "fd" / str(i)).touch()

    if executable is not None:
        os.symlink(executable, path / "exe")

    values = {"utime": 300, "stime": 200, "threads": 7, "starttime": 98765, "rss_pages": 1000}
    values.update(stat)
    (path / "stat").write_text(stat_line(pid, name, **values))
    return path


@unittest.skipUnless(os.name == "posix", "the collector runs in the Linux guest; its fixtures need symlinks and geteuid")
class CollectorTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.proc = Path(self.dir.name)

    def tearDown(self):
        self.dir.cleanup()

    def test_reads_stat_fields_after_the_last_parenthesis(self):
        path = fake_process(self.proc, 1234, "/usr/local/bin/egresslab-helper", name="a) (b c", fds=4)
        process = collector["read_process"](path)

        self.assertEqual(process, {
            "component": "helper",
            "pid": 1234,
            "identity": "98765",
            "cpu_seconds": 500 / os.sysconf("SC_CLK_TCK"),
            "rss_bytes": 1000 * os.sysconf("SC_PAGE_SIZE"),
            "threads": 7,
            "fds": 4,
        })

    def test_matches_a_replaced_binary(self):
        path = fake_process(self.proc, 7, "/usr/local/bin/egresslab-probe (deleted)")
        self.assertEqual(collector["read_process"](path)["component"], "probe")

    def test_ignores_other_binaries(self):
        path = fake_process(self.proc, 8, "/usr/bin/python3")
        self.assertIsNone(collector["read_process"](path))

    def test_skips_vanished_processes_and_sorts(self):
        fake_process(self.proc, 30, "/usr/local/bin/egresslab-proxy-dial")
        fake_process(self.proc, 20, "/usr/local/bin/egresslab-helper")
        fake_process(self.proc, 10, "/usr/local/bin/egresslab-proxy-dial")
        fake_process(self.proc, 40, None)
        (self.proc / "self").mkdir()

        found = collector["read_processes"](self.proc)
        self.assertEqual([(p["component"], p["pid"]) for p in found], [("helper", 20), ("proxy", 10), ("proxy", 30)])

    def test_a_permission_error_is_not_a_missing_process(self):
        fake_process(self.proc, 20, "/usr/local/bin/egresslab-helper")

        with mock.patch.dict(cscope, {"read_process": mock.Mock(side_effect=PermissionError)}):
            with self.assertRaises(PermissionError):
                collector["read_processes"](self.proc)

    def test_counts_lab_namespaces(self):
        for name in ("egresslab-lab-a", "egresslab-lab-b", "egresslab-hop-a", "other"):
            (self.proc / name).touch()

        self.assertEqual(collector["count_lab_namespaces"](self.proc), 3)
        self.assertEqual(collector["count_lab_namespaces"](self.proc / "missing"), 0)

    def test_counts_underlay_tables(self):
        listing = "table ip nat\ntable inet egresslab_ul_egresslab-lab-a\n  table inet egresslab_ul_b\n" \
                  "table inet egresslab_lab_c\ntable inet egresslab_xd_d\n"
        self.assertEqual(collector["count_underlay_tables"](listing), 3)

    def test_snapshot(self):
        nft = subprocess.CompletedProcess([], 0, stdout="table inet egresslab_ul_x\n")

        boot = self.proc / "boot_id"
        boot.write_text("1f2e3d4c-0000-4000-8000-000000000001\n")

        with mock.patch.dict(cscope, {"read_processes": lambda: [], "count_lab_namespaces": lambda: 1,
                                      "BOOT_ID": boot}), \
                mock.patch.object(cscope["subprocess"], "run", return_value=nft) as run:
            snap = collector["snapshot"]()

        self.assertEqual(run.call_args.args[0], ["nft", "list", "tables"])
        self.assertEqual(snap["boot_id"], "1f2e3d4c-0000-4000-8000-000000000001")
        self.assertEqual((snap["processes"], snap["namespaces"], snap["underlay_tables"]), ([], 1, 1))
        self.assertIsInstance(snap["clock"], float)

    def test_refuses_to_run_without_root(self):
        with mock.patch.object(cscope["os"], "geteuid", return_value=1000), \
                contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as raised:
            collector["main"]()

        self.assertEqual(raised.exception.code, 2)


class HostProcessTest(unittest.TestCase):
    def outputs(self, executable="/Users/x/My Code/bin/egresslab-controller-lab"):
        def command(*args):
            if args[:2] == ("ps", "-o"):
                return f"  1248   1:02.50 Wed Dec  2 16:19:20 2026     {executable}\n"
            if args[:2] == ("ps", "-M"):
                return "USER PID TT %CPU STAT\nme 1 ?? 0.0 S\n   1  0.0 S\n   1  0.0 S\n"
            return "p1\nfcwd\nftxt\nf0\nf1\nf2\nf10\n"

        return command

    def test_parse_cpu_time(self):
        parse = bench["parse_cpu_time"]
        self.assertEqual(parse("0:01.50"), 1.5)
        self.assertAlmostEqual(parse("12:34.56"), 754.56)
        self.assertEqual(parse("1:02:03"), 3723)
        self.assertEqual(parse("2-01:00:00"), 176400)

    def test_reads_a_controller_process(self):
        with mock.patch.dict(bscope, {"command": self.outputs()}):
            process = bench["read_host_process"](1, "controller-a")

        self.assertEqual(process, {
            "component": "controller-a",
            "pid": 1,
            "identity": "Wed Dec 2 16:19:20 2026",
            "cpu_seconds": 62.5,
            "rss_bytes": 1248 * 1024,
            "threads": 3,
            "fds": 4,
        })

    def test_refuses_another_program(self):
        with mock.patch.dict(bscope, {"command": self.outputs("/usr/bin/python3")}), \
                self.assertRaisesRegex(BenchmarkFailure, "is not egresslab-controller-lab"):
            bench["read_host_process"](1, "controller-a")

    def test_a_gone_process_fails(self):
        def command(*args):
            raise subprocess.CalledProcessError(1, args)

        with mock.patch.dict(bscope, {"command": command}), self.assertRaisesRegex(BenchmarkFailure, "is gone"):
            bench["read_host_process"](1, "controller-a")


class RuntimeSnapshotTest(unittest.TestCase):
    def run_with(self, result):
        run = mock.Mock(side_effect=result) if isinstance(result, Exception) else mock.Mock(return_value=result)

        with mock.patch.object(bscope["subprocess"], "run", run):
            return run, bench["read_runtime"]("egresslab", "collector text")

    def test_pipes_the_collector_to_root_python(self):
        run, snapshot = self.run_with(subprocess.CompletedProcess([], 0, stdout='{"namespaces": 2}'))

        self.assertEqual(snapshot, {"namespaces": 2})
        self.assertEqual(run.call_args.args[0], ["limactl", "shell", "--workdir", "/", "egresslab", "sudo", "-n",
                                                 "python3", "-I", "-"])
        self.assertEqual(run.call_args.kwargs["input"], "collector text")

    def test_failures(self):
        cases = [
            (subprocess.CompletedProcess([], 1, stdout="", stderr="sudo: a password is required"), "password"),
            (subprocess.TimeoutExpired("limactl", 30), "timed out"),
            (subprocess.CompletedProcess([], 0, stdout="not json", stderr=""), "not JSON"),
        ]

        for result, message in cases:
            with self.subTest(message=message), self.assertRaisesRegex(BenchmarkFailure, message):
                self.run_with(result)


class AnalysisTest(unittest.TestCase):
    def test_cpu_is_the_change_between_samples(self):
        tracker = bench["CpuTracker"]()
        p = {"component": "helper", "pid": 5, "identity": "a", "cpu_seconds": 10.0}

        self.assertIsNone(tracker.percent("runtime", p, 100.0))
        self.assertEqual(tracker.percent("runtime", dict(p, cpu_seconds=11.0), 104.0), 25.0)
        self.assertIsNone(tracker.percent("runtime", dict(p, identity="b", cpu_seconds=12.0), 108.0))
        self.assertIsNone(tracker.percent("runtime", dict(p, identity="b", cpu_seconds=13.0), 108.0))
        self.assertIsNone(tracker.percent("host", dict(p, cpu_seconds=12.0), 108.0))

    def test_resource_counts(self):
        runtime = {"namespaces": 2, "underlay_tables": 1, "processes": [
            {"component": "helper"}, {"component": "probe"}, {"component": "probe"}, {"component": "agent"}]}

        self.assertEqual(bench["resource_counts"](runtime), {
            "helpers": 1, "proxy_workers": 0, "probe_workers": 2, "namespaces": 2, "underlay_tables": 1})

    def test_worker_runs(self):
        sightings = {
            ("probe", 1, "a"): [2],
            ("probe", 2, "b"): [5, 6, 7],
            ("probe", 3, "c"): [6],
            ("proxy", 4, "d"): [1, 3],
        }

        self.assertEqual(bench["worker_runs"](sightings), {
            "proxy": {"samples_seen": 2, "processes": 1, "longest_run_samples": 1},
            "probe": {"samples_seen": 4, "processes": 3, "longest_run_samples": 3},
        })

    def test_summarize(self):
        def row(component, pid, rss, cpu):
            return {"component": component, "pid": pid, "rss_bytes": rss, "fds": rss // 10, "threads": 5,
                    "cpu_percent": cpu}

        rows = [row("helper", 1, 300, None), row("probe", 9, 999, 50.0), row("helper", 1, 100, 2.0),
                row("helper", 1, 200, 4.0), row("controller-a", 2, 50, None)]
        resources = [{"helpers": 1, "proxy_workers": 0, "probe_workers": 1, "namespaces": 2, "underlay_tables": 2},
                     {"helpers": 1, "proxy_workers": 2, "probe_workers": 0, "namespaces": 2, "underlay_tables": 1}]

        components, counts = bench["summarize"](rows, resources)

        self.assertEqual(sorted(components), ["controller-a", "helper"])
        self.assertEqual(components["helper"]["rss_bytes"], {"first": 300, "last": 200, "min": 100, "max": 300})
        self.assertEqual(components["helper"]["cpu_percent"], {"mean": 3.0, "max": 4.0})
        self.assertIsNone(components["controller-a"]["cpu_percent"])
        self.assertEqual(counts["proxy_workers"], {"min": 0, "max": 2})
        self.assertEqual(counts["underlay_tables"], {"min": 1, "max": 2})
        self.assertEqual(set(counts), {"helpers", "proxy_workers", "probe_workers", "namespaces", "underlay_tables"})


class MainTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.out = Path(self.dir.name) / "idle"
        self.clock = [0.0]
        self.samples = 0
        self.tunnels = 2
        self.helper = lambda n: ("boot-1", 50, "h")
        self.after_sample = None

    def tearDown(self):
        self.dir.cleanup()

    def host(self, pid, label):
        return {"component": label, "pid": pid, "identity": "started", "cpu_seconds": self.clock[0] / 100,
                "rss_bytes": 1024, "fds": 9, "threads": 4}

    def runtime(self, instance, collector_text):
        self.assertEqual(instance, "egresslab")
        self.assertIn("def snapshot", collector_text)
        n = self.samples
        self.samples += 1
        boot, pid, identity = self.helper(n)
        processes = [{"component": "helper", "pid": pid, "identity": identity, "cpu_seconds": n * 0.5,
                      "rss_bytes": 2048 + n, "fds": 20, "threads": 8}]

        if n in (1, 2):
            processes.append({"component": "probe", "pid": 60, "identity": "p", "cpu_seconds": 0.1,
                              "rss_bytes": 512, "fds": 5, "threads": 3})

        if self.after_sample:
            self.after_sample(n)

        return {"boot_id": boot, "clock": 1000.0 + n * 10, "processes": processes, "namespaces": self.tunnels,
                "underlay_tables": self.tunnels}

    def run_main(self, *extra, host=None, pids=("11", "12")):
        def sleep(seconds):
            self.clock[0] += seconds

        argv = ["resource-benchmark.py", *[a for pid in pids for a in ("--endpoint-pid", pid)], "--phase", "idle",
                "--duration", "30", "--interval", "10", "--out", str(self.out), *extra]

        with mock.patch.object(sys, "argv", argv), \
                mock.patch.dict(bscope, {"read_host_process": host or self.host, "read_runtime": self.runtime}), \
                mock.patch.object(bscope["time"], "monotonic", lambda: self.clock[0]), \
                mock.patch.object(bscope["time"], "sleep", sleep), \
                contextlib.redirect_stdout(io.StringIO()) as stdout:
            bench["main"]()

        return stdout.getvalue()

    def test_writes_samples_and_summary(self):
        output = self.run_main()

        with open(self.out / "resources.csv") as f:
            resources = list(csv.DictReader(f))
        with open(self.out / "processes.csv") as f:
            processes = list(csv.DictReader(f))
        summary = json.loads((self.out / "summary.json").read_text())

        self.assertEqual([r["elapsed"] for r in resources], ["0.0", "10.0", "20.0", "30.0"])
        self.assertEqual([r["probe_workers"] for r in resources], ["0", "1", "1", "0"])
        self.assertEqual(len(processes), 4 * 3 + 2)
        self.assertEqual({r["phase"] for r in processes}, {"idle"})

        helper = [r for r in processes if r["component"] == "helper"]
        self.assertEqual([r["cpu_percent"] for r in helper], ["", "5.0", "5.0", "5.0"])
        controller = [r for r in processes if r["component"] == "controller-b"]
        self.assertEqual([r["cpu_percent"] for r in controller], ["", "1.0", "1.0", "1.0"])

        self.assertEqual((summary["phase"], summary["samples"], summary["endpoints"]), ("idle", 4, 2))
        self.assertEqual(sorted(summary["components"]), ["controller-a", "controller-b", "helper"])
        self.assertEqual(summary["components"]["helper"]["rss_bytes"]["last"], 2051)
        self.assertEqual(summary["workers"]["probe"], {"samples_seen": 2, "processes": 1, "longest_run_samples": 2})
        self.assertEqual(summary["counts"]["helpers"], {"min": 1, "max": 1})
        self.assertIn("probe workers: seen in 2 of 4 samples", output)

        # Windows has no POSIX mode bits; the run directory is private by its user profile's ACL.
        if os.name == "posix":
            self.assertEqual(self.out.stat().st_mode & 0o777, 0o700)

    def test_a_replaced_endpoint_fails(self):
        starts = iter(["one", "one", "two"])

        def host(pid, label):
            return dict(self.host(pid, label), identity=next(starts) if pid == 11 else "x")

        with self.assertRaisesRegex(BenchmarkFailure, "controller-a .* was replaced"):
            self.run_main(host=host)

    def test_argument_bounds(self):
        cases = [
            ([], ("11", "12", "13"), "Expected one or two endpoint PIDs"),
            ([], ("11", "11"), "Duplicate endpoint PID"),
            (["--interval", "4"], ("11", "12"), "Interval must be 5-60 seconds"),
            (["--interval", "61"], ("11", "12"), "Interval must be 5-60 seconds"),
            (["--duration", "29"], ("11", "12"), "Duration must be 30-3600 seconds"),
            (["--duration", "3601"], ("11", "12"), "Duration must be 30-3600 seconds"),
        ]

        for extra, pids, message in cases:
            with self.subTest(message=message, extra=extra), contextlib.redirect_stderr(io.StringIO()) as stderr, \
                    self.assertRaises(SystemExit):
                self.run_main(*extra, pids=pids)

            self.assertIn(message, stderr.getvalue())
            self.assertFalse(self.out.exists())

    def test_accepts_the_bounds(self):
        self.tunnels = 1
        self.run_main("--interval", "60", "--duration", "60", pids=("11",))
        self.assertEqual(json.loads((self.out / "summary.json").read_text())["samples"], 2)

    def test_a_restarted_helper_fails(self):
        cases = {
            "pid": lambda n: ("boot-1", 50 if n < 2 else 51, "h"),
            "start time": lambda n: ("boot-1", 50, "h" if n < 2 else "h2"),
            "boot": lambda n: ("boot-1" if n < 2 else "boot-2", 50, "h"),
        }

        for name, helper in cases.items():
            with self.subTest(name):
                self.samples = 0
                self.helper = helper

                with self.assertRaisesRegex(BenchmarkFailure, "Helper restarted during benchmark"):
                    self.run_main()

                self.dir.cleanup()
                self.dir = tempfile.TemporaryDirectory()
                self.out = Path(self.dir.name) / "idle"

    def test_requires_one_helper_and_the_topology(self):
        original = self.runtime

        def no_helper(instance, text):
            snapshot = original(instance, text)
            snapshot["processes"] = [p for p in snapshot["processes"] if p["component"] != "helper"]
            return snapshot

        def two_helpers(instance, text):
            snapshot = original(instance, text)
            snapshot["processes"].append(dict(snapshot["processes"][0], pid=51))
            return snapshot

        for runtime, message in ((no_helper, "Expected exactly one helper"), (two_helpers, "Expected exactly one helper")):
            with self.subTest(message), mock.patch.object(self, "runtime", runtime), \
                    self.assertRaisesRegex(BenchmarkFailure, message):
                self.run_main()

            self.dir.cleanup()
            self.dir = tempfile.TemporaryDirectory()
            self.out = Path(self.dir.name) / "idle"

        def lose_a_namespace(n):
            if n == 2:
                self.tunnels = 1

        self.samples = 0
        self.after_sample = lose_a_namespace

        with self.assertRaisesRegex(BenchmarkFailure, "Runtime topology changed"):
            self.run_main()

    def test_stops_when_the_stop_file_appears(self):
        stop = Path(self.dir.name) / "active.done"

        def finish(n):
            if n == 1:
                stop.touch()

        self.after_sample = finish
        self.run_main("--stop-file", str(stop), "--duration", "300")
        summary = json.loads((self.out / "summary.json").read_text())

        self.assertEqual((summary["samples"], summary["actual_duration"], summary["stopped_by"]), (2, 10.0, "stop-file"))
        self.assertEqual(summary["session_identity"], {"instance": "egresslab", "helper": ["boot-1", 50, "h"],
                                                       "controllers": {"11": "started", "12": "started"}})

    def test_a_stop_file_must_not_exist_yet(self):
        stop = Path(self.dir.name) / "active.done"
        stop.touch()

        with contextlib.redirect_stderr(io.StringIO()) as stderr, self.assertRaises(SystemExit):
            self.run_main("--stop-file", str(stop))

        self.assertIn("Stop file already exists", stderr.getvalue())
        self.assertFalse(self.out.exists())

    def test_runs_to_its_duration_without_a_stop_file(self):
        self.run_main()
        summary = json.loads((self.out / "summary.json").read_text())

        self.assertEqual((summary["samples"], summary["actual_duration"], summary["stopped_by"]), (4, 30.0, "duration"))

    def test_never_overwrites_a_run(self):
        self.out.mkdir()

        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as raised:
            self.run_main()

        self.assertEqual(raised.exception.code, 2)


if __name__ == "__main__":
    unittest.main()
