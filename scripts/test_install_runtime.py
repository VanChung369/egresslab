import hashlib
import hmac
import json
import os
from pathlib import Path
import runpy
import tempfile
import unittest
from unittest import mock


MODULE = runpy.run_path(str(Path(__file__).with_name("install-runtime.py")))
Installer = MODULE["Installer"]
REFUSED = MODULE["REFUSED"]
BINARIES = MODULE["BINARIES"]


@unittest.skipUnless(hasattr(os, "geteuid"), "the installer runs on Linux and checks the effective uid")
class InstallTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.installer = Installer(self.root, "arm64", os.geteuid())
        self.installer.check_processes = mock.Mock()
        self.installer.scan = mock.Mock()
        for path in (self.installer.bin, self.installer.config, self.installer.maintenance):
            self.installer.directory(path, create=True)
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

    def test_maintenance_lock_refuses_second_writer(self):
        lock = self.installer.maintenance / "maintenance.lock"
        with self.installer.lock(lock):
            with self.assertRaisesRegex(REFUSED, "Runtime is busy"):
                with self.installer.lock(lock):
                    self.fail("second writer acquired maintenance lock")


if __name__ == "__main__":
    unittest.main()
