import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("macos-lima.sh")
WINDOWS = Path(__file__).with_name("windows-wsl.ps1")
BASH = shutil.which("bash")
PROFILE = "profile_0123456789abcdef"


class OptionTest(unittest.TestCase):
    def run_script(self, *options):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            (root / "empty").mkdir()
            sentinel = root / "ran"
            options = [option.replace("SENTINEL", str(sentinel)) for option in options]
            result = subprocess.run(
                [BASH, str(SCRIPT), "-c", str(root / "bin"), "-o", str(root / "out"), *options],
                env={"PATH": str(root / "empty"), "HOME": str(root)}, capture_output=True, text=True, timeout=30)
            self.assertFalse(sentinel.exists())
            self.assertFalse((root / "out").exists())
            return result.returncode, result.stderr

    def test_invalid_options_refused_before_use(self):
        injected = "x[$(echo > SENTINEL)]"
        cases = {
            "-p PROFILE": [("-p", "profile_0123"), ("-p", "../profile_0123456789abcdef"), ("-p", injected)],
            "-i INSTANCE": [("-i", "-x"), ("-i", "a b"), ("-i", "$(echo > SENTINEL)")],
            "-h HOURS": [("-h", "1;echo"), ("-h", "1e9"), ("-h", ""), ("-h", "-1"), ("-h", ".5"), ("-h", injected)],
            "-f MINUTES": [("-f", "30*0"), ("-f", "-5"), ("-f", "a"), ("-f", injected)],
            "-a ATTEMPTS": [("-a", "3 "), ("-a", "1.5"), ("-a", injected)],
            "-P PORT": [("-P", "0"), ("-P", "65536"), ("-P", "99999"), ("-P", '1090,"x":1'), ("-P", injected)],
            "-e ENDPOINT": [("-e", "proxy_1"), ("-e", injected)],
        }
        for flag, values in cases.items():
            for option, value in values:
                with self.subTest(option=option, value=value):
                    profile = () if option == "-p" else ("-p", PROFILE)
                    self.assertEqual(self.run_script(*profile, option, value), (2, f"invalid {flag}\n"))

    def test_valid_options_pass_to_the_last_check(self):
        for options in (("-h", "1.5", "-f", "0", "-a", "0", "-P", "1"),
                        ("-h", "0", "-f", "30", "-a", "3", "-P", "65535", "-i", "egresslab-b"),
                        ()):
            with self.subTest(options=options):
                self.assertEqual(self.run_script("-p", PROFILE, *options, "-e", "proxy_1"), (2, "invalid -e ENDPOINT\n"))


class WindowsRunnerTest(unittest.TestCase):
    def test_wsl_commands_run_without_a_shell(self):
        calls = re.findall(r"wsl\.exe(?: -ArgumentList \"|\s)([^\n]*)", WINDOWS.read_text())
        self.assertGreaterEqual(len(calls), 5)
        for call in calls:
            with self.subTest(call=call):
                self.assertNotIn(" -- ", f" {call} ")
                self.assertRegex(call, r"-d \$Distro (?:-u root )?-e ")


if __name__ == "__main__":
    unittest.main()
