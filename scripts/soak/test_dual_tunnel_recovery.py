import runpy
import unittest
from pathlib import Path

module = runpy.run_path(str(Path(__file__).with_name("dual-tunnel-recovery.py")))

maximum_match_gap = module["maximum_match_gap"]
controller_options = module["Runtime"].controller_options


class Args:
    def __init__(self, lima=None, wsl=None):
        self.lima_instance, self.wsl_distro = lima, wsl


class RecoveryMeasurementTests(unittest.TestCase):
    def test_historical_gap_not_hidden_by_new_match(self):
        rows = [
            {"result": "match", "ended_mono": 105},
            {"result": "match", "ended_mono": 205},
            {"result": "match", "ended_mono": 210},
        ]
        self.assertEqual(maximum_match_gap(rows, 100, 212), 100)

    def test_current_gap(self):
        rows = [
            {"result": "match", "ended_mono": 110},
            {"result": "failed", "ended_mono": 130},
        ]
        self.assertEqual(maximum_match_gap(rows, 100, 200), 90)

    def test_no_match_since_start(self):
        self.assertEqual(maximum_match_gap([{"result": "failed", "ended_mono": 150}], 100, 160), 60)

    def test_matches_outside_the_window_ignored(self):
        rows = [
            {"result": "match", "ended_mono": 90},
            {"result": "match", "ended_mono": 120},
            {"result": "match", "ended_mono": 300},
        ]
        self.assertEqual(maximum_match_gap(rows, 100, 150), 30)

    def test_unordered_rows(self):
        rows = [
            {"result": "match", "ended_mono": 180},
            {"result": "match", "ended_mono": 110},
        ]
        self.assertEqual(maximum_match_gap(rows, 100, 190), 70)


class RuntimeTargetTests(unittest.TestCase):
    def test_known_targets(self):
        self.assertEqual(controller_options(Args(lima="egresslab"), []),
                         ["-runtime", "lima", "-lima-instance", "egresslab"])
        self.assertEqual(controller_options(Args(wsl="Ubuntu-22.04"), []),
                         ["-runtime", "wsl", "-wsl-distro", "Ubuntu-22.04"])
        self.assertEqual(controller_options(Args(), ["sudo"]), ["-runtime", "native"])
        self.assertEqual(controller_options(Args(), ["sudo", "-n"]), ["-runtime", "native"])

    def test_arbitrary_root_command_gets_no_target(self):
        self.assertIsNone(controller_options(Args(), ["ssh", "somewhere", "sudo"]))
        self.assertIsNone(controller_options(Args(), ["python3", "fake.py"]))


if __name__ == "__main__":
    unittest.main()
