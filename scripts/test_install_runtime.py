import hashlib
import hmac
import io
import json
import os
from pathlib import Path
import runpy
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock


MODULE = runpy.run_path(str(Path(__file__).with_name("install-runtime.py")))
Installer = MODULE["Installer"]
REFUSED = MODULE["REFUSED"]
BINARIES = MODULE["BINARIES"]


class RuntimeFixture(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.installer = Installer(self.root, "arm64", os.geteuid())
        self.installer.check_processes = mock.Mock()
        self.installer.helper_process = mock.Mock(return_value=False)
        self.installer.scan = mock.Mock()
        self.installer.directory(self.installer.maintenance, create=True)
        self.installer.prepare()
        machine = "b" * 32
        (self.root / "etc/machine-id").write_text(machine + "\n")
        self.runtime_id = "runtime_" + hmac.digest(bytes.fromhex(machine), MODULE["RUNTIME_ID_CONTEXT"], "sha256")[:16].hex()
        self.snapshot = {
            "authority": {"id": "authority_" + "0" * 32, "public_key_sha256": "a" * 64},
            "runtime_id": self.runtime_id, "reservations": [],
        }

    def package(self, n):
        binaries = {name: f"{name}-{n}".encode() for name in BINARIES}
        metadata = {
            "version": f"v1.0.{n}", "commit": str(n) * 40, "goarch": "arm64",
            "binaries": {name: hashlib.sha256(data).hexdigest() for name, data in binaries.items()},
        }
        return metadata, binaries

    def install(self, n, snapshot=None):
        return self.installer.install(*self.package(n), snapshot)

    def assert_installed(self, n):
        metadata, binaries = self.package(n)
        self.assertEqual(self.installer.inspect(), {"state": "activation_pending", "installation": metadata})
        self.assertEqual(self.installer.snapshot_binaries(), binaries)
        self.assertFalse(self.installer.transaction.exists())

    def interrupt_second_install(self):
        original = MODULE["atomic_write"]

        def interrupt(path, data, mode):
            if path == self.installer.bin / "egresslab-agent":
                raise OSError("simulated interruption after replacing helper")
            return original(path, data, mode)

        with mock.patch.dict(Installer.install.__globals__, {"atomic_write": interrupt}):
            with self.assertRaisesRegex(OSError, "simulated interruption"):
                self.install(2, json.dumps(self.snapshot))
        self.assertEqual(self.installer.inspect(), {"state": "interrupted"})
        self.assertEqual((self.installer.bin / "egresslab-helper").read_bytes(), self.package(2)[1]["egresslab-helper"])
        self.assertEqual((self.installer.bin / "egresslab-probe").read_bytes(), self.package(1)[1]["egresslab-probe"])
        return self.installer.read_state(self.installer.transaction, 0o600)


class InstallTests(RuntimeFixture):
    def test_fresh_install_and_upgrade_preserve_vault(self):
        self.install(1)
        self.assert_installed(1)
        vault = self.installer.state / "vault"
        vault.mkdir()
        (vault / "wg-vault.json").write_bytes(b"preexisting vault")
        self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assertEqual((vault / "wg-vault.json").read_bytes(), b"preexisting vault")

    def test_upgrade_refuses_missing_wrong_or_active_snapshot(self):
        self.install(1)
        snapshots = [
            None,
            json.dumps(dict(self.snapshot, runtime_id="runtime_" + "0" * 32)),
            json.dumps(dict(self.snapshot, reservations=[{"owner": {"runtime_id": self.runtime_id}}])),
        ]
        for snapshot in snapshots:
            with self.subTest(snapshot=snapshot), self.assertRaises(REFUSED):
                self.install(2, snapshot)
            self.assert_installed(1)

    def test_partial_publication_recovers_by_resume(self):
        self.install(1)
        transaction = self.interrupt_second_install()
        self.installer.finish(transaction, json.dumps(self.snapshot), rollback=False)
        self.assert_installed(2)

    def test_partial_publication_recovers_by_rollback(self):
        self.install(1)
        transaction = self.interrupt_second_install()
        broken = self.installer.staging / transaction["stage"] / "candidate" / "egresslab-helper"
        broken.write_bytes(b"broken candidate")
        self.installer.finish(transaction, json.dumps(self.snapshot), rollback=True)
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
        candidate = self.installer.staging / transaction["stage"] / "candidate" / "egresslab-probe"
        candidate.write_bytes(b"old binary")
        with self.assertRaisesRegex(REFUSED, "fingerprint mismatch"):
            self.installer.finish(transaction, json.dumps(self.snapshot), rollback=False)
        self.assertEqual(self.installer.inspect(), {"state": "interrupted"})

    def test_downgrade_refused(self):
        self.install(2)
        with self.assertRaisesRegex(REFUSED, "downgrade"):
            self.install(1, json.dumps(self.snapshot))
        self.assert_installed(2)

    def test_directories_follow_documented_modes(self):
        self.install(1)
        modes = {
            "etc": 0o755, "etc/egresslab": 0o755, "usr/local/bin": 0o755, "var/lib/egresslab": 0o755,
            "var/lib/egresslab/maintenance": 0o700, "var/lib/egresslab/maintenance/staging": 0o700,
        }
        for path, mode in modes.items():
            with self.subTest(path=path):
                self.assertEqual((self.root / path).stat().st_mode & 0o7777, mode)

    def test_stage_left_by_a_crash_is_removed_next_run(self):
        self.install(1)
        orphan = self.installer.staging / "txn-abcdefgh"
        (orphan / "candidate").mkdir(parents=True)
        (orphan / "candidate" / "egresslab-helper").write_bytes(b"left")
        for n, snapshot, refusal in ((2, None, "fresh controller reservation snapshot"), (0, json.dumps(self.snapshot), "downgrade")):
            with self.subTest(refusal=refusal), self.assertRaisesRegex(REFUSED, refusal):
                self.install(n, snapshot)
            self.assertTrue(orphan.exists())
        self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_crash_after_dropping_transaction_leaves_no_stage_after_next_run(self):
        self.install(1)
        with mock.patch.object(self.installer, "clean_staging", side_effect=[None, OSError("crash")]):
            with self.assertRaisesRegex(OSError, "crash"):
                self.install(2, json.dumps(self.snapshot))
        self.assertFalse(self.installer.transaction.exists())
        self.assertEqual(len(list(self.installer.staging.iterdir())), 1)
        self.install(2, json.dumps(self.snapshot))
        self.assert_installed(2)
        self.assertEqual(list(self.installer.staging.iterdir()), [])

    def test_inspect_reports_real_state(self):
        self.assertEqual(self.installer.inspect(), {"architecture": "arm64", "state": "absent"})
        self.install(1)
        metadata = self.package(1)[0]
        self.installer.helper_process.return_value = True
        self.assertEqual(self.installer.inspect(), {"state": "active", "installation": metadata})
        self.installer.helper_process.return_value = False
        self.installer.socket.parent.mkdir(parents=True)
        self.installer.socket.write_bytes(b"")
        self.assertEqual(self.installer.inspect(), {"state": "active", "installation": metadata})
        self.installer.socket.unlink()
        helper = self.installer.bin / "egresslab-helper"
        helper.write_bytes(b"replaced outside the installer")
        self.assertEqual(self.installer.inspect(), {"state": "modified", "installation": metadata})
        self.installer.receipt.unlink()
        self.assertEqual(self.installer.inspect(), {"architecture": "arm64", "state": "unmanaged"})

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
                    self.assertEqual(self.installer.inspect(), {"state": "modified", "installation": metadata})
                finally:
                    self.installer.bin.chmod(0o755)
                    if helper.is_dir() and not helper.is_symlink():
                        helper.rmdir()
                    else:
                        helper.unlink(missing_ok=True)
                    spare.unlink(missing_ok=True)
                    MODULE["atomic_write"](helper, original, 0o755)
                self.assertEqual(self.installer.inspect()["state"], "activation_pending")

    def test_machine_id_size_limit(self):
        (self.root / "etc/machine-id").write_text("b" * 32 + "\n" * MODULE["MACHINE_ID_LIMIT"])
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
            with self.subTest(missing=missing), mock.patch.object(MODULE["shutil"], "which", which), \
                    mock.patch.object(MODULE["subprocess"], "run") as run:
                with self.assertRaisesRegex(REFUSED, f"Missing runtime dependency: {missing}$"):
                    installer.scan(self.root / "egresslab-lab-recover")
                run.assert_not_called()

    def test_release_verifier_must_be_trusted(self):
        load = MODULE["load_verifier"]
        directory = self.root / "tools"
        directory.mkdir(mode=0o755)
        verifier = directory / "verify-release.py"
        verifier.write_bytes(Path(MODULE["__file__"]).with_name("verify-release.py").read_bytes())
        verifier.chmod(0o644)
        owners = {os.geteuid()}
        self.assertIs(load(verifier, owners)["VerificationError"].__base__, ValueError)
        for path, mode in ((verifier, 0o664), (verifier, 0o646), (directory, 0o775), (directory, 0o757)):
            with self.subTest(path=path.name, mode=oct(mode)):
                original = path.stat().st_mode & 0o777
                path.chmod(mode)
                try:
                    with self.assertRaisesRegex(ValueError, "Untrusted release verifier"):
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


class ProvisionTests(RuntimeFixture):
    def setUp(self):
        super().setUp()
        self.users = {AGENT: (1000, 1000, "/bin/bash", [1000])}

    def accounts(self):
        def getpwnam(name):
            if name not in self.users:
                raise KeyError(name)
            uid, gid, shell, _ = self.users[name]
            return SimpleNamespace(pw_name=name, pw_uid=uid, pw_gid=gid, pw_shell=shell)

        def getgrouplist(name, gid):
            return self.users[name][3]

        for patcher in (mock.patch.dict(Installer.provision_workers_status.__globals__,
                                        {"pwd": SimpleNamespace(getpwnam=getpwnam)}),
                        mock.patch.object(os, "getgrouplist", getgrouplist)):
            patcher.start()
            self.addCleanup(patcher.stop)

    def worker(self, name, uid, gid, shell=NOLOGIN, groups=None):
        self.users[name] = (uid, gid, shell, [gid] if groups is None else groups)

    def vault_dir(self, base):
        directory = base / "vault"
        directory.mkdir(mode=0o700)
        directory.chmod(0o700)
        return directory

    def vault_file(self, path, data, mode=0o600):
        path.write_bytes(data)
        path.chmod(mode)

    def tree(self):
        entries = {}
        for directory, names, files in os.walk(self.root):
            for name in [*names, *files]:
                path = Path(directory) / name
                info = path.lstat()
                content = path.read_bytes() if path.is_file() and not path.is_symlink() else None
                link = os.readlink(path) if path.is_symlink() else None
                entries[str(path.relative_to(self.root))] = (info.st_mode, info.st_uid, info.st_size,
                                                             info.st_mtime_ns, content, link)
        return entries

    def test_provision_vault_is_uninitialized(self):
        self.assertEqual(self.installer.provision_vault_status(), "uninitialized")

    def test_provision_vault_requires_recovery_without_key(self):
        data = self.vault_dir(self.installer.state) / "wg-vault.json"
        self.vault_file(data, b"existing vault")
        self.assertEqual(self.installer.provision_vault_status(), "recovery_required")
        self.assertEqual(data.read_bytes(), b"existing vault")

    def test_provision_vault_rejects_invalid_key_size(self):
        self.vault_file(self.vault_dir(self.installer.config) / "wg-vault.key", b"invalid")
        with self.assertRaisesRegex(REFUSED, "Invalid provisioning file size: wg-vault.key"):
            self.installer.provision_vault_status()

    def test_provision_vault_with_a_key(self):
        self.vault_file(self.vault_dir(self.installer.config) / "wg-vault.key", b"k" * 32)
        self.assertEqual(self.installer.provision_vault_status(), "key_present")
        self.vault_file(self.vault_dir(self.installer.state) / "wg-vault.json", b"{}")
        self.assertEqual(self.installer.provision_vault_status(), "key_present")

    def test_provision_status_on_a_verified_stopped_runtime(self):
        self.install(1)
        self.worker("egresslab-probe", 990, 990)
        self.accounts()
        self.assertEqual(self.installer.provision_status(AGENT), {
            "installation_state": "activation_pending",
            "runtime_id": self.runtime_id,
            "workers": {"egresslab-probe": {"state": "present", "uid": 990, "gid": 990},
                        "egresslab-proxy": {"state": "missing"}},
            "vault": "uninitialized",
            "authenticated": False,
            "activation_allowed": False,
        })

    def test_provision_status_refuses_a_runtime_not_ready(self):
        self.accounts()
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
        self.accounts()
        with self.assertRaisesRegex(REFUSED, "Unknown agent user: nobody-here"):
            self.installer.provision_status("nobody-here")

    def test_provision_workers_refuse_shared_ids(self):
        self.install(1)
        self.accounts()
        cases = {
            "probe shares the agent UID": (("egresslab-probe", 1000, 990),),
            "probe shares the agent GID": (("egresslab-probe", 990, 1000),),
            "proxy shares the probe UID": (("egresslab-probe", 990, 990), ("egresslab-proxy", 990, 991)),
            "proxy shares the probe GID": (("egresslab-probe", 990, 990), ("egresslab-proxy", 991, 990)),
            "root worker": (("egresslab-probe", 0, 990),),
        }
        for case, workers in cases.items():
            with self.subTest(case=case):
                for name in ("egresslab-probe", "egresslab-proxy"):
                    self.users.pop(name, None)
                for worker in workers:
                    self.worker(*worker)
                with self.assertRaisesRegex(REFUSED, "Conflicting worker identity"):
                    self.installer.provision_status(AGENT)

    def test_provision_workers_refuse_an_interactive_shell(self):
        self.install(1)
        self.accounts()
        self.worker("egresslab-proxy", 991, 991, shell="/bin/bash")
        with self.assertRaisesRegex(REFUSED, "Interactive worker shell: egresslab-proxy"):
            self.installer.provision_status(AGENT)

    def test_provision_workers_refuse_supplementary_groups(self):
        self.install(1)
        self.accounts()
        self.worker("egresslab-probe", 990, 990, groups=[990, 27])
        with self.assertRaisesRegex(REFUSED, "Worker has supplementary groups: egresslab-probe"):
            self.installer.provision_status(AGENT)

    def test_provision_vault_refuses_an_unsafe_key(self):
        key = self.vault_dir(self.installer.config) / "wg-vault.key"
        for mode in (0o644, 0o640, 0o400):
            with self.subTest(mode=oct(mode)):
                self.vault_file(key, b"k" * 32, mode)
                with self.assertRaisesRegex(REFUSED, "Unsafe provisioning file: wg-vault.key"):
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
        self.vault_file(self.vault_dir(self.installer.config) / "wg-vault.key", b"k" * 32)
        data = self.vault_dir(self.installer.state)
        self.vault_file(data / "wg-vault.json", b"{}")
        self.vault_file(data / "import.conf", b"[Interface]")
        self.assertEqual(self.installer.provision_vault_status(), "pending_import")

    def test_provision_status_changes_nothing(self):
        self.install(1)
        self.vault_file(self.vault_dir(self.installer.config) / "wg-vault.key", b"k" * 32)
        self.vault_file(self.vault_dir(self.installer.state) / "wg-vault.json", b"{}")
        self.worker("egresslab-probe", 990, 990)
        self.accounts()
        before = self.tree()
        self.assertEqual(self.installer.provision_status(AGENT)["vault"], "key_present")
        self.assertEqual(self.tree(), before)
        self.worker("egresslab-proxy", 991, 991, shell="/bin/sh")
        with self.assertRaises(REFUSED):
            self.installer.provision_status(AGENT)
        self.assertEqual(self.tree(), before)
        self.assertFalse((self.installer.maintenance / "maintenance.lock").exists())
        self.assertFalse((self.installer.state / "vault/vault.lock").exists())


if __name__ == "__main__":
    unittest.main()
