import json
import os
import re
import shutil
import stat
import subprocess
from types import MethodType
import unittest
from unittest import mock

from test_install_runtime import BINARIES, MODULE, REFUSED, RuntimeFixture

Installer = MODULE["Installer"]


class UninstallTests(RuntimeFixture):
    def setUp(self):
        super().setUp()
        self.bin = self.installer.bin
        self.install(1)
        self.installer.socket.parent.mkdir(parents=True)
        self.process(1, "/usr/lib/systemd/systemd")
        (self.root / "proc/2").mkdir()
        self.mountinfo = self.root / "proc/self/mountinfo"
        self.mountinfo.parent.mkdir()
        self.mountinfo.write_bytes(b"22 1 8:1 / / rw - ext4 /dev/sda1 rw\n")
        self.data = self.user_data()
        self.removed = {f"usr/local/bin/{name}" for name in BINARIES}
        self.removed.add("etc/egresslab/installation.json")
        self.removed.update(self.leftovers())
        self.installer.scan.reset_mock()

    def process(self, pid, target):
        directory = self.root / "proc" / str(pid)
        directory.mkdir(parents=True)
        (directory / "exe").symlink_to(target)

    # Everything an uninstall keeps: vault, stages, epochs, pairing, pin, accounts, identity.
    def user_data(self):
        files = self.valid_vault(b'{"stages":["stage_entry","stage_exit"]}')
        config, state = self.installer.config, self.installer.state
        for path, data in {
            state / "vault/helper-epochs.json": b'{"epochs":[1]}',
            config / "helper-auth.pub": b"ab" * 32 + b"\n",
            config / "multi-probe-pin": b"192.0.2.10\n",
            self.root / "etc/passwd": b"egresslab-worker:x:998:998::/:/sbin/nologin\n",
            self.root / "etc/group": b"egresslab-worker:x:998:\n",
            # Not names atomic_write gives.
            config / ".egresslab-backup": b"kept",
            config / ".egresslab-ABCDEFGH": b"kept",
            config / ".egresslab-tmp-bin1": b"kept",
        }.items():
            path.write_bytes(data)
            path.chmod(0o600 if path.parent != self.root / "etc" else 0o644)
            files[path] = data
        machine = self.root / "etc/machine-id"
        files[machine] = machine.read_bytes()
        with self.installer.maintenance_locks():
            pass
        return files

    def leftovers(self):
        installer = self.installer
        stage = installer.staging / "txn-leftover"
        stage.mkdir(mode=0o700)
        (stage / "egresslab-probe").write_bytes(b"staged")
        paths = [stage, stage / "egresslab-probe"]
        for directory, mode, tag in (
            (installer.bin, 0o755, "tmp_bin1"),
            (installer.config, 0o644, "tmp_cfg1"),
            (installer.maintenance, 0o600, "tmp_mnt1"),
            (installer.state, 0o600, "tmp_var1"),
        ):
            path = directory / f".egresslab-{tag}"
            path.write_bytes(b"partial")
            path.chmod(mode)
            paths.append(path)
        return {str(path.relative_to(self.root)) for path in paths}

    def uninstall(self, approved=True, **snapshot):
        with self.installer.maintenance_locks():
            return self.installer.uninstall(
                json.dumps({**self.snapshot, **snapshot}), approved
            )

    def assert_unchanged_except(self, before, removed=frozenset()):
        after = self.tree()
        self.assertEqual(set(before) - set(after), set(removed))
        self.assertEqual(set(after) - set(before), set())
        for path, entry in after.items():
            if not stat.S_ISDIR(entry[0]):
                self.assertEqual(entry, before[path], path)

    def assert_refused(self, pattern, **kwargs):
        before = self.tree()
        with self.assertRaisesRegex(REFUSED, pattern):
            self.uninstall(**kwargs)
        self.assert_unchanged_except(before)

    def assert_absent(self, result, **extra):
        self.assertEqual(
            result,
            {
                "architecture": "arm64",
                "state": "absent",
                "uninstalled": True,
                "data_preserved": True,
                **extra,
            },
        )

    def assert_interrupted(self):
        self.assertEqual(self.installer.inspect(), {"state": "uninstall_interrupted"})
        for call in (
            lambda: self.install(2, json.dumps(self.snapshot)),
            lambda: self.finish({}, rollback=True),
            lambda: self.installer.provision("pair", "agent", self.runtime_id, True),
        ):
            with self.assertRaisesRegex(REFUSED, "uninstall"):
                call()

    def crash(self, at):
        remove = self.installer.remove

        def crashing(path):
            if path == at:
                raise OSError("simulated crash")
            remove(path)

        with mock.patch.object(self.installer, "remove", crashing):
            with self.assertRaisesRegex(OSError, "simulated crash"):
                self.uninstall()

    def resume_after_crash(self, at, gone):
        before = self.tree()
        self.crash(at)
        marker = str(self.installer.uninstall_marker.relative_to(self.root))
        after = self.tree()
        self.assertEqual(set(before) - set(after), set(gone))
        self.assertEqual(set(after) - set(before), {marker})
        self.assert_interrupted()
        self.installer.scan.reset_mock()
        self.assert_absent(self.uninstall())
        scanned = "usr/local/bin/egresslab-lab-recover" not in gone
        self.assertEqual(self.installer.scan.called, scanned)
        self.assert_unchanged_except(before, self.removed)

    def test_uninstall_removes_only_the_runtime(self):
        before = self.tree()
        self.assert_absent(self.uninstall())
        self.installer.scan.assert_called_once_with(self.bin / "egresslab-lab-recover")
        self.assert_unchanged_except(before, self.removed)
        self.assert_absent(self.uninstall(), already_absent=True)
        self.assert_unchanged_except(before, self.removed)
        self.assert_files(self.data)
        self.process(43, "/usr/local/bin/egresslab-agent (deleted)")
        with self.assertRaisesRegex(REFUSED, "43:egresslab-agent"):
            self.uninstall()

    def test_unexpected_staging_refuses_before_the_marker(self):
        staging = self.installer.staging
        for name, make in {
            "notes": lambda path: path.write_bytes(b""),
            "txn-abcdefgh": lambda path: path.symlink_to(self.installer.state),
            "scratch": lambda path: path.mkdir(),
        }.items():
            path = staging / name
            make(path)
            with self.subTest(name):
                self.assert_refused("Unexpected staging entry")
            path.rmdir() if name == "scratch" else path.unlink()
        point = os.fsencode(staging / "txn-leftover/data")
        with self.mountinfo.open("ab") as stream:
            stream.write(b"40 22 8:1 /srv " + point + b" rw - ext4 /dev/sda1 rw\n")
        self.assert_refused("mounted in the installer staging")

    def test_uninstall_before_activation(self):
        (self.installer.state / "vault/helper-epochs.json").unlink()
        self.assertEqual(self.installer.inspect()["state"], "activation_pending")
        self.assert_absent(self.uninstall())

    def test_refusals_change_nothing(self):
        hold = [{"owner": {"runtime_id": self.runtime_id}}]
        self.assert_refused("explicit approval", approved=False)
        self.assert_refused("active reservation", reservations=hold)
        self.assert_refused("another runtime", runtime_id="runtime_" + "c" * 32)
        self.assert_refused(
            "snapshot authority", authority={"id": "x", "public_key_sha256": "a" * 64}
        )
        self.installer.scan.side_effect = subprocess.CalledProcessError(3, "scan")
        before = self.tree()
        with self.assertRaises(subprocess.CalledProcessError):
            self.uninstall()
        self.assert_unchanged_except(before)

    def test_running_or_changed_runtime_is_kept(self):
        self.installer.helper_process.return_value = True
        self.assert_refused("not active")
        self.installer.helper_process.return_value = False
        self.installer.socket.write_bytes(b"")
        self.assert_refused("not active")
        self.installer.socket.unlink()
        (self.bin / "egresslab-probe").write_bytes(b"patched")
        self.assert_refused("not modified")
        self.installer.receipt.unlink()
        self.assert_refused("not unmanaged")

    def test_runtime_processes_refuse(self):
        for target, shown in (
            ("/usr/local/bin/egresslab-agent", "41:egresslab-agent"),
            ("/opt/egresslab-probe (deleted)", "41:egresslab-probe (deleted)"),
        ):
            self.process(41, target)
            self.assert_refused(re.escape(shown))
            shutil.rmtree(self.root / "proc/41")
        before = self.tree()
        with mock.patch.object(os, "readlink", side_effect=PermissionError):
            with self.assertRaisesRegex(REFUSED, "Cannot inspect runtime processes"):
                self.uninstall()
        self.assert_unchanged_except(before)

    def test_unsafe_temporaries_refuse_before_the_marker(self):
        source = self.installer.config / "helper-auth.pub"
        for name, make in {
            "symlink": lambda path: path.symlink_to(source),
            "directory": lambda path: path.mkdir(),
            "mode": lambda path: (path.write_bytes(b""), path.chmod(0o640)),
            "link": lambda path: os.link(source, path),
        }.items():
            path = self.installer.config / ".egresslab-unsafe01"
            make(path)
            with self.subTest(name):
                self.assert_refused("Unsafe installer temporary")
            path.rmdir() if name == "directory" else path.unlink()
        path = self.installer.state / ".egresslab-large001"
        path.write_bytes(b"")
        os.truncate(path, MODULE["MAX_TEMPORARY"] + 1)
        with self.assertRaisesRegex(REFUSED, "Unsafe installer temporary"):
            self.uninstall()
        self.assertFalse(os.path.lexists(self.installer.uninstall_marker))

    def test_crash_before_the_marker_removes_nothing(self):
        before = self.tree()

        def crash(path, value, mode):
            raise OSError("simulated crash")

        with mock.patch.dict(Installer.uninstall.__globals__, {"write_json": crash}):
            with self.assertRaisesRegex(OSError, "simulated crash"):
                self.uninstall()
        self.assert_unchanged_except(before)
        self.assertEqual(self.installer.inspect()["state"], "activated")

    def test_crash_after_the_marker(self):
        self.resume_after_crash(self.bin / "egresslab-agent", set())

    def test_crash_after_the_helper(self):
        gone = {f"usr/local/bin/{name}" for name in MODULE["UNINSTALL_ORDER"][:5]}
        self.resume_after_crash(self.bin / "egresslab-lab-recover", gone)

    def test_crash_after_the_recovery_scanner(self):
        gone = {f"usr/local/bin/{name}" for name in BINARIES}
        self.resume_after_crash(self.installer.receipt, gone)

    def test_crash_after_the_receipt(self):
        gone = {f"usr/local/bin/{name}" for name in BINARIES}
        gone.update({"etc/egresslab/installation.json", *self.leftovers_in_staging()})
        self.resume_after_crash(self.bin / ".egresslab-tmp_bin1", gone)

    def test_crash_before_removing_the_marker(self):
        self.resume_after_crash(self.installer.uninstall_marker, self.removed)

    def leftovers_in_staging(self):
        return {path for path in self.removed if "/staging/" in path}

    def test_a_process_started_after_the_marker_stops_the_removal(self):
        write = MODULE["write_json"]

        def started(path, value, mode):
            write(path, value, mode)
            self.process(42, "/usr/local/bin/egresslab-agent")

        with mock.patch.dict(Installer.uninstall.__globals__, {"write_json": started}):
            with self.assertRaisesRegex(REFUSED, "42:egresslab-agent"):
                self.uninstall()
        self.assertEqual(self.installer.snapshot_binaries(), self.package(1)[1])
        self.assert_interrupted()
        shutil.rmtree(self.root / "proc/42")
        self.assert_absent(self.uninstall())

    def test_a_socket_after_the_marker_stops_the_removal(self):
        write = MODULE["write_json"]

        def created(path, value, mode):
            write(path, value, mode)
            self.installer.socket.write_bytes(b"")

        with mock.patch.dict(Installer.uninstall.__globals__, {"write_json": created}):
            with self.assertRaisesRegex(REFUSED, "Helper socket still exists"):
                self.uninstall()
        self.assertEqual(self.installer.snapshot_binaries(), self.package(1)[1])

    def test_resume_requires_the_same_authority_and_files(self):
        self.crash(self.bin / "egresslab-lab-recover")
        held = self.snapshot["authority"]
        for other in (
            {**held, "id": "authority_" + "1" * 32},
            {**held, "public_key_sha256": "b" * 64},
        ):
            self.assert_refused("authority changed", authority=other)
        receipt = self.installer.receipt
        original = receipt.read_bytes()
        receipt.write_bytes(original.replace(b"v1.0.1", b"v1.0.9"))
        self.assert_refused("receipt changed")
        receipt.write_bytes(original)
        self.installer.scan.side_effect = subprocess.CalledProcessError(3, "scan")
        before = self.tree()
        with self.assertRaises(subprocess.CalledProcessError):
            self.uninstall()
        self.assert_unchanged_except(before)
        # An older helper that ignores the marker leaves a socket during the scan.
        socket = self.installer.socket
        self.installer.scan.side_effect = lambda path: socket.write_bytes(b"")
        with self.assertRaisesRegex(REFUSED, "Helper socket still exists"):
            self.uninstall()
        self.assertTrue((self.bin / "egresslab-lab-recover").exists())
        self.installer.socket.unlink()
        started = "/usr/local/bin/egresslab-helper"
        self.installer.scan.side_effect = lambda path: self.process(44, started)
        with self.assertRaisesRegex(REFUSED, "44:egresslab-helper"):
            self.uninstall()
        self.assertTrue((self.bin / "egresslab-lab-recover").exists())
        shutil.rmtree(self.root / "proc/44")
        self.installer.scan.side_effect = None
        self.installer.check_processes = MethodType(
            Installer.check_processes, self.installer
        )
        self.installer.socket.write_bytes(b"")
        self.assert_refused("Helper socket still exists")
        self.installer.socket.unlink()
        (self.bin / "egresslab-lab-recover").write_bytes(b"other")
        self.assert_refused("differs from its receipt")

    def test_resume_refuses_states_the_order_cannot_produce(self):
        self.crash(self.bin / "egresslab-agent")
        recover = self.bin / "egresslab-lab-recover"
        data = recover.read_bytes()
        recover.unlink()
        self.assert_refused("inconsistent")
        recover.write_bytes(data)
        recover.chmod(0o755)
        self.crash(self.bin / "egresslab-lab-recover")
        receipt = self.installer.receipt.read_bytes()
        self.installer.receipt.unlink()
        self.assert_refused("inconsistent")
        self.installer.receipt.write_bytes(receipt)
        self.assert_absent(self.uninstall())

    def recorded_run(self):
        events = []
        names = Installer.uninstall.__globals__
        sync, write = names["fsync_directory"], names["write_json"]
        remove = self.installer.remove

        def synced(directory):
            events.append(("sync", directory))
            sync(directory)

        def written(path, value, mode):
            write(path, value, mode)
            events.append(("write", path))

        def removed(path):
            events.append(("remove", path))
            remove(path)

        with mock.patch.dict(names, {"fsync_directory": synced, "write_json": written}):
            with mock.patch.object(self.installer, "remove", removed):
                self.assert_absent(self.uninstall())
        return events

    # Returns the syncs before the first removal.
    def assert_synced_before_the_marker_goes(self, events):
        installer = self.installer
        directories = {
            self.bin,
            installer.config,
            installer.staging,
            installer.maintenance,
            installer.state,
        }
        removals = [i for i, event in enumerate(events) if event[0] == "remove"]
        self.assertEqual(events[removals[-1]], ("remove", installer.uninstall_marker))
        last = events[removals[-2] + 1 : removals[-1]]
        self.assertLessEqual(directories, {p for kind, p in last if kind == "sync"})
        return directories, {p for kind, p in events[: removals[0]] if kind == "sync"}

    def test_the_marker_is_durable_first_and_removed_after_every_sync(self):
        events = self.recorded_run()
        self.assert_synced_before_the_marker_goes(events)
        first = next(i for i, event in enumerate(events) if event[0] == "remove")
        self.assertIn(("write", self.installer.uninstall_marker), events[:first])

    # A killed run may leave its renames and unlinks unsynced; a resume syncs them first.
    def test_resume_syncs_before_it_relies_on_earlier_work(self):
        self.crash(self.bin / "egresslab-lab-recover")
        directories, synced = self.assert_synced_before_the_marker_goes(
            self.recorded_run()
        )
        self.assertLessEqual(directories, synced)

    def test_invalid_marker_is_refused_for_review(self):
        self.crash(self.bin / "egresslab-agent")
        path = self.installer.uninstall_marker
        marker = json.loads(path.read_bytes())
        receipt = marker["installation"]
        for name, value in {
            "not json": "{",
            "extra key": {**marker, "extra": 1},
            "state": {**marker, "state": "installing"},
            "runtime": {**marker, "runtime_id": "runtime_" + "c" * 32},
            "authority": {**marker, "authority": {"id": "authority_x"}},
            "receipt": {**marker, "installation": {**receipt, "goarch": "amd64"}},
        }.items():
            path.write_text(value if isinstance(value, str) else json.dumps(value))
            before = self.tree()
            with self.subTest(name):
                self.assertRaises(ValueError, self.installer.inspect)
                self.assertRaises(ValueError, self.uninstall)
                self.assert_unchanged_except(before)
        path.write_text(json.dumps(marker))
        path.chmod(0o600)
        self.assert_refused("Unsafe file")
        path.chmod(0o644)
        self.installer.transaction.write_bytes(b"{}")
        self.installer.transaction.chmod(0o600)
        self.assert_refused("review them by hand")
        self.assertRaisesRegex(REFUSED, "by hand", self.installer.inspect)

    def test_reinstall_reuses_the_preserved_vault_and_pairing(self):
        self.uninstall()
        self.install(2, json.dumps(self.snapshot))
        self.assertEqual(
            self.installer.inspect(),
            {"state": "activated", "installation": self.package(2)[0]},
        )
        self.assertEqual(self.installer.snapshot_binaries(), self.package(2)[1])
        self.assert_files(self.data)


if __name__ == "__main__":
    unittest.main()
