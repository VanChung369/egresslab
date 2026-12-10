import hashlib
import json
import os
import stat
import unittest
from pathlib import Path
from unittest import mock

from test_install_runtime import BINARIES, MODULE, REFUSED, RuntimeFixture

Installer = MODULE["Installer"]
SEALED = MODULE["MAINTENANCE_SEALED"]
KEY = b"ab" * 32


class MaintenanceFixture(RuntimeFixture):
    def ticket(self, number=1, **changes):
        authority = self.snapshot["authority"]
        return {
            "version": MODULE["MAINTENANCE_VERSION"],
            "maintenance_id": f"maintenance_{number:032x}",
            "runtime_id": self.runtime_id,
            "authority_id": authority["id"],
            "public_key_sha256": authority["public_key_sha256"],
            **changes,
        }

    def maintenance_input(self, ticket=None, **changes):
        return json.dumps(
            {**self.snapshot, "maintenance": ticket or self.ticket(), **changes}
        )

    def maintain(self, snapshot, operation):
        with self.installer.maintenance_locks():
            return self.installer.maintain(snapshot, operation)

    def maintained_install(self, n, snapshot):
        with self.installer.maintenance_locks() as lock_fds:
            return self.installer.maintain(
                snapshot,
                lambda: self.installer.install(
                    *self.package(n), snapshot, lock_fds=lock_fds
                ),
            )

    def maintained_finish(self, snapshot, rollback):
        with self.installer.maintenance_locks() as lock_fds:
            pending = self.installer.read_state(self.installer.transaction, 0o600)
            return self.installer.maintain(
                snapshot,
                lambda: self.installer.finish(
                    pending, snapshot, rollback, lock_fds=lock_fds
                ),
            )

    def seal(self, snapshot):
        return self.installer.seal_pending(snapshot)

    def record_path(self, ticket):
        return self.installer.completed_maintenance / (ticket["maintenance_id"] + ".json")

    def assert_sealed(self, ticket, result):
        record = {**ticket, "state": SEALED}
        self.assertEqual(result["maintenance"], record)
        path = self.record_path(ticket)
        info = path.lstat()
        self.assertEqual(info.st_mode, stat.S_IFREG | 0o600)
        self.assertEqual(json.loads(path.read_bytes()), record)
        self.assertFalse(os.path.lexists(self.installer.pending_maintenance))

    def assert_refused_unchanged(self, pattern, call):
        before = self.tree()
        with self.assertRaisesRegex(REFUSED, pattern):
            call()
        self.assertEqual(self.tree(), before)


class TicketTests(MaintenanceFixture):
    def test_a_snapshot_without_a_ticket_is_refused_before_anything(self):
        self.install(1)
        operation = mock.Mock()
        self.assert_refused_unchanged(
            "maintenance ticket",
            lambda: self.maintain(json.dumps(self.snapshot), operation),
        )
        operation.assert_not_called()

    def test_install_seals_its_ticket_and_the_ticket_cannot_run_again(self):
        snapshot = self.maintenance_input()
        self.assert_sealed(self.ticket(), self.maintained_install(1, snapshot))
        self.assert_installed(1)
        self.assertEqual(
            self.installer.maintenance_receipt(snapshot),
            {**self.ticket(), "state": SEALED},
        )
        self.assert_refused_unchanged(
            "already sealed", lambda: self.maintained_install(2, snapshot)
        )
        self.assert_installed(1)
        self.assertEqual(self.seal(snapshot), {"maintenance": {**self.ticket(), "state": SEALED}})
        self.assert_sealed(
            self.ticket(2), self.maintained_install(2, self.maintenance_input(self.ticket(2)))
        )
        self.assert_installed(2)

    def test_an_unsealed_ticket_has_no_receipt(self):
        self.assertIsNone(self.installer.maintenance_receipt(self.maintenance_input()))
        self.assertFalse(os.path.lexists(self.installer.completed_maintenance))

    def test_invalid_tickets_are_refused_before_anything(self):
        self.install(1)
        other = "authority_" + "1" * 32
        cases = {
            "other runtime": (self.ticket(runtime_id="runtime_" + "c" * 32), {}),
            "boolean version": (self.ticket(version=True), {}),
            "newer version": (self.ticket(version=2), {}),
            "bad id": (self.ticket(maintenance_id="maintenance_" + "G" * 32), {}),
            "extra field": (self.ticket(state="open"), {}),
            "bad authority": (self.ticket(authority_id="authority_x"), {}),
            "snapshot authority": (
                self.ticket(),
                {"authority": {**self.snapshot["authority"], "id": other}},
            ),
            "snapshot runtime": (self.ticket(), {"runtime_id": "runtime_" + "c" * 32}),
            "both another runtime": (
                self.ticket(runtime_id="runtime_" + "c" * 32),
                {"runtime_id": "runtime_" + "c" * 32},
            ),
        }
        missing = self.ticket()
        del missing["public_key_sha256"]
        cases["missing field"] = (missing, {})
        for name, (ticket, changes) in cases.items():
            with self.subTest(name):
                operation = mock.Mock()
                self.assert_refused_unchanged(
                    "aintenance",
                    lambda: self.maintain(
                        self.maintenance_input(ticket, **changes), operation
                    ),
                )
                operation.assert_not_called()

    def test_a_ticket_from_another_controller_is_refused(self):
        self.install(1)
        pairing = self.installer.config / "helper-auth.pub"
        pairing.write_bytes(KEY + b"\n")
        pairing.chmod(0o600)
        operation = mock.Mock()
        self.assert_refused_unchanged(
            "not the paired controller",
            lambda: self.maintain(self.maintenance_input(), operation),
        )
        paired = hashlib.sha256(bytes.fromhex(KEY.decode())).hexdigest()
        self.snapshot["authority"]["public_key_sha256"] = paired
        self.assert_sealed(self.ticket(), self.seal(self.maintenance_input()))

    def test_a_pending_ticket_pins_the_runtime_until_it_is_sealed(self):
        self.install(1)
        refusal = mock.Mock(side_effect=REFUSED("refused before any change"))
        with self.assertRaisesRegex(REFUSED, "refused before any change"):
            self.maintain(self.maintenance_input(), refusal)
        self.assertEqual(
            self.installer.read_state(self.installer.pending_maintenance, 0o600),
            self.ticket(),
        )
        operation = mock.Mock()
        self.assert_refused_unchanged(
            "Another runtime maintenance is pending",
            lambda: self.maintain(self.maintenance_input(self.ticket(2)), operation),
        )
        operation.assert_not_called()
        self.assert_sealed(self.ticket(), self.seal(self.maintenance_input()))
        self.assert_sealed(
            self.ticket(2), self.seal(self.maintenance_input(self.ticket(2)))
        )

    def test_a_pending_pin_of_a_sealed_ticket_is_replaced(self):
        self.install(1)
        self.assert_sealed(self.ticket(), self.seal(self.maintenance_input()))
        MODULE["write_json"](self.installer.pending_maintenance, self.ticket(), 0o600)
        self.assert_sealed(
            self.ticket(2), self.seal(self.maintenance_input(self.ticket(2)))
        )

    def test_a_record_that_differs_is_never_replaced(self):
        self.install(1)
        self.installer.directory(self.installer.completed_maintenance, create=True)
        path = self.record_path(self.ticket())
        path.write_bytes(json.dumps({**self.ticket(), "state": "open"}).encode())
        path.chmod(0o600)
        operation = mock.Mock()
        for call in (
            lambda: self.installer.maintenance_receipt(self.maintenance_input()),
            lambda: self.maintain(self.maintenance_input(), operation),
        ):
            self.assert_refused_unchanged("review it by hand", call)
        operation.assert_not_called()

    def test_a_record_already_written_is_kept_on_a_second_seal(self):
        self.install(1)
        with self.installer.maintenance_locks():
            ticket = self.installer.begin_maintenance(self.maintenance_input())
            MODULE["create_json"](self.record_path(ticket), {**ticket, "state": SEALED}, 0o600)
            inode = self.record_path(ticket).lstat().st_ino
            self.assert_sealed(ticket, {"maintenance": self.installer.seal_maintenance(ticket)})
        self.assertEqual(self.record_path(ticket).lstat().st_ino, inode)

    def test_seal_needs_a_stable_runtime(self):
        self.install(1)
        self.installer.socket.parent.mkdir(parents=True)
        self.installer.socket.write_bytes(b"")
        with self.assertRaisesRegex(REFUSED, "not sealed: Runtime maintenance state is not stable: active"):
            self.maintain(self.maintenance_input(), lambda: {})
        self.installer.socket.unlink()
        self.assert_sealed(self.ticket(), self.seal(self.maintenance_input()))

    def test_seal_refuses_a_snapshot_that_holds_this_runtime(self):
        self.install(1)
        held = self.maintenance_input(reservations=[{"owner": {"runtime_id": self.runtime_id}}])
        self.assert_refused_unchanged(
            "^The target runtime still has an active reservation$", lambda: self.seal(held)
        )
        self.assert_sealed(self.ticket(), self.seal(self.maintenance_input()))

    def test_a_running_runtime_process_is_refused_before_anything(self):
        self.install(1)
        process = self.root / "proc/42"
        process.mkdir()
        (process / "exe").symlink_to("/usr/local/bin/egresslab-agent")
        operation = mock.Mock()
        self.assert_refused_unchanged(
            "42:egresslab-agent",
            lambda: self.maintain(self.maintenance_input(), operation),
        )
        operation.assert_not_called()

    def test_the_receipt_ledger_has_a_limit(self):
        self.install(1)
        with mock.patch.dict(
            Installer.begin_maintenance.__globals__, {"MAX_MAINTENANCE_RECORDS": 2}
        ):
            for number in (1, 2):
                self.assert_sealed(
                    self.ticket(number),
                    self.seal(self.maintenance_input(self.ticket(number))),
                )
            self.assert_refused_unchanged(
                "ledger is full",
                lambda: self.seal(self.maintenance_input(self.ticket(3))),
            )
        self.assertEqual(
            sorted(p.name for p in self.installer.completed_maintenance.iterdir()),
            [f"maintenance_{n:032x}.json" for n in (1, 2)],
        )

    def test_a_killed_receipt_write_is_cleaned_by_the_next_install(self):
        self.install(1)
        self.assert_sealed(self.ticket(), self.seal(self.maintenance_input()))
        leftover = self.installer.completed_maintenance / ".egresslab-abcd_123"
        leftover.write_bytes(b"{")
        leftover.chmod(0o600)
        self.maintained_install(2, self.maintenance_input(self.ticket(2)))
        self.assertFalse(os.path.lexists(leftover))
        self.assertEqual(
            sorted(p.name for p in self.installer.completed_maintenance.iterdir()),
            [f"maintenance_{n:032x}.json" for n in (1, 2)],
        )


class ReceiptDurabilityTests(MaintenanceFixture):
    # Records each directory flush and each removal, in order, around the real ones.
    def recorded(self, fail=None):
        events, fsync, remove = [], MODULE["fsync_directory"], self.installer.remove

        def flush(directory):
            events.append(("flush", Path(directory)))
            if fail is not None and fail(Path(directory)):
                raise OSError("simulated flush failure")
            fsync(directory)

        def removed(path):
            events.append(("remove", path))
            remove(path)

        patched = mock.patch.dict(Installer.seal_maintenance.__globals__, {"fsync_directory": flush})
        return events, patched, mock.patch.object(self.installer, "remove", removed)

    def record_flushes(self):
        i = self.installer
        return [("flush", d) for d in (i.completed_maintenance, i.maintenance, i.state)]

    def flushed_last(self, events, before):
        index = events.index(("remove", before))
        return events[index - 3 : index] == self.record_flushes()

    def test_a_seal_flushes_its_record_before_it_unpins_the_ticket(self):
        self.install(1)
        for written in (False, True):
            ticket = self.ticket(2 if written else 1)
            events, flushes, removes = self.recorded()
            with self.installer.maintenance_locks():
                begun = self.installer.begin_maintenance(self.maintenance_input(ticket))
                if written:
                    MODULE["create_json"](self.record_path(begun), {**begun, "state": SEALED}, 0o600)
                with flushes, removes:
                    self.installer.seal_maintenance(begun)
            self.assertTrue(self.flushed_last(events, self.installer.pending_maintenance), events)

    def test_a_sealed_pin_is_replaced_only_after_its_record_is_flushed(self):
        self.install(1)
        self.assert_sealed(self.ticket(), self.seal(self.maintenance_input()))
        MODULE["write_json"](self.installer.pending_maintenance, self.ticket(), 0o600)
        events, flushes, removes = self.recorded()
        with self.installer.maintenance_locks(), flushes, removes:
            self.installer.begin_maintenance(self.maintenance_input(self.ticket(2)))
        self.assertTrue(self.flushed_last(events, self.installer.pending_maintenance), events)

    def test_an_unflushed_sealed_pin_is_not_replaced(self):
        self.install(1)
        self.assert_sealed(self.ticket(), self.seal(self.maintenance_input()))
        MODULE["write_json"](self.installer.pending_maintenance, self.ticket(), 0o600)
        _, flushes, _ = self.recorded(fail=lambda d: d == self.installer.maintenance)
        with self.installer.maintenance_locks(), flushes:
            with self.assertRaisesRegex(OSError, "simulated flush failure"):
                self.installer.begin_maintenance(self.maintenance_input(self.ticket(2)))
        self.assertEqual(
            self.installer.read_state(self.installer.pending_maintenance, 0o600), self.ticket()
        )

    def test_an_unflushed_seal_keeps_the_ticket_pinned(self):
        self.install(1)
        _, flushes, _ = self.recorded(fail=lambda d: d == self.installer.maintenance)
        with self.installer.maintenance_locks():
            ticket = self.installer.begin_maintenance(self.maintenance_input())
            with flushes, self.assertRaisesRegex(OSError, "simulated flush failure"):
                self.installer.seal_maintenance(ticket)
        self.assertEqual(
            self.installer.read_state(self.installer.pending_maintenance, 0o600), ticket
        )

    def test_a_receipt_is_flushed_before_it_is_returned(self):
        self.install(1)
        snapshot = self.maintenance_input()
        self.assert_sealed(self.ticket(), self.seal(snapshot))
        events, flushes, _ = self.recorded()
        with flushes:
            self.assertEqual(
                self.installer.maintenance_receipt(snapshot), {**self.ticket(), "state": SEALED}
            )
        self.assertEqual(events, self.record_flushes())
        _, failing, _ = self.recorded(fail=lambda d: True)
        with failing, self.assertRaisesRegex(OSError, "simulated flush failure"):
            self.seal(snapshot)


class InterruptedMaintenanceTests(MaintenanceFixture):
    def interrupt(self, ticket):
        original = MODULE["atomic_write"]

        def interrupt(path, data, mode):
            if path == self.installer.bin / "egresslab-agent":
                raise OSError("simulated interruption after replacing helper")
            return original(path, data, mode)

        with mock.patch.dict(Installer.install.__globals__, {"atomic_write": interrupt}):
            with self.assertRaisesRegex(OSError, "simulated interruption"):
                self.maintained_install(2, self.maintenance_input(ticket))
        self.assertEqual(self.installer.inspect(), {"state": "interrupted"})

    def test_an_interrupted_install_resumes_or_rolls_back_under_its_ticket(self):
        for rollback in (False, True):
            with self.subTest(rollback=rollback):
                self.setUp()
                self.install(1)
                ticket = self.ticket(7)
                self.interrupt(ticket)
                self.assert_refused_unchanged(
                    "^Installation is still interrupted$",
                    lambda: self.seal(self.maintenance_input(ticket)),
                )
                operation = mock.Mock()
                self.assert_refused_unchanged(
                    "Another runtime maintenance is pending",
                    lambda: self.maintain(self.maintenance_input(self.ticket(8)), operation),
                )
                result = self.maintained_finish(self.maintenance_input(ticket), rollback)
                self.assert_sealed(ticket, result)
                self.assert_installed(1 if rollback else 2)

    def test_a_delayed_installer_cannot_change_a_sealed_maintenance(self):
        self.install(1)
        ticket = self.ticket(7)
        self.interrupt(ticket)
        self.assert_sealed(
            ticket, self.maintained_finish(self.maintenance_input(ticket), rollback=True)
        )
        self.assert_refused_unchanged(
            "already sealed", lambda: self.maintained_install(2, self.maintenance_input(ticket))
        )
        self.assert_installed(1)


class MaintainedUninstallTests(MaintenanceFixture):
    def setUp(self):
        super().setUp()
        self.install(1)
        self.installer.socket.parent.mkdir(parents=True)
        pairing = self.installer.config / "helper-auth.pub"
        pairing.write_bytes(KEY + b"\n")
        pairing.chmod(0o600)
        self.snapshot["authority"]["public_key_sha256"] = hashlib.sha256(
            bytes.fromhex(KEY.decode())
        ).hexdigest()

    def uninstall(self, ticket):
        snapshot = self.maintenance_input(ticket)
        return self.maintain(snapshot, lambda: self.installer.uninstall(snapshot, True))

    def test_an_interrupted_uninstall_resumes_under_its_ticket(self):
        ticket = self.ticket(3)
        remove = self.installer.remove

        def crashing(path):
            if path == self.installer.bin / "egresslab-helper":
                raise OSError("simulated crash")
            remove(path)

        with mock.patch.object(self.installer, "remove", crashing):
            with self.assertRaisesRegex(OSError, "simulated crash"):
                self.uninstall(ticket)
        self.assertEqual(self.installer.inspect(), {"state": "uninstall_interrupted"})
        self.assert_refused_unchanged(
            "^Uninstall is still interrupted$",
            lambda: self.seal(self.maintenance_input(ticket)),
        )
        result = self.uninstall(ticket)
        self.assert_sealed(ticket, result)
        self.assertEqual(result["state"], "absent")
        self.assertFalse(any((self.installer.bin / name).exists() for name in BINARIES))

    def test_uninstall_keeps_the_receipt_ledger(self):
        self.assert_sealed(self.ticket(1), self.seal(self.maintenance_input(self.ticket(1))))
        self.assert_sealed(self.ticket(2), self.uninstall(self.ticket(2)))
        self.assertEqual(
            sorted(p.name for p in self.installer.completed_maintenance.iterdir()),
            [f"maintenance_{n:032x}.json" for n in (1, 2)],
        )
        self.assert_refused_unchanged(
            "already sealed", lambda: self.uninstall(self.ticket(2))
        )


if __name__ == "__main__":
    unittest.main()
