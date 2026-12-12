import hashlib
import hmac
import io
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock

if not hasattr(os, "geteuid"):
    raise unittest.SkipTest("the installer runs on Linux and checks the effective uid")

MODULE = runpy.run_path(str(Path(__file__).with_name("install-runtime.py")))
Installer = MODULE["Installer"]
REFUSED = MODULE["REFUSED"]
BINARIES = MODULE["BINARIES"]

# A candidate helper's staged-vault-check: it requires the two descriptors to be the installer's
# locks, held exclusively by them (another open cannot even share the lock, the descriptor can
# lock it), and treats a vault data file reading "unreadable" as one it cannot read.
FAKE_HELPER = """#!/usr/bin/python3 -I
# egresslab-helper {n}
import fcntl, json, os, sys
args = sys.argv[1:]
if len(args) != 3 or args[0] != "{command}":
    sys.exit(2)
paths = {lock_paths}
for fd, path in zip(map(int, args[1:]), paths):
    other = os.open(path, os.O_RDONLY)
    try:
        if not os.path.samestat(os.fstat(fd), os.fstat(other)):
            sys.exit(3)
        try:
            fcntl.flock(other, fcntl.LOCK_SH | fcntl.LOCK_NB)
            sys.exit(4)
        except BlockingIOError:
            pass
    finally:
        os.close(other)
    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
try:
    with open(os.path.join(os.path.dirname(paths[1]), "wg-vault.json"), "rb") as data:
        if data.read() == b"unreadable":
            sys.exit(5)
except FileNotFoundError:
    pass
print({output})
"""
REPORT = (
    "json.dumps(dict(compatible=True, vault_opened=True, network_ready=False),"
    ' separators=(",", ":"))'
)


class RuntimeFixture(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.installer = Installer(self.root, "arm64", os.geteuid())
        self.installer.check_processes = mock.Mock()
        self.installer.helper_process = mock.Mock(return_value=False)
        self.installer.scan = mock.Mock()
        self.mountinfo = self.root / "proc/self/mountinfo"
        self.mountinfo.parent.mkdir(parents=True)
        self.mountinfo.write_bytes(b"22 1 8:1 / / rw - ext4 /dev/sda1 rw\n")
        self.installer.directory(self.installer.maintenance, create=True)
        self.installer.prepare()
        machine = "b" * 32
        (self.root / "etc/machine-id").write_text(machine + "\n")
        self.runtime_id = (
            "runtime_"
            + hmac.digest(
                bytes.fromhex(machine), MODULE["RUNTIME_ID_CONTEXT"], "sha256"
            )[:16].hex()
        )
        self.snapshot = {
            "authority": {"id": "authority_" + "0" * 32, "public_key_sha256": "a" * 64},
            "runtime_id": self.runtime_id,
            "reservations": [],
        }

    def package(self, n, command="staged-vault-check", output=REPORT):
        binaries = {name: f"{name}-{n}".encode() for name in BINARIES}
        helper = FAKE_HELPER.format(
            n=n,
            command=command,
            output=output,
            lock_paths=repr(
                [
                    str(self.installer.maintenance / "maintenance.lock"),
                    str(self.installer.state / "vault" / "vault.lock"),
                ]
            ),
        )
        binaries["egresslab-helper"] = helper.encode()
        metadata = {
            "version": f"v1.0.{n}",
            "commit": str(n) * 40,
            "goarch": "arm64",
            "binaries": {
                name: hashlib.sha256(data).hexdigest()
                for name, data in binaries.items()
            },
        }
        return metadata, binaries

    def install(self, n, snapshot=None, **package):
        with self.installer.maintenance_locks() as lock_fds:
            return self.installer.install(
                *self.package(n, **package), snapshot, lock_fds=lock_fds
            )

    def finish(self, transaction, rollback):
        with self.installer.maintenance_locks() as lock_fds:
            return self.installer.finish(
                transaction, json.dumps(self.snapshot), rollback, lock_fds=lock_fds
            )

    def valid_vault(self, data=b"sealed stages"):
        for base in (self.installer.config, self.installer.state):
            (base / "vault").mkdir(mode=0o700, exist_ok=True)
            (base / "vault").chmod(0o700)
        files = {
            self.installer.config / "vault/wg-vault.key": b"k" * 32,
            self.installer.state / "vault/wg-vault.json": data,
        }
        for path, content in files.items():
            path.write_bytes(content)
            path.chmod(0o600)
        return files

    def tree(self):
        entries = {}
        for directory, names, files in os.walk(self.root):
            for name in [*names, *files]:
                path = Path(directory) / name
                info = path.lstat()
                content = (
                    path.read_bytes()
                    if path.is_file() and not path.is_symlink()
                    else None
                )
                link = os.readlink(path) if path.is_symlink() else None
                entries[str(path.relative_to(self.root))] = (
                    info.st_mode,
                    info.st_uid,
                    info.st_size,
                    info.st_mtime_ns,
                    info.st_ino,
                    content,
                    link,
                )
        return entries

    def assert_files(self, files):
        for path, content in files.items():
            self.assertEqual(path.read_bytes(), content)

    def assert_installed(self, n):
        metadata, binaries = self.package(n)
        self.assertEqual(
            self.installer.inspect(),
            {"state": "activation_pending", "installation": metadata},
        )
        self.assertEqual(self.installer.snapshot_binaries(), binaries)
        self.assertFalse(self.installer.transaction.exists())

    def interrupt_second_install(self):
        original = MODULE["atomic_write"]

        def interrupt(path, data, mode):
            if path == self.installer.bin / "egresslab-agent":
                raise OSError("simulated interruption after replacing helper")
            return original(path, data, mode)

        with mock.patch.dict(
            Installer.install.__globals__, {"atomic_write": interrupt}
        ):
            with self.assertRaisesRegex(OSError, "simulated interruption"):
                self.install(2, json.dumps(self.snapshot))
        self.assertEqual(self.installer.inspect(), {"state": "interrupted"})
        self.assertEqual(
            (self.installer.bin / "egresslab-helper").read_bytes(),
            self.package(2)[1]["egresslab-helper"],
        )
        self.assertEqual(
            (self.installer.bin / "egresslab-probe").read_bytes(),
            self.package(1)[1]["egresslab-probe"],
        )
        return self.installer.read_state(self.installer.transaction, 0o600)


class InstallTests(RuntimeFixture):
    def test_fresh_install_and_upgrade_preserve_vault(self):
        self.install(1)
        self.assert_installed(1)
        files = self.valid_vault()
        run = MODULE["subprocess"].run
        with mock.patch.object(MODULE["subprocess"], "run", wraps=run) as checked:
            self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assert_files(files)
        calls = [c for c in checked.call_args_list if "staged-vault-check" in c.args[0]]
        self.assertEqual(len(calls), 1)
        (argv,), options = calls[0]
        command, check, maintenance, vault = argv
        self.assertEqual(
            (Path(command).parent.name, check), ("candidate", "staged-vault-check")
        )
        self.assertEqual(options["pass_fds"], (int(maintenance), int(vault)))

    def test_vault_data_without_its_key_refuses_upgrade(self):
        self.install(1)
        vault = self.installer.state / "vault"
        vault.mkdir(mode=0o700)
        (vault / "wg-vault.json").write_bytes(b"preexisting vault")
        (vault / "wg-vault.json").chmod(0o600)
        with self.assertRaisesRegex(REFUSED, "requires manual recovery"):
            self.install(2, json.dumps(self.snapshot))
        self.assert_installed(1)
        self.assertEqual((vault / "wg-vault.json").read_bytes(), b"preexisting vault")
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_candidate_vault_refusal_keeps_old_release(self):
        self.install(1)
        refusals = {
            "unreadable vault": ({}, b"unreadable", REFUSED),
            "no staged check": ({"command": "vault-check"}, b"sealed", REFUSED),
            "another report": ({"output": "'{}'"}, b"sealed", REFUSED),
            "timeout": ({}, b"sealed", subprocess.TimeoutExpired),
        }
        for name, (package, data, error) in refusals.items():
            with self.subTest(name=name):
                files = self.valid_vault(data)
                timeout = 0.000001 if name == "timeout" else 30
                with mock.patch.dict(
                    Installer.install.__globals__, {"VAULT_CHECK_TIMEOUT": timeout}
                ), self.assertRaises(error):
                    self.install(2, json.dumps(self.snapshot), **package)
                self.assert_installed(1)
                self.assert_files(files)
                self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_uninitialized_vault_needs_no_candidate_check(self):
        self.install(1)
        self.install(2, json.dumps(self.snapshot), command="vault-check")
        installed = self.package(2, command="vault-check")[0]
        self.assertEqual(self.installer.inspect()["installation"], installed)
        ledger = self.installer.state / "vault"
        ledger.mkdir(mode=0o700)
        (ledger / "helper-epochs.json").write_bytes(b"{}")
        (ledger / "helper-epochs.json").chmod(0o600)
        with self.assertRaisesRegex(REFUSED, "Used runtime has no vault key"):
            self.install(3, json.dumps(self.snapshot))
        self.assertEqual(self.installer.inspect()["installation"], installed)
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_resume_checks_the_candidate_again_and_rollback_does_not(self):
        self.install(1)
        self.valid_vault()
        transaction = self.interrupt_second_install()
        files = self.valid_vault(b"unreadable")
        with self.assertRaisesRegex(REFUSED, "cannot read the existing vault"):
            self.finish(transaction, rollback=False)
        self.assertEqual(self.installer.inspect(), {"state": "interrupted"})
        stage = self.installer.staging / transaction["stage"]
        (stage / "candidate" / "egresslab-helper").write_bytes(b"broken")
        self.finish(transaction, rollback=True)
        self.assert_installed(1)
        self.assert_files(files)

    def test_upgrade_refuses_missing_wrong_or_active_snapshot(self):
        self.install(1)
        snapshots = [
            None,
            json.dumps(dict(self.snapshot, runtime_id="runtime_" + "0" * 32)),
            json.dumps(
                dict(
                    self.snapshot,
                    reservations=[{"owner": {"runtime_id": self.runtime_id}}],
                )
            ),
        ]
        for snapshot in snapshots:
            with self.subTest(snapshot=snapshot), self.assertRaises(REFUSED):
                self.install(2, snapshot)
            self.assert_installed(1)

    def test_partial_publication_recovers_by_resume(self):
        self.install(1)
        transaction = self.interrupt_second_install()
        self.finish(transaction, rollback=False)
        self.assert_installed(2)

    def test_partial_publication_recovers_by_rollback(self):
        self.install(1)
        transaction = self.interrupt_second_install()
        broken = (
            self.installer.staging
            / transaction["stage"]
            / "candidate"
            / "egresslab-helper"
        )
        broken.write_bytes(b"broken candidate")
        self.finish(transaction, rollback=True)
        scanner, helper = self.installer.scan.call_args.args
        self.assertEqual(scanner.parent.name, "previous")
        self.assertIsNone(helper)
        self.assert_installed(1)

    def test_corrupt_transaction_refuses_new_install(self):
        self.install(1)
        self.installer.transaction.write_text("null")
        self.installer.transaction.chmod(0o600)
        with self.assertRaisesRegex(REFUSED, "Invalid installation state"):
            self.install(2, json.dumps(self.snapshot))

    def test_untrusted_candidate_blocks_resume(self):
        self.install(1)
        transaction = self.interrupt_second_install()
        candidate = (
            self.installer.staging
            / transaction["stage"]
            / "candidate"
            / "egresslab-probe"
        )
        candidate.write_bytes(b"old binary")
        with self.assertRaisesRegex(REFUSED, "fingerprint mismatch"):
            self.finish(transaction, rollback=False)
        self.assertEqual(self.installer.inspect(), {"state": "interrupted"})

    def test_downgrade_refused(self):
        self.install(2)
        with self.assertRaisesRegex(REFUSED, "downgrade"):
            self.install(1, json.dumps(self.snapshot))
        self.assert_installed(2)

    def test_directories_follow_documented_modes(self):
        self.install(1)
        modes = {
            "etc": 0o755,
            "etc/egresslab": 0o755,
            "usr/local/bin": 0o755,
            "var/lib/egresslab": 0o755,
            "var/lib/egresslab/maintenance": 0o700,
            "var/lib/egresslab/maintenance/staging": 0o700,
        }
        for path, mode in modes.items():
            with self.subTest(path=path):
                self.assertEqual((self.root / path).stat().st_mode & 0o7777, mode)

    def test_stage_left_by_a_crash_is_removed_next_run(self):
        self.install(1)
        orphan = self.installer.staging / "txn-abcdefgh"
        (orphan / "candidate").mkdir(parents=True)
        (orphan / "candidate" / "egresslab-helper").write_bytes(b"left")
        for n, snapshot, refusal in (
            (2, None, "fresh controller reservation snapshot"),
            (0, json.dumps(self.snapshot), "downgrade"),
        ):
            with self.subTest(refusal=refusal), self.assertRaisesRegex(
                REFUSED, refusal
            ):
                self.install(n, snapshot)
            self.assertTrue(orphan.exists())
        self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_staging_cleanup_refuses_what_the_installer_did_not_create(self):
        self.install(1)
        outside = self.root / "outside"
        outside.mkdir()
        (outside / "kept").write_bytes(b"kept")
        entries = {
            "txn-abcdefgh": lambda path: path.symlink_to(outside),
            "txn-12345678": lambda path: path.write_bytes(b"file"),
            "other": lambda path: path.mkdir(),
        }
        for name, make in entries.items():
            entry = self.installer.staging / name
            make(entry)
            with self.subTest(entry=name), self.assertRaisesRegex(
                REFUSED, "Unexpected staging entry"
            ):
                self.install(2, json.dumps(self.snapshot))
            self.assertTrue(os.path.lexists(entry))
            self.assert_installed(1)
            if entry.is_dir() and not entry.is_symlink():
                entry.rmdir()
            else:
                entry.unlink()
        self.assertEqual((outside / "kept").read_bytes(), b"kept")
        mounted = self.installer.staging / "txn-mounted1"
        mounted.mkdir()
        with self.mountinfo.open("ab") as stream:
            stream.write(
                b"40 22 8:1 / " + os.fsencode(mounted) + b" rw - ext4 /dev/sda1 rw\n"
            )
        with self.assertRaisesRegex(REFUSED, "mounted in the installer staging"):
            self.install(2, json.dumps(self.snapshot))
        self.assertTrue(mounted.exists())
        self.assert_installed(1)

    def test_rollback_keeps_an_unexpected_staging_entry(self):
        self.install(1)
        transaction = self.interrupt_second_install()
        foreign = self.installer.staging / "other"
        foreign.mkdir()
        result = self.finish(transaction, rollback=True)
        self.assertTrue(result.pop("cleanup_pending"))
        self.assert_installed(1)
        self.assertTrue(foreign.exists())
        self.assertTrue((self.installer.staging / transaction["stage"]).exists())
        with self.assertRaisesRegex(REFUSED, "Unexpected staging entry"):
            self.install(2, json.dumps(self.snapshot))
        foreign.rmdir()
        self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_install_makes_the_state_directory_searchable(self):
        self.install(2)
        self.installer.state.chmod(0o700)
        vault = self.installer.state / "vault"
        vault.mkdir(mode=0o700)
        with self.assertRaisesRegex(REFUSED, "downgrade"):
            self.install(1, json.dumps(self.snapshot))
        self.assertEqual(self.installer.state.stat().st_mode & 0o7777, 0o700)
        self.install(3, json.dumps(self.snapshot))
        modes = {
            self.installer.state: 0o755,
            vault: 0o700,
            self.installer.maintenance: 0o700,
        }
        for path, mode in modes.items():
            with self.subTest(path=path):
                self.assertEqual(path.stat().st_mode & 0o7777, mode)

    def test_same_release_install_makes_the_state_directory_searchable(self):
        self.install(2)
        self.installer.state.chmod(0o700)
        self.install(2)
        self.assert_installed(2)
        self.assertEqual(self.installer.state.stat().st_mode & 0o7777, 0o755)

    def test_cleanup_failure_after_commit_is_reported_and_retried(self):
        self.install(1)
        with mock.patch.object(
            self.installer, "clean_staging", side_effect=[None, OSError("crash")]
        ):
            result = self.install(2, json.dumps(self.snapshot))
        self.assertTrue(result.pop("cleanup_pending"))
        self.assertEqual(
            result, {"state": "activation_pending", "installation": self.package(2)[0]}
        )
        self.assertFalse(self.installer.transaction.exists())
        self.assertEqual(len(list(self.installer.staging.iterdir())), 1)
        self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def temporaries(self, mode_of=None):
        installer = self.installer
        paths = []
        for directory, mode, tag in (
            (installer.bin, 0o755, "tmp_bin1"),
            (installer.config, 0o644, "tmp_cfg1"),
            (installer.maintenance, 0o600, "tmp_mnt1"),
            (installer.state, 0o600, "tmp_var1"),
        ):
            path = directory / f".egresslab-{tag}"
            path.write_bytes(b"partial")
            path.chmod((mode_of or {}).get(tag, mode))
            paths.append(path)
        return paths

    # Names atomic_write never gives; they are not the installer's to remove.
    def foreign_files(self):
        paths = [
            self.installer.bin / ".egresslab-backup",
            self.installer.config / ".egresslab-tmp-bin1",
            self.installer.state / ".egresslab-1234.tmp",
        ]
        for path in paths:
            path.write_bytes(b"kept")
        return paths

    def assert_cleaned(self, temporaries, foreign):
        self.assertFalse(any(os.path.lexists(p) for p in temporaries))
        self.assertTrue(all(p.read_bytes() == b"kept" for p in foreign))
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_resume_removes_what_killed_writes_left(self):
        self.install(1)
        transaction = self.interrupt_second_install()
        foreign, temporaries = self.foreign_files(), self.temporaries()
        self.assertNotIn("cleanup_pending", self.finish(transaction, rollback=False))
        self.assert_installed(2)
        self.assert_cleaned(temporaries, foreign)

    def test_rollback_removes_what_killed_writes_left(self):
        self.install(1)
        transaction = self.interrupt_second_install()
        foreign, temporaries = self.foreign_files(), self.temporaries()
        self.assertNotIn("cleanup_pending", self.finish(transaction, rollback=True))
        self.assert_installed(1)
        self.assert_cleaned(temporaries, foreign)

    def test_install_removes_what_killed_writes_left(self):
        self.install(1)
        foreign, temporaries = self.foreign_files(), self.temporaries()
        self.install(1)
        self.assert_cleaned(temporaries, foreign)
        temporaries = self.temporaries()
        self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assert_cleaned(temporaries, foreign)

    def test_unsafe_temporary_refuses_install_and_is_kept_after_commit(self):
        self.install(1)
        unsafe = {"tmp_cfg1": 0o640}
        paths = self.temporaries(unsafe)
        with self.assertRaisesRegex(REFUSED, "Unsafe installer temporary"):
            self.install(2, json.dumps(self.snapshot))
        self.assert_installed(1)
        self.assertTrue(all(os.path.lexists(p) for p in paths))
        self.assertEqual(list(self.installer.staging.iterdir()), [])
        for path in paths:
            path.unlink()
        transaction = self.interrupt_second_install()
        paths = self.temporaries(unsafe)
        result = self.finish(transaction, rollback=False)
        self.assertTrue(result.pop("cleanup_pending"))
        self.assertEqual(
            result, {"state": "activation_pending", "installation": self.package(2)[0]}
        )
        self.assertTrue(all(os.path.lexists(p) for p in paths))
        self.assertEqual(len(list(self.installer.staging.iterdir())), 1)
        paths[1].chmod(0o644)
        self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assertFalse(any(os.path.lexists(p) for p in paths))
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_inspect_reports_real_state(self):
        self.assertEqual(
            self.installer.inspect(), {"architecture": "arm64", "state": "absent"}
        )
        self.install(1)
        metadata = self.package(1)[0]
        self.installer.helper_process.return_value = True
        self.assertEqual(
            self.installer.inspect(), {"state": "active", "installation": metadata}
        )
        self.installer.helper_process.return_value = False
        self.installer.socket.parent.mkdir(parents=True)
        self.installer.socket.write_bytes(b"")
        self.assertEqual(
            self.installer.inspect(), {"state": "active", "installation": metadata}
        )
        self.installer.socket.unlink()
        helper = self.installer.bin / "egresslab-helper"
        helper.write_bytes(b"replaced outside the installer")
        self.assertEqual(
            self.installer.inspect(), {"state": "modified", "installation": metadata}
        )
        self.installer.receipt.unlink()
        self.assertEqual(
            self.installer.inspect(), {"architecture": "arm64", "state": "unmanaged"}
        )

    def test_inspect_reports_any_departure_as_modified(self):
        self.install(1)
        metadata = self.package(1)[0]
        helper = self.installer.bin / "egresslab-helper"
        original = helper.read_bytes()
        spare = self.root / "spare"

        def symlink():
            MODULE["atomic_write"](spare, original, 0o755)
            helper.unlink()
            helper.symlink_to(spare)

        def replace(make):
            helper.unlink()
            make(helper)

        departures = {
            "mode": lambda: helper.chmod(0o700),
            "missing": helper.unlink,
            "symlink": symlink,
            "hard link": lambda: os.link(helper, spare),
            "fifo": lambda: replace(os.mkfifo),
            "directory": lambda: replace(os.mkdir),
            "unsafe bin directory": lambda: self.installer.bin.chmod(0o775),
        }
        for departure, apply in departures.items():
            with self.subTest(departure=departure):
                apply()
                try:
                    self.assertEqual(
                        self.installer.inspect(),
                        {"state": "modified", "installation": metadata},
                    )
                finally:
                    self.installer.bin.chmod(0o755)
                    if helper.is_dir() and not helper.is_symlink():
                        helper.rmdir()
                    else:
                        helper.unlink(missing_ok=True)
                    spare.unlink(missing_ok=True)
                    MODULE["atomic_write"](helper, original, 0o755)
                self.assertEqual(
                    self.installer.inspect()["state"], "activation_pending"
                )

    def test_machine_id_size_limit(self):
        (self.root / "etc/machine-id").write_text(
            "b" * 32 + "\n" * MODULE["MACHINE_ID_LIMIT"]
        )
        self.install(1)
        with self.assertRaisesRegex(REFUSED, "Invalid guest machine ID"):
            self.install(2, json.dumps(self.snapshot))
        self.assert_installed(1)

    def test_snapshot_size_limit(self):
        read_snapshot, limit = MODULE["read_snapshot"], MODULE["MAX_SNAPSHOT"]
        self.assertEqual(read_snapshot(io.BytesIO(b"x" * limit)), b"x" * limit)
        with self.assertRaisesRegex(REFUSED, "exceeds size limit"):
            read_snapshot(io.BytesIO(b"x" * (limit + 1)))

    def test_scan_requires_every_runtime_tool(self):
        installer = Installer(self.root, "arm64", os.geteuid())
        for missing in ("sysctl", "ss", "cat", "setpriv", "nsenter"):

            def which(name, path, missing=missing):
                return None if name == missing else f"/usr/bin/{name}"

            with self.subTest(missing=missing), mock.patch.object(
                MODULE["shutil"], "which", which
            ), mock.patch.object(MODULE["subprocess"], "run") as run:
                with self.assertRaisesRegex(
                    REFUSED, f"Missing runtime dependency: {missing}$"
                ):
                    installer.scan(self.root / "egresslab-lab-recover")
                run.assert_not_called()

    def test_release_verifier_must_be_trusted(self):
        load = MODULE["load_verifier"]
        directory = self.root / "tools"
        directory.mkdir(mode=0o755)
        verifier = directory / "verify-release.py"
        verifier.write_bytes(
            Path(MODULE["__file__"]).with_name("verify-release.py").read_bytes()
        )
        verifier.chmod(0o644)
        owners = {os.geteuid()}
        self.assertIs(load(verifier, owners)["VerificationError"].__base__, ValueError)
        for path, mode in (
            (verifier, 0o664),
            (verifier, 0o646),
            (directory, 0o775),
            (directory, 0o757),
        ):
            with self.subTest(path=path.name, mode=oct(mode)):
                original = path.stat().st_mode & 0o777
                path.chmod(mode)
                try:
                    with self.assertRaisesRegex(
                        ValueError, "Untrusted release verifier"
                    ):
                        load(verifier, owners)
                finally:
                    path.chmod(original)
        with self.assertRaisesRegex(ValueError, "Untrusted release verifier"):
            load(verifier, {os.geteuid() + 1})
        link = directory / "linked.py"
        link.symlink_to(verifier)
        with self.assertRaises(OSError):
            load(link, owners)
        with mock.patch.dict(load.__globals__, {"MAX_VERIFIER": 64}):
            with self.assertRaisesRegex(ValueError, "Untrusted release verifier"):
                load(verifier, owners)

    def test_maintenance_lock_refuses_second_writer(self):
        lock = self.installer.maintenance / "maintenance.lock"
        with self.installer.lock(lock):
            with self.assertRaisesRegex(REFUSED, "Runtime is busy"):
                with self.installer.lock(lock):
                    self.fail("second writer acquired maintenance lock")


AGENT = "agent"
NOLOGIN = "/usr/sbin/nologin"
PROBE, PROXY, RELAY = "egresslab-probe", "egresslab-proxy", "egresslab-relay"
PIN = "9.9.9.9"
KEY = b"ab" * 32
OTHER_KEY = b"cd" * 32


def fingerprint(key):
    return hashlib.sha256(bytes.fromhex(key.decode())).hexdigest()


class ProvisionTests(RuntimeFixture):
    def setUp(self):
        super().setUp()
        self.users, self.grouplists, self.groups = {}, {}, {}
        self.commands, self.useradd_fails, self.useradd_skips, self.next_id = (
            [],
            set(),
            set(),
            999,
        )
        self.pin_checks, self.pin_check_fails, self.pin_check_output = [], False, None
        self.add_account(AGENT, 1000, 1000, "/bin/bash")
        nologin = self.root / NOLOGIN.removeprefix("/")
        nologin.parent.mkdir(parents=True, exist_ok=True)
        nologin.write_bytes(b"")
        self.accounts()

    def add_account(
        self, name, uid, gid, shell=NOLOGIN, groups=None, group=None, members=()
    ):
        self.users[name] = SimpleNamespace(
            pw_name=name, pw_uid=uid, pw_gid=gid, pw_shell=shell
        )
        self.grouplists[name] = [gid] if groups is None else groups
        self.groups.setdefault(
            gid,
            SimpleNamespace(gr_name=group or name, gr_gid=gid, gr_mem=list(members)),
        )

    def accounts(self):
        def getpwnam(name):
            if name not in self.users:
                raise KeyError(name)
            return self.users[name]

        def getgrgid(gid):
            if gid not in self.groups:
                raise KeyError(gid)
            return self.groups[gid]

        def getgrnam(name):
            for group in self.groups.values():
                if group.gr_name == name:
                    return group
            raise KeyError(name)

        real_which = shutil.which

        def which(command, path=None):
            return (
                "/usr/sbin/useradd"
                if command == "useradd"
                else real_which(command, path=path)
            )

        def run(argv, **kwargs):
            if argv[1:2] == ["check-multi-probe-pin"]:
                path = Path(argv[2])
                info = path.lstat()
                self.pin_checks.append((path, info.st_mode & 0o777, path.read_bytes()))
                if self.pin_check_fails:
                    raise subprocess.CalledProcessError(1, argv)
                output = self.pin_check_output or path.read_bytes().removesuffix(b"\n")
                return subprocess.CompletedProcess(argv, 0, stdout=output + b"\n")
            self.commands.append(list(argv))
            name = argv[-1]
            if name in self.useradd_fails:
                raise subprocess.CalledProcessError(1, argv)
            if name in self.useradd_skips:
                return subprocess.CompletedProcess(argv, 0)
            self.add_account(
                name, self.next_id, self.next_id, argv[argv.index("--shell") + 1]
            )
            self.next_id -= 1
            return subprocess.CompletedProcess(argv, 0)

        names = Installer.provision_workers_status.__globals__
        for patcher in (
            mock.patch.dict(
                names,
                {
                    "pwd": SimpleNamespace(
                        getpwnam=getpwnam, getpwall=lambda: list(self.users.values())
                    ),
                    "grp": SimpleNamespace(getgrgid=getgrgid, getgrnam=getgrnam),
                },
            ),
            mock.patch.object(
                os, "getgrouplist", lambda name, gid: self.grouplists[name]
            ),
            mock.patch.object(shutil, "which", which),
            mock.patch.object(subprocess, "run", run),
        ):
            patcher.start()
            self.addCleanup(patcher.stop)

    def vault_dir(self, base):
        directory = base / "vault"
        directory.mkdir(mode=0o700, exist_ok=True)
        directory.chmod(0o700)
        return directory

    def vault_file(self, path, data, mode=0o600):
        path.write_bytes(data)
        path.chmod(mode)

    def vault_key(self):
        self.vault_file(
            self.vault_dir(self.installer.config) / "wg-vault.key", b"k" * 32
        )

    def prepare(self, runtime_id=None, approved=True):
        return self.installer.provision(
            "prepare-provisioning", AGENT, runtime_id or self.runtime_id, approved
        )

    def pair(self, key=KEY, expected=None, runtime_id=None, approved=True):
        return self.installer.provision(
            "pair",
            AGENT,
            runtime_id or self.runtime_id,
            approved,
            key + b"\n",
            expected or fingerprint(key),
        )

    def ready_to_pair(self):
        self.install(1)
        self.prepare()
        self.vault_key()

    def useradds(self):
        return [argv[-1] for argv in self.commands]

    def test_provision_vault_is_uninitialized(self):
        self.assertEqual(self.installer.provision_vault_status(), "uninitialized")

    def test_provision_vault_requires_recovery_without_key(self):
        data = self.vault_dir(self.installer.state) / "wg-vault.json"
        self.vault_file(data, b"existing vault")
        self.assertEqual(self.installer.provision_vault_status(), "recovery_required")
        self.assertEqual(data.read_bytes(), b"existing vault")

    def test_provision_vault_rejects_invalid_key_size(self):
        self.vault_file(
            self.vault_dir(self.installer.config) / "wg-vault.key", b"invalid"
        )
        with self.assertRaisesRegex(
            REFUSED, "Invalid provisioning file size: wg-vault.key"
        ):
            self.installer.provision_vault_status()

    def test_provision_vault_with_a_key(self):
        self.vault_key()
        self.assertEqual(self.installer.provision_vault_status(), "key_present")
        self.vault_file(self.vault_dir(self.installer.state) / "wg-vault.json", b"{}")
        self.assertEqual(self.installer.provision_vault_status(), "key_present")

    def test_provision_status_on_a_verified_stopped_runtime(self):
        self.install(1)
        self.add_account(PROBE, 990, 990)
        self.assertEqual(
            self.installer.provision_status(AGENT),
            {
                "installation_state": "activation_pending",
                "runtime_id": self.runtime_id,
                "workers": {
                    PROBE: {"state": "present", "uid": 990, "gid": 990},
                    PROXY: {"state": "missing"},
                    RELAY: {"state": "missing"},
                },
                "vault": "uninitialized",
                "multi_probe_pin": "missing",
                "authenticated": False,
                "activation_allowed": False,
            },
        )

    def test_provision_status_refuses_a_runtime_not_ready(self):
        with self.assertRaisesRegex(REFUSED, "not absent"):
            self.installer.provision_status(AGENT)

        self.install(1)
        self.installer.helper_process.return_value = True
        with self.assertRaisesRegex(REFUSED, "not active"):
            self.installer.provision_status(AGENT)
        self.installer.helper_process.return_value = False

        helper = self.installer.bin / "egresslab-helper"
        original = helper.read_bytes()
        MODULE["atomic_write"](helper, b"changed", 0o755)
        with self.assertRaisesRegex(REFUSED, "not modified"):
            self.installer.provision_status(AGENT)
        MODULE["atomic_write"](helper, original, 0o755)

        self.interrupt_second_install()
        with self.assertRaisesRegex(REFUSED, "not interrupted"):
            self.installer.provision_status(AGENT)

    def test_provision_status_refuses_an_unknown_agent(self):
        self.install(1)
        with self.assertRaisesRegex(REFUSED, "Unknown agent user: nobody-here"):
            self.installer.provision_status("nobody-here")

    def test_provision_workers_refuse_shared_ids(self):
        self.install(1)
        cases = {
            "probe shares the agent UID": [(PROBE, 1000, 990)],
            "probe shares the agent GID": [(PROBE, 990, 1000)],
            "proxy shares the probe UID": [(PROBE, 990, 990), (PROXY, 990, 991)],
            "proxy shares the probe GID": [(PROBE, 990, 990), (PROXY, 991, 990)],
            "root worker": [(PROBE, 0, 990)],
        }
        for case, workers in cases.items():
            with self.subTest(case=case):
                for name in (PROBE, PROXY, RELAY):
                    self.users.pop(name, None)
                for worker in workers:
                    self.add_account(*worker)
                with self.assertRaisesRegex(
                    REFUSED, "Conflicting worker identity|is shared"
                ):
                    self.installer.provision_status(AGENT)
                with self.assertRaisesRegex(
                    REFUSED, "Conflicting worker identity|is shared"
                ):
                    self.prepare()
                self.assertEqual(self.commands, [])

    def test_provision_workers_refuse_an_id_another_account_uses(self):
        self.install(1)
        self.add_account(PROBE, 990, 990)
        self.add_account("backup", 990, 34, "/usr/sbin/nologin")
        with self.assertRaisesRegex(REFUSED, f"Worker UID is shared: {PROBE}"):
            self.prepare()
        self.users["backup"].pw_uid = 34
        self.users["backup"].pw_gid = 990
        with self.assertRaisesRegex(REFUSED, f"Worker primary GID is shared: {PROBE}"):
            self.prepare()
        self.assertEqual(self.commands, [])

    def test_provision_workers_refuse_an_interactive_shell(self):
        self.install(1)
        self.add_account(PROXY, 991, 991, shell="/bin/bash")
        with self.assertRaisesRegex(REFUSED, f"Interactive worker shell: {PROXY}"):
            self.installer.provision_status(AGENT)

    def test_provision_workers_refuse_supplementary_groups(self):
        self.install(1)
        self.add_account(PROBE, 990, 990, groups=[990, 27])
        with self.assertRaisesRegex(
            REFUSED, f"Worker has supplementary groups: {PROBE}"
        ):
            self.installer.provision_status(AGENT)

    def test_provision_workers_require_a_dedicated_group(self):
        self.install(1)
        cases = {
            "group named otherwise": (
                dict(group="workers"),
                "Worker requires a dedicated group",
            ),
            "group with another member": (
                dict(members=(PROBE, "alice")),
                "Worker group contains another user",
            ),
        }
        for case, (group, message) in cases.items():
            with self.subTest(case=case):
                self.users.pop(PROBE, None)
                self.groups.pop(990, None)
                self.add_account(PROBE, 990, 990, **group)
                with self.assertRaisesRegex(REFUSED, f"{message}: {PROBE}"):
                    self.prepare()
        self.groups.pop(990)
        with self.assertRaisesRegex(
            REFUSED, f"Worker requires a dedicated group: {PROBE}"
        ):
            self.prepare()
        self.assertEqual(self.commands, [])

    def test_provision_vault_refuses_an_unsafe_key(self):
        key = self.vault_dir(self.installer.config) / "wg-vault.key"
        for mode in (0o644, 0o640, 0o400):
            with self.subTest(mode=oct(mode)):
                self.vault_file(key, b"k" * 32, mode)
                with self.assertRaisesRegex(
                    REFUSED, "Unsafe provisioning file: wg-vault.key"
                ):
                    self.installer.provision_vault_status()
        key.chmod(0o600)
        os.link(key, self.root / "spare")
        with self.assertRaisesRegex(REFUSED, "Unsafe provisioning file: wg-vault.key"):
            self.installer.provision_vault_status()

    def test_provision_vault_refuses_an_unsafe_directory(self):
        target = self.root / "elsewhere"
        target.mkdir(mode=0o700)
        target.chmod(0o700)
        link = self.installer.config / "vault"
        link.symlink_to(target)
        with self.assertRaisesRegex(REFUSED, "Unsafe installation directory"):
            self.installer.provision_vault_status()
        link.unlink()
        self.vault_dir(self.installer.config).chmod(0o755)
        with self.assertRaisesRegex(REFUSED, "Vault directory must be mode 0700"):
            self.installer.provision_vault_status()

    def test_provision_vault_reports_a_pending_import(self):
        self.vault_key()
        data = self.vault_dir(self.installer.state)
        self.vault_file(data / "wg-vault.json", b"{}")
        self.vault_file(data / "import.conf", b"[Interface]")
        self.assertEqual(self.installer.provision_vault_status(), "pending_import")

    def test_provision_status_changes_nothing(self):
        self.install(1)
        self.vault_key()
        self.vault_file(self.vault_dir(self.installer.state) / "wg-vault.json", b"{}")
        self.add_account(PROBE, 990, 990)
        before = self.tree()
        self.assertEqual(self.installer.provision_status(AGENT)["vault"], "key_present")
        self.assertEqual(self.tree(), before)
        self.add_account(PROXY, 991, 991, shell="/bin/sh")
        with self.assertRaises(REFUSED):
            self.installer.provision_status(AGENT)
        self.assertEqual(self.tree(), before)
        self.assertFalse((self.installer.state / "vault/vault.lock").exists())

    def test_prepare_creates_the_missing_workers_and_the_private_directories(self):
        self.install(1)
        status = self.prepare()
        self.assertEqual(
            self.commands,
            [
                [
                    "/usr/sbin/useradd",
                    "--system",
                    "--user-group",
                    "--no-create-home",
                    "--shell",
                    NOLOGIN,
                    name,
                ]
                for name in (PROBE, PROXY, RELAY)
            ],
        )
        self.assertEqual(
            status["workers"],
            {
                PROBE: {"state": "present", "uid": 999, "gid": 999},
                PROXY: {"state": "present", "uid": 998, "gid": 998},
                RELAY: {"state": "present", "uid": 997, "gid": 997},
            },
        )
        self.assertEqual(status["vault"], "uninitialized")
        self.assertFalse(status["activation_allowed"])
        for directory in (
            self.installer.config / "vault",
            self.installer.state / "vault",
            self.installer.state / "transport",
        ):
            info = directory.lstat()
            self.assertTrue(MODULE["stat"].S_ISDIR(info.st_mode))
            self.assertEqual(info.st_mode & 0o777, 0o700)
            self.assertEqual(info.st_uid, os.geteuid())
        self.assertEqual(self.installer.config.lstat().st_mode & 0o777, 0o755)
        self.assertEqual(list((self.installer.state / "vault").iterdir()), [])
        self.assertEqual(list((self.installer.state / "transport").iterdir()), [])
        self.installer.scan.assert_called_with(
            self.installer.bin / "egresslab-lab-recover"
        )

    def test_prepare_keeps_an_existing_worker_as_it_is(self):
        self.install(1)
        self.add_account(PROBE, 990, 990, shell="/bin/false")
        kept = dict(vars(self.users[PROBE]))
        self.prepare()
        self.assertEqual(self.useradds(), [PROXY, RELAY])
        self.assertEqual(vars(self.users[PROBE]), kept)
        self.prepare()
        self.assertEqual(self.useradds(), [PROXY, RELAY])

    def test_prepare_resumes_after_useradd_fails_midway(self):
        self.install(1)
        self.useradd_fails.add(PROXY)
        with self.assertRaises(subprocess.CalledProcessError):
            self.prepare()
        created = dict(vars(self.users[PROBE]))
        self.assertNotIn(PROXY, self.users)
        self.assertFalse((self.installer.state / "vault").exists())
        self.assertFalse((self.installer.state / "transport").exists())
        self.useradd_fails.clear()
        self.prepare()
        self.assertEqual(self.useradds(), [PROBE, PROXY, PROXY, RELAY])
        self.assertEqual(vars(self.users[PROBE]), created)

    def test_prepare_refuses_a_worker_useradd_did_not_make(self):
        self.install(1)
        self.useradd_skips.add(PROXY)
        with self.assertRaisesRegex(REFUSED, "Worker provisioning incomplete"):
            self.prepare()
        self.assertFalse((self.installer.state / "vault").exists())
        self.assertFalse((self.installer.state / "transport").exists())

    def test_prepare_refuses_a_group_already_named_for_a_worker(self):
        self.install(1)
        self.groups[500] = SimpleNamespace(gr_name=PROBE, gr_gid=500, gr_mem=[])
        with self.assertRaisesRegex(
            REFUSED, f"Existing group requires manual review: {PROBE}"
        ):
            self.prepare()
        self.assertEqual(self.commands, [])

    def test_prepare_refuses_without_useradd_or_nologin(self):
        self.install(1)
        (self.root / NOLOGIN.removeprefix("/")).unlink()
        with self.assertRaisesRegex(REFUSED, "Missing nologin shell"):
            self.prepare()
        with mock.patch.object(shutil, "which", lambda command, path=None: None):
            with self.assertRaisesRegex(REFUSED, "Missing runtime dependency: useradd"):
                self.prepare()
        self.assertEqual(self.commands, [])

    def test_prepare_keeps_an_existing_vault_key(self):
        self.install(1)
        self.vault_key()
        key = self.installer.config / "vault/wg-vault.key"
        before = key.lstat()
        self.assertEqual(self.prepare()["vault"], "key_present")
        self.assertEqual(key.read_bytes(), b"k" * 32)
        self.assertEqual(
            (key.lstat().st_ino, key.lstat().st_mtime_ns),
            (before.st_ino, before.st_mtime_ns),
        )

    def test_prepare_refuses_runtime_state_or_history(self):
        self.install(1)
        for name in ("wg-vault.json", "import.conf"):
            with self.subTest(name=name):
                path = self.vault_dir(self.installer.state) / name
                self.vault_file(path, b"{}")
                with self.assertRaisesRegex(
                    REFUSED, f"Existing runtime state requires review: {name}"
                ):
                    self.prepare()
                path.unlink()
        self.assertEqual(self.commands, [])

    def activate(self):
        self.vault_file(
            self.vault_dir(self.installer.state) / "helper-epochs.json", b"{}"
        )

    def test_inspect_reports_an_activated_runtime(self):
        self.install(1)
        self.activate()
        metadata = self.package(1)[0]
        self.assertEqual(
            self.installer.inspect(), {"state": "activated", "installation": metadata}
        )
        self.installer.helper_process.return_value = True
        self.assertEqual(self.installer.inspect()["state"], "active")
        self.installer.helper_process.return_value = False
        helper = self.installer.bin / "egresslab-helper"
        MODULE["atomic_write"](helper, b"changed", 0o755)
        self.assertEqual(self.installer.inspect()["state"], "modified")

    def test_an_activated_runtime_reports_status_and_refuses_provisioning(self):
        self.ready_to_pair()
        self.pair()
        self.activate()
        self.commands.clear()
        status = self.installer.provision_status(AGENT)
        self.assertEqual(
            (status["installation_state"], status["vault"]),
            ("activated", "key_present"),
        )
        before = self.tree()
        for operation in (self.prepare, self.pair, self.set_pin):
            with self.assertRaisesRegex(
                REFUSED, "Expected a stopped, verified runtime, not activated"
            ):
                operation()
        with self.assertRaisesRegex(
            REFUSED, "Existing runtime state requires review: helper-epochs.json"
        ):
            with mock.patch.object(
                Installer, "inspect", return_value={"state": "activation_pending"}
            ):
                self.installer.require_fresh_provisioning(self.runtime_id)
        self.assertEqual(self.tree(), before)
        self.assertEqual((self.commands, self.pin_checks), ([], []))

    def set_pin(self, address=PIN, runtime_id=None, approved=True):
        return self.installer.provision(
            "set-multi-probe-pin",
            None,
            runtime_id or self.runtime_id,
            approved,
            address=address,
        )

    def test_set_pin_configures_the_file(self):
        self.install(1)
        self.assertEqual(
            self.set_pin(),
            {
                "runtime_id": self.runtime_id,
                "pin_state": "configured",
                "authenticated": False,
                "activation_allowed": False,
            },
        )
        path = self.installer.config / "multi-probe-pin"
        self.assertEqual(path.read_bytes(), PIN.encode() + b"\n")
        info = path.lstat()
        self.assertEqual(
            (info.st_mode & 0o777, info.st_uid, info.st_nlink), (0o600, os.geteuid(), 1)
        )
        [(staged, mode, data)] = self.pin_checks
        self.assertEqual(staged.name, "multi-probe-pin")
        self.assertEqual(staged.parent.parent, self.installer.config)
        self.assertTrue(staged.parent.name.startswith(".multi-probe-pin."))
        self.assertEqual((mode, data), (0o600, PIN.encode() + b"\n"))
        self.assertEqual(
            sorted(p.name for p in self.installer.config.iterdir()),
            ["installation.json", "multi-probe-pin"],
        )
        self.add_account(PROBE, 990, 990)
        self.add_account(PROXY, 991, 991)
        self.assertEqual(
            self.installer.provision_status(AGENT)["multi_probe_pin"], "present"
        )

    def test_set_pin_again_changes_nothing(self):
        self.install(1)
        self.set_pin()
        before = self.tree()
        self.assertEqual(self.set_pin()["pin_state"], "unchanged")
        self.assertEqual(self.tree(), before)
        self.assertEqual(
            self.pin_checks[-1][0], self.installer.config / "multi-probe-pin"
        )

    def test_set_pin_refuses_another_address(self):
        self.install(1)
        self.set_pin()
        before = self.tree()
        with self.assertRaisesRegex(
            REFUSED, "Runtime already has another multi-probe pin"
        ):
            self.set_pin("9.9.9.10")
        self.assertEqual(self.tree(), before)

    def test_set_pin_refuses_a_malformed_address(self):
        self.install(1)
        with self.installer.lock(self.installer.maintenance / "maintenance.lock"):
            pass
        before = self.tree()
        for address in (
            "",
            "9.9.9",
            "09.9.9.9",
            " 9.9.9.9",
            "9.9.9.9\n",
            "9.9.9.9:443",
            "::1",
            "ident.me",
        ):
            with self.subTest(address=address):
                with self.assertRaisesRegex(REFUSED, "Invalid multi-probe pin address"):
                    self.set_pin(address)
        self.assertEqual(self.tree(), before)
        self.assertEqual(self.pin_checks, [])

    def test_set_pin_keeps_nothing_the_helper_refuses(self):
        self.install(1)
        before = self.tree()
        self.pin_check_fails = True
        with self.assertRaises(subprocess.CalledProcessError):
            self.set_pin()
        self.pin_check_fails, self.pin_check_output = False, b"9.9.9.10"
        with self.assertRaisesRegex(REFUSED, "Helper read another multi-probe pin"):
            self.set_pin()
        after = self.tree()
        self.assertEqual({path for path in after if "multi-probe-pin" in path}, set())
        self.assertEqual(len(self.pin_checks), 2)
        self.assertEqual(
            {
                path
                for path in before.keys() | after.keys()
                if before.get(path) != after.get(path)
            },
            {"etc/egresslab"},
        )

    def test_set_pin_refuses_an_unsafe_existing_file(self):
        self.install(1)
        path = self.installer.config / "multi-probe-pin"
        path.write_bytes(PIN.encode() + b"\n")
        path.chmod(0o644)
        with self.assertRaisesRegex(REFUSED, "Unsafe file owner, type or permissions"):
            self.set_pin()
        self.assertEqual(self.pin_checks, [])

    def test_set_pin_requires_approval_and_the_runtime(self):
        self.install(1)
        before = self.tree()
        with self.assertRaisesRegex(REFUSED, "Explicit provisioning approval required"):
            self.set_pin(approved=False)
        with self.assertRaisesRegex(REFUSED, "Runtime identity mismatch"):
            self.set_pin(runtime_id="runtime_" + "f" * 32)
        with self.installer.lock(self.installer.maintenance / "maintenance.lock"):
            with self.assertRaisesRegex(REFUSED, "Runtime is busy: maintenance.lock"):
                self.set_pin()
        self.assertNotIn("etc/egresslab/multi-probe-pin", self.tree())
        self.assertEqual(self.pin_checks, [])
        self.assertEqual(before.keys() - self.tree().keys(), set())

    def test_prepare_refuses_a_symlinked_vault_directory(self):
        self.install(1)
        target = self.root / "elsewhere"
        target.mkdir(mode=0o700)
        target.chmod(0o700)
        for base in (self.installer.config, self.installer.state):
            with self.subTest(base=base.name):
                link = base / "vault"
                link.symlink_to(target)
                with self.assertRaisesRegex(REFUSED, "Unsafe installation directory"):
                    self.prepare()
                link.unlink()
        self.assertEqual(list(target.iterdir()), [])

    def test_prepare_refuses_a_running_helper(self):
        self.install(1)
        self.installer.check_processes = Installer.check_processes.__get__(
            self.installer
        )
        self.installer.socket.parent.mkdir(parents=True)
        self.installer.socket.write_bytes(b"")
        with self.assertRaisesRegex(REFUSED, "Expected a stopped, verified runtime"):
            self.prepare()
        self.installer.socket.unlink()
        self.installer.helper_process.return_value = True
        with self.assertRaisesRegex(REFUSED, "Expected a stopped, verified runtime"):
            self.prepare()
        self.installer.helper_process.return_value = False
        with mock.patch.object(
            Installer, "inspect", return_value={"state": "activation_pending"}
        ):
            self.installer.helper_process.return_value = True
            with self.assertRaisesRegex(REFUSED, "Stop the old helper"):
                self.installer.require_fresh_provisioning(self.runtime_id)
        self.assertEqual(self.commands, [])

    def test_prepare_and_pair_refuse_another_runtime(self):
        self.ready_to_pair()
        other = "runtime_" + "f" * 32
        for operation in (
            lambda: self.prepare(runtime_id=other),
            lambda: self.pair(runtime_id=other),
        ):
            with self.assertRaisesRegex(REFUSED, "Runtime identity mismatch"):
                operation()
        with self.assertRaisesRegex(REFUSED, "Invalid runtime ID"):
            self.prepare(runtime_id="runtime_x")
        self.assertFalse((self.installer.config / "helper-auth.pub").exists())

    def test_pair_configures_the_key(self):
        self.ready_to_pair()
        self.assertEqual(
            self.pair(),
            {
                "runtime_id": self.runtime_id,
                "pairing_state": "configured",
                "public_key_sha256": fingerprint(KEY),
                "authenticated": False,
                "activation_allowed": False,
            },
        )
        paired = self.installer.config / "helper-auth.pub"
        self.assertEqual(paired.read_bytes(), KEY + b"\n")
        info = paired.lstat()
        self.assertEqual(
            (info.st_mode & 0o777, info.st_uid, info.st_nlink), (0o600, os.geteuid(), 1)
        )

    def test_pair_accepts_either_case_and_writes_lowercase(self):
        self.ready_to_pair()
        upper = KEY.upper()
        self.assertEqual(
            self.pair(upper, expected=fingerprint(KEY))["pairing_state"], "configured"
        )
        self.assertEqual(
            (self.installer.config / "helper-auth.pub").read_bytes(), KEY + b"\n"
        )

    def test_pair_refuses_a_malformed_key(self):
        self.ready_to_pair()
        cases = {
            b"ab" * 31: "Invalid Ed25519 public key",
            b"zz" * 32: "Invalid Ed25519 public key",
            b"": "Invalid Ed25519 public key",
            b"ab" * 32 + b"0": "Invalid Ed25519 public key",
            b"ab" * 16 + b" " + b"ab" * 16: "Invalid Ed25519 public key",
            b"ab" * 32 + b" " * 70: "Public key exceeds size limit",
        }
        for key, message in cases.items():
            with self.subTest(key=key[:8]):
                with self.assertRaisesRegex(REFUSED, message):
                    self.installer.provision(
                        "pair", AGENT, self.runtime_id, True, key, fingerprint(KEY)
                    )
        self.assertFalse((self.installer.config / "helper-auth.pub").exists())

    def test_pair_refuses_a_fingerprint_that_does_not_match(self):
        self.ready_to_pair()
        with self.assertRaisesRegex(REFUSED, "Controller fingerprint mismatch"):
            self.pair(expected=fingerprint(OTHER_KEY))
        with self.assertRaisesRegex(REFUSED, "Controller fingerprint mismatch"):
            self.pair(expected=hashlib.sha256(KEY).hexdigest())
        with self.assertRaisesRegex(REFUSED, "Invalid expected fingerprint"):
            self.pair(expected=fingerprint(KEY).upper())
        self.assertFalse((self.installer.config / "helper-auth.pub").exists())

    def test_pair_again_changes_nothing(self):
        self.ready_to_pair()
        self.pair()
        before = self.tree()
        self.assertEqual(self.pair()["pairing_state"], "unchanged")
        self.assertEqual(self.tree(), before)

    def test_pair_refuses_another_controller_key(self):
        self.ready_to_pair()
        self.pair()
        paired = self.installer.config / "helper-auth.pub"
        before = paired.lstat()
        with self.assertRaisesRegex(
            REFUSED, "Runtime is paired with another controller key"
        ):
            self.pair(OTHER_KEY)
        self.assertEqual(paired.read_bytes(), KEY + b"\n")
        self.assertEqual(paired.lstat().st_mtime_ns, before.st_mtime_ns)

    def test_pair_requires_the_vault_key_and_the_workers(self):
        self.install(1)
        self.prepare()
        with self.assertRaisesRegex(REFUSED, "Vault key is not initialized"):
            self.pair()
        self.vault_key()
        self.users.pop(PROXY)
        with self.assertRaisesRegex(REFUSED, "Prepare the worker accounts first"):
            self.pair()
        self.assertFalse((self.installer.config / "helper-auth.pub").exists())

    def test_provisioning_requires_approval(self):
        self.install(1)
        before = self.tree()
        with self.assertRaisesRegex(REFUSED, "Explicit provisioning approval required"):
            self.prepare(approved=False)
        self.vault_key()
        with self.assertRaisesRegex(REFUSED, "Explicit provisioning approval required"):
            self.pair(approved=False)
        self.assertEqual(self.commands, [])
        self.assertNotIn("etc/egresslab/helper-auth.pub", self.tree())
        self.assertNotIn("var/lib/egresslab/vault", before)

    def test_provisioning_refuses_a_held_maintenance_lock(self):
        self.ready_to_pair()
        with self.installer.lock(self.installer.maintenance / "maintenance.lock"):
            for operation in (self.prepare, self.pair):
                with self.assertRaisesRegex(
                    REFUSED, "Runtime is busy: maintenance.lock"
                ):
                    operation()
        with self.installer.lock(self.installer.state / "vault/vault.lock"):
            with self.assertRaisesRegex(REFUSED, "Runtime is busy: vault.lock"):
                self.pair()
        self.assertFalse((self.installer.config / "helper-auth.pub").exists())

    def test_provisioning_refuses_an_interrupted_installation(self):
        self.install(1)
        self.interrupt_second_install()
        for operation in (self.prepare, self.pair):
            with self.assertRaisesRegex(
                REFUSED, "Expected a stopped, verified runtime"
            ):
                operation()
        self.assertEqual(self.commands, [])

    def test_provisioning_writes_only_its_directories_and_the_pairing(self):
        self.install(1)
        before = self.tree()
        self.prepare()
        self.vault_key()
        self.pair()
        after = self.tree()
        changed = {
            path
            for path in before.keys() | after.keys()
            if before.get(path) != after.get(path)
        }
        self.assertEqual(
            changed,
            {
                "etc/egresslab",
                "etc/egresslab/vault",
                "etc/egresslab/vault/wg-vault.key",
                "etc/egresslab/helper-auth.pub",
                "var/lib/egresslab",
                "var/lib/egresslab/vault",
                "var/lib/egresslab/vault/vault.lock",
                "var/lib/egresslab/transport",
            },
        )
        self.assertEqual(after["var/lib/egresslab/maintenance/maintenance.lock"][2], 0)

    def recover(self, key=KEY, runtime_id=None):
        return self.installer.provision_recovery_status(
            AGENT, runtime_id or self.runtime_id, fingerprint(key)
        )

    def assert_recovery(self, next_action, key=KEY, **expected):
        before = self.tree()
        result = self.recover(key)
        self.assertEqual(self.tree(), before)
        self.assertEqual(result["next_action"], next_action)
        self.assertEqual(
            (result["activation_allowed"], result["host_authority_checked"]),
            (False, False),
        )
        for name, value in expected.items():
            self.assertEqual(result[name], value, name)
        return result

    def pin_stage(self, name=".multi-probe-pin.abcd_123", data=b"8.8.8.8\n"):
        stage = self.installer.config / name
        stage.mkdir(mode=0o700)
        stage.chmod(0o700)
        if data is not None:
            self.vault_file(stage / "multi-probe-pin", data)
        return stage

    def test_recovery_follows_an_interrupted_provisioning(self):
        self.install(1)
        (self.installer.maintenance / "maintenance.lock").unlink()
        self.assert_recovery(
            "prepare-provisioning", installation_state="activation_pending"
        )
        self.assertFalse((self.installer.maintenance / "maintenance.lock").exists())
        self.useradd_fails.add(PROXY)
        with self.assertRaises(subprocess.CalledProcessError):
            self.prepare()
        workers = self.assert_recovery("prepare-provisioning")["workers"]
        self.assertEqual(
            (workers[PROBE]["state"], workers[PROXY]["state"]), ("present", "missing")
        )
        self.useradd_fails.clear()
        self.prepare()
        self.assertEqual(self.useradds(), [PROBE, PROXY, PROXY, RELAY])
        self.assert_recovery("vault-init", vault="uninitialized", pairing="missing")
        self.vault_key()
        self.assert_recovery("pair", vault="key_present", pairing="missing")
        self.pair()
        self.assert_recovery(
            "set-multi-probe-pin", pairing="matches", multi_probe_pin="missing"
        )
        self.set_pin()
        self.assert_recovery("start_managed_helper", multi_probe_pin="present")

    def test_recovery_asks_for_the_vault_directories(self):
        self.install(1)
        self.add_account(PROBE, 990, 990)
        self.add_account(PROXY, 991, 991)
        self.add_account(RELAY, 992, 992)
        self.assert_recovery("prepare-provisioning", vault="uninitialized")
        self.prepare()
        self.assertEqual(self.commands, [])
        self.assert_recovery("vault-init")

    # A runtime provisioned before the relay account and store existed is asked to prepare again.
    def test_recovery_asks_for_the_relay_account_and_store(self):
        self.install(1)
        self.add_account(PROBE, 990, 990)
        self.add_account(PROXY, 991, 991)
        self.installer.prepare_vault_directories()
        workers = self.assert_recovery("prepare-provisioning")["workers"]
        self.assertEqual(workers[RELAY], {"state": "missing"})
        self.prepare()
        self.assertEqual(self.useradds(), [RELAY])
        self.assert_recovery("vault-init")
        (self.installer.state / "transport").rmdir()
        self.assert_recovery("prepare-provisioning")

    def test_prepare_keeps_the_relay_store_and_its_records(self):
        self.install(1)
        self.prepare()
        record = (
            self.installer.state / "transport" / "egresslab-lab-0123456789abcdef.entry.json"
        )
        self.vault_file(record, b"{}")
        self.prepare()
        self.assertEqual(record.read_bytes(), b"{}")

    def test_prepare_refuses_an_unsafe_relay_store(self):
        self.install(1)
        store = self.installer.state / "transport"
        store.parent.mkdir(parents=True, exist_ok=True)
        store.mkdir(mode=0o700)
        store.chmod(0o750)
        for check in (self.prepare, self.recover):
            with self.assertRaisesRegex(REFUSED, "Unsafe relay store"):
                check()
        store.chmod(0o700)
        with mock.patch.object(self.installer, "owner", os.geteuid() + 1):
            with self.assertRaisesRegex(REFUSED, "Unsafe relay store"):
                self.installer.relay_store_present()
        store.rmdir()
        store.symlink_to(self.installer.config, target_is_directory=True)
        for check in (self.prepare, self.recover):
            with self.assertRaisesRegex(REFUSED, "Unsafe relay store"):
                check()
        store.unlink()
        self.vault_file(store, b"")
        with self.assertRaisesRegex(REFUSED, "Unsafe relay store"):
            self.prepare()
        self.assertEqual(self.useradds(), [])
        self.assertFalse((self.installer.state / "vault").exists())

    def test_maintenance_refuses_relay_processes(self):
        self.install(1)
        self.installer.check_processes = Installer.check_processes.__get__(
            self.installer
        )
        status = self.root / "proc/41/status"
        status.parent.mkdir()

        def ids(uid, gid):
            status.write_bytes(
                f"Name:\tx\xc3\nUid:\t{uid}\t{uid}\t{uid}\t{uid}\n"
                f"Gid:\t0\t{gid}\t0\t0\nThreads:\t1\n".encode("latin-1")
            )

        ids(997, 0)
        self.installer.check_processes()
        self.add_account(RELAY, 997, 996)

        def unchanged():
            return {k: v for k, v in self.tree().items() if not k.startswith("proc")}

        before = unchanged()
        for uid, gid in ((997, 0), (0, 996)):
            ids(uid, gid)
            for check in (
                self.installer.check_processes,
                self.installer.check_runtime_processes,
                lambda: self.install(2, json.dumps(self.snapshot)),
            ):
                with self.assertRaisesRegex(
                    REFUSED, "Stop relay processes before runtime maintenance: 41"
                ):
                    check()
        self.assertEqual(unchanged(), before)
        status.write_text("Name:\tx\n")
        with self.assertRaisesRegex(REFUSED, "Cannot inspect relay processes"):
            self.installer.check_processes()
        ids(0, 0)
        self.installer.check_processes()
        self.install(2, json.dumps(self.snapshot))

    def test_recovery_keeps_an_existing_vault_key(self):
        self.install(1)
        self.prepare()
        self.vault_key()
        key = self.installer.config / "vault" / "wg-vault.key"
        self.assert_recovery("pair", vault="key_present")
        self.prepare()
        self.assertEqual(key.read_bytes(), b"k" * 32)

    def test_recovery_refuses_vault_data_without_its_key(self):
        self.install(1)
        self.prepare()
        data = self.vault_dir(self.installer.state) / "wg-vault.json"
        self.vault_file(data, b"existing vault")
        before = self.tree()
        with self.assertRaisesRegex(REFUSED, "Vault requires manual recovery"):
            self.recover()
        self.assertEqual(self.tree(), before)
        with self.assertRaisesRegex(
            REFUSED, "Existing runtime state requires review: wg-vault.json"
        ):
            self.prepare()
        self.assertEqual(data.read_bytes(), b"existing vault")
        self.vault_key()
        with self.assertRaisesRegex(
            REFUSED, "Existing runtime state requires review: wg-vault.json"
        ):
            self.recover()

    def test_recovery_refuses_a_group_without_its_account(self):
        self.install(1)
        self.groups[500] = SimpleNamespace(gr_name=PROXY, gr_gid=500, gr_mem=[])
        before = self.tree()
        with self.assertRaisesRegex(
            REFUSED, f"Existing group requires manual review: {PROXY}"
        ):
            self.recover()
        self.assertEqual(self.tree(), before)
        with self.assertRaisesRegex(
            REFUSED, f"Existing group requires manual review: {PROXY}"
        ):
            self.prepare()
        self.assertEqual(self.commands, [])
        self.assertNotIn(PROBE, self.users)

    def test_recovery_after_a_lost_pair_response(self):
        self.ready_to_pair()
        self.pair()
        self.assert_recovery("set-multi-probe-pin", pairing="matches")
        self.assertEqual(self.pair()["pairing_state"], "unchanged")

    def test_recovery_refuses_another_controller_pairing(self):
        self.ready_to_pair()
        self.pair()
        before = self.tree()
        with self.assertRaisesRegex(
            REFUSED, "Runtime is paired with another controller key"
        ):
            self.recover(OTHER_KEY)
        self.activate()
        with self.assertRaisesRegex(
            REFUSED, "Runtime is paired with another controller key"
        ):
            self.recover(OTHER_KEY)
        self.assertEqual(
            {path for path in self.tree() if path not in before},
            {"var/lib/egresslab/vault/helper-epochs.json"},
        )

    def test_recovery_ignores_an_uncommitted_pin(self):
        self.ready_to_pair()
        self.pair()
        written = self.pin_stage()
        empty = self.pin_stage(".multi-probe-pin.efgh_456", data=None)
        self.assert_recovery("set-multi-probe-pin", multi_probe_pin="missing")
        self.assertEqual(self.set_pin()["pin_state"], "configured")
        self.assertFalse(written.exists() or empty.exists())
        self.assertEqual(
            (self.installer.config / "multi-probe-pin").read_bytes(),
            PIN.encode() + b"\n",
        )
        self.assertFalse(
            any(p.name.startswith(".") for p in self.installer.config.iterdir())
        )

    def test_set_pin_refuses_an_unexpected_stage(self):
        self.install(1)
        other = self.installer.config / ".multi-probe-pin.keep"

        def extra(stage):
            self.vault_file(stage / "other", b"x")

        def file_stage(stage):
            shutil.rmtree(stage)
            stage.write_bytes(b"x")

        for name, change in {
            "extra entry": extra,
            "open mode": lambda stage: stage.chmod(0o755),
            "not a directory": file_stage,
            "unsafe pin mode": lambda stage: (stage / "multi-probe-pin").chmod(0o644),
        }.items():
            with self.subTest(name):
                stage = self.pin_stage()
                change(stage)
                with self.assertRaisesRegex(REFUSED, "Unsafe"):
                    self.set_pin()
                self.assertTrue(os.path.lexists(stage))
                self.assertFalse((self.installer.config / "multi-probe-pin").exists())
                self.assertEqual(self.pin_checks, [])
                if stage.is_dir():
                    shutil.rmtree(stage)
                else:
                    stage.unlink()
        self.pin_stage(other.name)
        self.assertEqual(self.set_pin()["pin_state"], "configured")
        self.assertTrue(other.exists())

    def test_recovery_on_a_used_runtime(self):
        self.ready_to_pair()
        self.pair()
        self.activate()
        result = self.assert_recovery(
            "review_used_runtime", installation_state="activated", pairing="matches"
        )
        self.assertNotIn("workers", result)
        self.installer.helper_process.return_value = True
        self.assert_recovery("review_used_runtime", installation_state="active")
        self.assertTrue(
            (self.installer.state / "vault" / "helper-epochs.json").exists()
        )

    def test_recovery_on_an_interrupted_installation(self):
        self.install(1)
        self.interrupt_second_install()
        result = self.assert_recovery(
            "resume_or_rollback", installation_state="interrupted"
        )
        self.assertNotIn("pairing", result)

    def test_recovery_refuses_a_bad_request_or_no_installation(self):
        with self.assertRaisesRegex(
            REFUSED, "requires a managed installation, not absent"
        ):
            self.recover()
        self.install(1)
        for runtime_id, expected, message in (
            ("runtime_0123", fingerprint(KEY), "Invalid runtime ID"),
            ("runtime_" + "f" * 32, fingerprint(KEY), "Runtime identity mismatch"),
            (self.runtime_id, fingerprint(KEY).upper(), "Invalid expected fingerprint"),
        ):
            with self.subTest(message), self.assertRaisesRegex(REFUSED, message):
                self.installer.provision_recovery_status(AGENT, runtime_id, expected)
        helper = self.installer.bin / "egresslab-helper"
        MODULE["atomic_write"](helper, b"changed", 0o755)
        with self.assertRaisesRegex(
            REFUSED, "requires a managed installation, not modified"
        ):
            self.recover()


if __name__ == "__main__":
    unittest.main()
