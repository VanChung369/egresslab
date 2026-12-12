#!/usr/bin/env python3
"""Install, upgrade or uninstall a verified Linux runtime under persistent transactions."""

import argparse
from contextlib import ExitStack, contextmanager
import grp
import hashlib
import hmac
import ipaddress
import json
import os
from pathlib import Path
import platform
import pwd
import re
import shutil
import stat
import subprocess
import sys
import tempfile

MAX_VERIFIER = 1024 * 1024
MAX_SNAPSHOT = 64 * 1024
MACHINE_ID_LIMIT = 64
PUBLIC_DIRECTORY = 0o755
PRIVATE_DIRECTORY = 0o700
EXECUTABLE = 0o755
RUNTIME_TOOLS = ("ip", "nft", "wg", "sysctl", "ss", "cat", "setpriv", "nsenter")
# As the helper sees them: -probe-uid, -proxy-uid and -relay-uid.
RELAY_ACCOUNT = "egresslab-relay"
WORKER_ACCOUNTS = ("egresslab-probe", "egresslab-proxy", RELAY_ACCOUNT)
# RelayStoreDir in the helper, under the state directory.
RELAY_STORE = "transport"
WORKER_SHELL = "/usr/sbin/nologin"
NOLOGIN_SHELLS = frozenset((WORKER_SHELL, "/sbin/nologin", "/bin/false"))
USERADD_TIMEOUT = 30
ID_LIMIT = 2**32 - 1
VAULT_FILE = 0o600
VAULT_KEY_BYTES = 32
VAULT_KEY_NAME = "wg-vault.key"
VAULT_DATA_NAME = "wg-vault.json"
VAULT_IMPORT_NAME = "import.conf"
EPOCH_LEDGER_NAME = "helper-epochs.json"
# As the helper reads it (auth_linux.go): 64 hex characters, at most 128 bytes.
MAX_PUBLIC_KEY = 128
PUBLIC_KEY_FILE = "helper-auth.pub"
PUBLIC_KEY_MODE = 0o600
ED25519_PUBLIC_KEY = re.compile(rb"[0-9a-fA-F]{64}")
RUNTIME_ID = re.compile(r"runtime_[0-9a-f]{32}")
# As the helper reads it (multi_probe_config_linux.go); the helper checks the address.
PIN_FILE = "multi-probe-pin"
PIN_MODE = 0o600
MAX_PIN = 64
PIN_CHECK_TIMEOUT = 10
VAULT_CHECK_TIMEOUT = 30
STAGED_VAULT_REPORT = b'{"compatible":true,"vault_opened":true,"network_ready":false}\n'
INTERRUPTED = "interrupted"
ACTIVE = "active"
ACTIVATION_PENDING = "activation_pending"
# A helper has registered an epoch on this runtime; it is not running now.
ACTIVATED = "activated"
STOPPED_STATES = frozenset((ACTIVATION_PENDING, ACTIVATED))
USED_STATES = frozenset((ACTIVATED, ACTIVE))
# Written before an uninstall removes anything, removed last; the helper refuses to start meanwhile.
UNINSTALL_MARKER = "uninstall.pending"
UNINSTALLING = "uninstalling"
UNINSTALL_INTERRUPTED = "uninstall_interrupted"
AUTHORITY_ID = re.compile(r"authority_[0-9a-f]{32}")
MAINTENANCE_ID = re.compile(r"maintenance_[0-9a-f]{32}")
MAINTENANCE_RECORD = re.compile(r"maintenance_[0-9a-f]{32}\.json")
MAINTENANCE_VERSION = 1
MAINTENANCE_SEALED = "sealed"
MAINTENANCE_TICKET = frozenset(
    ("version", "maintenance_id", "runtime_id", "authority_id", "public_key_sha256")
)
MAINTENANCE_MODE = 0o600
MAX_MAINTENANCE_RECORDS = 4096
# What atomic_write leaves when killed, as tempfile names it; other names are not the installer's.
TEMPORARY = re.compile(r"\.egresslab-[a-z0-9_]{8}")
TRANSACTION_STAGE = re.compile(r"txn-[a-z0-9_]{8}")
TEMPORARY_MODES = frozenset((0o600, 0o644, 0o755))
MAX_TEMPORARY = 128 * 1024 * 1024
# Stage directories of set-multi-probe-pin, as tempfile.mkdtemp names them.
PIN_STAGE = re.compile(rf"\.{re.escape(PIN_FILE)}\.[a-z0-9_]{{8}}")
# provision-recovery-status names the next step; an anomaly is refused for review instead.
NEXT_RESUME_OR_ROLLBACK = "resume_or_rollback"
NEXT_PREPARE = "prepare-provisioning"
NEXT_VAULT_INIT = "vault-init"
NEXT_PAIR = "pair"
NEXT_SET_PIN = "set-multi-probe-pin"
NEXT_START_HELPER = "start_managed_helper"
NEXT_REVIEW_USED = "review_used_runtime"


def trusted(info, kind, owners, path):
    if not kind(info.st_mode) or info.st_uid not in owners or info.st_mode & 0o022:
        raise ValueError(f"Untrusted release verifier: {path}")


def load_verifier(path, owners):
    directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        trusted(os.fstat(directory), stat.S_ISDIR, owners, path.parent)
        fd = os.open(
            path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory
        )
    finally:
        os.close(directory)
    with os.fdopen(fd, "rb") as stream:
        trusted(os.fstat(stream.fileno()), stat.S_ISREG, owners, path)
        source = stream.read(MAX_VERIFIER + 1)
    if len(source) > MAX_VERIFIER:
        raise ValueError(f"Untrusted release verifier: {path}")
    namespace = {"__name__": "verify_release", "__file__": str(path)}
    exec(compile(source, str(path), "exec"), namespace)
    return namespace


try:
    release = load_verifier(
        Path(__file__).with_name("verify-release.py"), {0, os.geteuid()}
    )
except (OSError, ValueError) as exc:
    sys.exit(f"REFUSED: {exc}")
BINARIES = release["RUNTIME_BINARIES"]
# The recovery scanner goes last, so a resumed uninstall can scan for labs while it remains.
UNINSTALL_ORDER = (
    "egresslab-agent",
    "egresslab-helperctl",
    "egresslab-probe",
    "egresslab-proxy-dial",
    "egresslab-helper",
    "egresslab-lab-recover",
)
DIGEST = release["DIGEST"]
REFUSED = release["VerificationError"]
SYSTEM_PATH = "/usr/sbin:/usr/bin:/sbin:/bin"
ARCH = {"x86_64": "amd64", "aarch64": "arm64"}
# This domain is shared with runtimeIDFrom in egresslab-helper.
RUNTIME_ID_CONTEXT = b"egresslab-runtime-id-v1"


def version_key(version):
    core, _, suffix = version[1:].partition("-")
    return (
        tuple(map(int, core.split("."))),
        not suffix,
        tuple(
            (0, int(part)) if part.isdigit() else (1, part)
            for part in suffix.split(".")
        ),
    )


def canonical_ipv4(address):
    try:
        return str(ipaddress.IPv4Address(address)) == address
    except ValueError:
        return False


def require(condition, message):
    if not condition:
        raise REFUSED(message)


def fsync_directory(directory):
    fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def atomic_write(path, data, mode):
    with tempfile.NamedTemporaryFile(
        dir=path.parent, prefix=".egresslab-", delete=False
    ) as stream:
        temporary = Path(stream.name)
        try:
            os.fchmod(stream.fileno(), mode)
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
            os.replace(temporary, path)
            fsync_directory(path.parent)
        finally:
            temporary.unlink(missing_ok=True)


def json_bytes(value):
    return (json.dumps(value, indent=2, sort_keys=True) + "\n").encode()


def write_json(path, value, mode):
    atomic_write(path, json_bytes(value), mode)


# Never replaces: the link fails when the name exists, and the content is durable before it.
def create_json(path, value, mode):
    with tempfile.NamedTemporaryFile(
        dir=path.parent, prefix=".egresslab-", delete=False
    ) as stream:
        temporary = Path(stream.name)
        try:
            os.fchmod(stream.fileno(), mode)
            stream.write(json_bytes(value))
            stream.flush()
            os.fsync(stream.fileno())
            os.link(temporary, path)
        finally:
            temporary.unlink(missing_ok=True)
            fsync_directory(path.parent)


def read_snapshot(stream):
    snapshot = stream.read(MAX_SNAPSHOT + 1)
    require(len(snapshot) <= MAX_SNAPSHOT, "Reservation snapshot exceeds size limit")
    return snapshot


def parse_public_key(data):
    require(len(data) <= MAX_PUBLIC_KEY, "Public key exceeds size limit")
    value = data.strip()
    require(
        ED25519_PUBLIC_KEY.fullmatch(value) is not None, "Invalid Ed25519 public key"
    )
    return bytes.fromhex(value.decode("ascii"))


# Of the 32 decoded bytes, as the helper reports it and the controller's LabPublicKeySHA256.
def public_key_fingerprint(raw_key):
    return hashlib.sha256(raw_key).hexdigest()


def valid_authority(authority):
    return (
        isinstance(authority, dict)
        and set(authority) == {"id", "public_key_sha256"}
        and isinstance(authority["id"], str)
        and AUTHORITY_ID.fullmatch(authority["id"]) is not None
        and isinstance(authority["public_key_sha256"], str)
        and DIGEST.fullmatch(authority["public_key_sha256"]) is not None
    )


def valid_ticket(ticket):
    return (
        isinstance(ticket, dict)
        and set(ticket) == MAINTENANCE_TICKET
        and type(ticket["version"]) is int
        and ticket["version"] == MAINTENANCE_VERSION
        and isinstance(ticket["maintenance_id"], str)
        and MAINTENANCE_ID.fullmatch(ticket["maintenance_id"]) is not None
        and isinstance(ticket["runtime_id"], str)
        and RUNTIME_ID.fullmatch(ticket["runtime_id"]) is not None
        and valid_authority(ticket_authority(ticket))
    )


def ticket_authority(ticket):
    return {"id": ticket["authority_id"], "public_key_sha256": ticket["public_key_sha256"]}


def valid_digests(digests, empty=False):
    return (
        isinstance(digests, dict)
        and (set(digests) == set(BINARIES) or (empty and not digests))
        and all(
            isinstance(digest, str) and DIGEST.fullmatch(digest)
            for digest in digests.values()
        )
    )


class Installer:
    def __init__(self, root, arch, owner):
        self.root, self.arch, self.owner = root, arch, owner
        self.bin = root / "usr/local/bin"
        self.config = root / "etc/egresslab"
        self.state = root / "var/lib/egresslab"
        self.maintenance = self.state / "maintenance"
        self.staging = self.maintenance / "staging"
        self.transaction = self.maintenance / "transaction.json"
        self.completed_maintenance = self.maintenance / "completed"
        self.pending_maintenance = self.maintenance / "pending.json"
        self.receipt = self.config / "installation.json"
        self.uninstall_marker = self.state / UNINSTALL_MARKER
        self.socket = root / "run/egresslab/helper.sock"

    def directory(self, path, create=False, mode=PRIVATE_DIRECTORY):
        current = self.root
        parts = path.relative_to(self.root).parts
        for index, component in enumerate(("", *parts)):
            current /= component
            try:
                info = current.lstat()
            except FileNotFoundError:
                if not create:
                    raise
                created = mode if index == len(parts) else PUBLIC_DIRECTORY
                current.mkdir(mode=created)
                os.chmod(current, created)
                fsync_directory(current.parent)
                info = current.lstat()
            require(
                stat.S_ISDIR(info.st_mode)
                and info.st_uid == self.owner
                and not info.st_mode & 0o022,
                f"Unsafe installation directory: {current}",
            )

    def owned_file(self, path, mode, limit=release["MAX_ARCHIVE"]):
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as stream:
            info = os.fstat(stream.fileno())
            require(
                info.st_uid == self.owner
                and info.st_nlink == 1
                and info.st_mode == stat.S_IFREG | mode,
                f"Unsafe file owner, type or permissions: {path}",
            )
            require(info.st_size <= limit, f"File exceeds size limit: {path}")
            data = stream.read(limit + 1)
            require(len(data) <= limit, f"File exceeds size limit: {path}")
            return data

    def read_state(self, path, mode):
        try:
            self.directory(path.parent)
            data = self.owned_file(path, mode, release["MAX_MANIFEST"])
        except FileNotFoundError:
            return None
        fields = json.loads(data)
        require(isinstance(fields, dict), f"Invalid installation state: {path.name}")
        return fields

    @contextmanager
    def lock(self, path):
        import fcntl

        fd = os.open(
            path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600
        )
        try:
            info = os.fstat(fd)
            require(
                info.st_mode == stat.S_IFREG | 0o600
                and info.st_uid == self.owner
                and info.st_nlink == 1
                and info.st_size == 0,
                f"Unsafe lock file: {path.name}",
            )
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError as exc:
                raise REFUSED(f"Runtime is busy: {path.name}") from exc
            yield fd
        finally:
            os.close(fd)

    # The descriptors are held for the whole operation and lent to the candidate's vault check.
    @contextmanager
    def maintenance_locks(self):
        with ExitStack() as locked:
            maintenance_fd = locked.enter_context(
                self.lock(self.maintenance / "maintenance.lock")
            )
            self.check_processes()
            vault_fd = None
            vault = self.state / "vault"
            if os.path.lexists(vault):
                self.directory(vault)
                vault_fd = locked.enter_context(self.lock(vault / "vault.lock"))
                require(
                    not os.path.lexists(vault / VAULT_IMPORT_NAME),
                    "Finish or discard the pending vault import first",
                )
            yield maintenance_fd, vault_fd

    def validate_receipt(self, fields):
        require(
            isinstance(fields, dict)
            and set(fields) == {"version", "commit", "goarch", "binaries"}
            and isinstance(fields["version"], str)
            and isinstance(fields["commit"], str)
            and fields["goarch"] == self.arch
            and valid_digests(fields["binaries"]),
            "Invalid runtime installation receipt",
        )
        release["validate_release"](fields["version"], fields["commit"])

    def validate_transaction(self, fields):
        require(
            isinstance(fields, dict)
            and set(fields)
            == {"state", "stage", "new", "previous", "previous_binaries"}
            and fields["state"] == "installing"
            and isinstance(fields["stage"], str)
            and TRANSACTION_STAGE.fullmatch(fields["stage"])
            and valid_digests(fields["previous_binaries"], empty=True),
            "Invalid installation transaction",
        )
        self.validate_receipt(fields["new"])
        if fields["previous"] is not None:
            self.validate_receipt(fields["previous"])
            require(
                fields["previous"]["binaries"] == fields["previous_binaries"],
                "Invalid backup receipt",
            )

    def prepare(self):
        self.directory(self.bin, create=True, mode=PUBLIC_DIRECTORY)
        self.directory(self.config, create=True, mode=PUBLIC_DIRECTORY)

    # The unprivileged agent must be able to look for the uninstall marker; vault and maintenance stay private.
    def keep_state_searchable(self):
        if stat.S_IMODE(self.state.lstat().st_mode) != PUBLIC_DIRECTORY:
            os.chmod(self.state, PUBLIC_DIRECTORY)
            fsync_directory(self.state.parent)

    def helper_process(self):
        for process in Path("/proc").iterdir():
            if not process.name.isdigit():
                continue
            try:
                if process.stat().st_uid != 0:
                    continue
                name = Path(os.readlink(process / "exe")).name.removesuffix(
                    " (deleted)"
                )
            except (FileNotFoundError, ProcessLookupError):
                continue
            if name == "egresslab-helper":
                return True
        return False

    def check_processes(self):
        require(not os.path.lexists(self.socket), "Helper socket still exists")
        require(
            not self.helper_process(), "Stop the old helper before runtime maintenance"
        )
        self.check_relay_processes()

    # The relay account runs only relays, which outlive their helper until its next start retires them.
    # Any of a process's uids or gids counts; without the account nothing is looked for.
    def check_relay_processes(self):
        try:
            account = pwd.getpwnam(RELAY_ACCOUNT)
        except KeyError:
            return
        running = []
        for process in (self.root / "proc").iterdir():
            if not process.name.isdigit():
                continue
            try:
                # The name, cut to 15 bytes, may end inside a character.
                status = (process / "status").read_text("ascii", errors="replace")
            except (FileNotFoundError, ProcessLookupError):
                continue
            except OSError as exc:
                raise REFUSED("Cannot inspect relay processes") from exc
            lines = (line.split(":", 1) for line in status.splitlines() if ":" in line)
            ids = dict(lines)
            require({"Uid", "Gid"} <= ids.keys(), "Cannot inspect relay processes")
            uids, gids = ids["Uid"].split(), ids["Gid"].split()
            if str(account.pw_uid) in uids or str(account.pw_gid) in gids:
                running.append(process.name)
        require(
            not running,
            "Stop relay processes before runtime maintenance: " + ", ".join(running),
        )

    # Every runtime binary, the unprivileged agent included; a deleted executable still counts.
    def check_runtime_processes(self):
        running = []
        for process in (self.root / "proc").iterdir():
            if not process.name.isdigit():
                continue
            try:
                name = Path(os.readlink(process / "exe")).name
            except (FileNotFoundError, ProcessLookupError):
                continue
            except PermissionError as exc:
                raise REFUSED("Cannot inspect runtime processes") from exc
            if name.removesuffix(" (deleted)") in BINARIES:
                running.append(f"{process.name}:{name}")
        require(
            not running,
            "Stop runtime processes before runtime maintenance: " + ", ".join(running),
        )
        self.check_relay_processes()

    def runtime_id(self):
        fd = os.open(self.root / "etc/machine-id", os.O_RDONLY | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as stream:
            require(
                stat.S_ISREG(os.fstat(stream.fileno()).st_mode),
                "Invalid guest machine ID",
            )
            data = stream.read(MACHINE_ID_LIMIT + 1)
        machine = (
            data.decode("ascii", "replace").strip()
            if len(data) <= MACHINE_ID_LIMIT
            else ""
        )
        require(re.fullmatch(r"[0-9a-f]{32}", machine), "Invalid guest machine ID")
        return (
            "runtime_"
            + hmac.digest(bytes.fromhex(machine), RUNTIME_ID_CONTEXT, "sha256")[
                :16
            ].hex()
        )

    def maintenance_ticket(self, snapshot):
        require(
            snapshot is not None,
            "Runtime maintenance requires the host maintenance input on stdin",
        )
        data = json.loads(snapshot)
        require(isinstance(data, dict), "Invalid controller reservation snapshot")
        require(
            "maintenance" in data,
            "Runtime maintenance requires a maintenance ticket; upgrade the controller",
        )
        ticket = data["maintenance"]
        require(valid_ticket(ticket), "Invalid maintenance ticket")
        require(
            ticket["runtime_id"] == self.runtime_id(),
            "Maintenance runtime identity mismatch",
        )
        require(
            data.get("runtime_id") == ticket["runtime_id"]
            and data.get("authority") == ticket_authority(ticket),
            "Maintenance ticket does not match its snapshot",
        )
        paired = self.paired_fingerprint()
        require(
            paired is None or paired == ticket["public_key_sha256"],
            "Maintenance authority is not the paired controller",
        )
        return ticket

    def maintenance_record_path(self, ticket):
        return self.completed_maintenance / (ticket["maintenance_id"] + ".json")

    def sealed_record(self, ticket):
        record = self.read_state(self.maintenance_record_path(ticket), MAINTENANCE_MODE)
        require(
            record is None or record == {**ticket, "state": MAINTENANCE_SEALED},
            "Maintenance receipt does not match its ticket; review it by hand",
        )
        return record

    # Read-only: a sealed ticket returns its receipt and nothing runs again. The seal that published
    # it may not have flushed its name yet: a receipt the host acts on must survive a crash.
    def maintenance_receipt(self, snapshot):
        record = self.sealed_record(self.maintenance_ticket(snapshot))
        if record is not None:
            self.flush_maintenance_records()
        return record

    # Up to the state directory: a retry finds maintenance/ made by a run that died before its sync.
    def flush_maintenance_records(self):
        fsync_directory(self.completed_maintenance)
        fsync_directory(self.maintenance)
        fsync_directory(self.state)

    # Under the maintenance lock, before anything changes. The pending file pins one ticket, and so
    # one authority, until that ticket is sealed.
    def begin_maintenance(self, snapshot):
        ticket = self.maintenance_ticket(snapshot)
        require(
            self.sealed_record(ticket) is None,
            "Maintenance ticket is already sealed; read its receipt with seal-maintenance",
        )
        self.check_runtime_processes()
        self.directory(self.completed_maintenance, create=True)
        pending = self.read_state(self.pending_maintenance, MAINTENANCE_MODE)
        if pending is not None and pending != ticket:
            require(
                valid_ticket(pending) and self.sealed_record(pending) is not None,
                "Another runtime maintenance is pending on this runtime: "
                f"{pending.get('maintenance_id')}; review it by hand",
            )
            self.flush_maintenance_records()
            self.remove(self.pending_maintenance)
            pending = None
        if pending is None:
            with os.scandir(self.completed_maintenance) as entries:
                records = sum(
                    1 for entry in entries if MAINTENANCE_RECORD.fullmatch(entry.name)
                )
            require(
                records < MAX_MAINTENANCE_RECORDS,
                "The maintenance receipt ledger is full; review it by hand",
            )
            write_json(self.pending_maintenance, ticket, MAINTENANCE_MODE)
            require(
                self.read_state(self.pending_maintenance, MAINTENANCE_MODE) == ticket,
                "Maintenance ticket readback failed",
            )
        return ticket

    def seal_maintenance(self, ticket):
        require(
            not os.path.lexists(self.transaction), "Installation is still interrupted"
        )
        require(
            not os.path.lexists(self.uninstall_marker), "Uninstall is still interrupted"
        )
        self.check_runtime_processes()
        state = self.inspect()["state"]
        require(
            state in STOPPED_STATES or state == "absent",
            f"Runtime maintenance state is not stable: {state}",
        )
        require(
            self.read_state(self.pending_maintenance, MAINTENANCE_MODE) == ticket,
            "Maintenance ticket is not pending on this runtime",
        )
        record = {**ticket, "state": MAINTENANCE_SEALED}
        path = self.maintenance_record_path(ticket)
        try:
            create_json(path, record, MAINTENANCE_MODE)
        except FileExistsError:
            pass
        require(
            self.read_state(path, MAINTENANCE_MODE) == record,
            "Maintenance receipt readback failed",
        )
        self.flush_maintenance_records()
        self.remove(self.pending_maintenance)
        return record

    # Runs operation under the caller's maintenance locks. A ticket is required with any snapshot.
    def maintain(self, snapshot, operation):
        ticket = None if snapshot is None else self.begin_maintenance(snapshot)
        result = operation()
        if ticket is not None:
            try:
                result["maintenance"] = self.seal_maintenance(ticket)
            except REFUSED as exc:
                raise REFUSED(
                    f"The operation finished, but maintenance {ticket['maintenance_id']}"
                    f" is not sealed: {exc}"
                ) from exc
        return result

    def seal_pending(self, snapshot):
        record = self.maintenance_receipt(snapshot)
        if record is not None:
            return {"maintenance": record}
        self.directory(self.maintenance, create=True)
        with self.maintenance_locks():
            self.check_reservations(snapshot)
            ticket = self.begin_maintenance(snapshot)
            return {**self.inspect(), "maintenance": self.seal_maintenance(ticket)}

    def check_reservations(self, snapshot):
        # The snapshot comes from the stopped controller's authority on its host.
        require(
            snapshot is not None,
            "Runtime maintenance requires a fresh controller reservation snapshot",
        )
        data = json.loads(snapshot)
        require(
            isinstance(data, dict)
            and isinstance(data.get("authority"), dict)
            and isinstance(data.get("reservations"), list),
            "Invalid controller reservation snapshot",
        )
        authority = data["authority"]
        require(
            isinstance(authority.get("id"), str)
            and AUTHORITY_ID.fullmatch(authority["id"])
            and isinstance(authority.get("public_key_sha256"), str)
            and DIGEST.fullmatch(authority["public_key_sha256"]),
            "Invalid snapshot authority",
        )
        runtime_id = self.runtime_id()
        require(
            data.get("runtime_id") == runtime_id, "Snapshot belongs to another runtime"
        )
        for hold in data["reservations"]:
            require(
                isinstance(hold, dict) and isinstance(hold.get("owner"), dict),
                "Invalid reservation in snapshot",
            )
            runtime = hold["owner"].get("runtime_id")
            require(
                isinstance(runtime, str)
                and re.fullmatch(r"runtime_[0-9a-f]{32}", runtime),
                "Invalid reservation runtime in snapshot",
            )
            require(
                runtime != runtime_id,
                "The target runtime still has an active reservation",
            )
        return data

    def scan(self, staged_recovery, helper=None):
        for component in RUNTIME_TOOLS:
            require(
                shutil.which(component, path=SYSTEM_PATH),
                f"Missing runtime dependency: {component}",
            )
        if helper is not None:
            capability = subprocess.run(
                [str(helper), "maintenance-interface"],
                check=True,
                timeout=10,
                env={"PATH": SYSTEM_PATH},
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
            )
            require(
                capability.stdout == b"1\n",
                "Candidate helper lacks the required maintenance interface",
            )
        subprocess.run(
            [str(staged_recovery), "-require-empty"],
            check=True,
            timeout=70,
            env={"PATH": SYSTEM_PATH},
            stdin=subprocess.DEVNULL,
            stdout=sys.stderr,
        )

    def snapshot_binaries(self):
        binaries = {}
        for name in BINARIES:
            try:
                binaries[name] = self.owned_file(self.bin / name, EXECUTABLE)
            except FileNotFoundError:
                continue
        require(
            not binaries or set(binaries) == set(BINARIES),
            "Existing binaries form an incomplete set",
        )
        return binaries

    def installed_digests(self):
        try:
            self.directory(self.bin)
        except (OSError, REFUSED):
            return {}
        digests = {}
        for name in BINARIES:
            path = self.bin / name
            try:
                if stat.S_ISREG(path.lstat().st_mode):
                    digests[name] = hashlib.sha256(
                        self.owned_file(path, EXECUTABLE)
                    ).hexdigest()
            except (OSError, REFUSED):
                continue
        return digests

    def clean_staging(self):
        if not os.path.lexists(self.staging):
            return
        self.check_staging()
        for entry in self.staging.iterdir():
            shutil.rmtree(entry)
        fsync_directory(self.staging)

    # Staging and what a killed atomic_write left, both checked before anything is removed.
    def clean_leftovers(self):
        temporaries = self.atomic_temporaries()
        self.clean_staging()
        for path in temporaries:
            self.remove(path)

    def stage(self, path, contents):
        path.mkdir(mode=PRIVATE_DIRECTORY)
        fsync_directory(path.parent)
        for name, binary in contents.items():
            atomic_write(path / name, binary, EXECUTABLE)

    def read_staged(self, directory, digests):
        self.directory(directory)
        binaries = {
            name: self.owned_file(directory / name, EXECUTABLE) for name in digests
        }
        require(
            all(
                hashlib.sha256(binaries[name]).hexdigest() == digest
                for name, digest in digests.items()
            ),
            "Staged runtime fingerprint mismatch",
        )
        return binaries

    # The candidate proves it reads the vault before any binary is replaced. It runs under the
    # installer's locks, inherited; an older helper reading it would prove nothing about the new one.
    def check_candidate_vault(self, helper, lock_fds):
        status = self.provision_vault_status()
        require(
            status not in {"recovery_required", "pending_import"},
            "Existing vault requires manual recovery",
        )
        if status == "uninitialized":
            require(
                not os.path.lexists(self.state / "vault" / EPOCH_LEDGER_NAME),
                "Used runtime has no vault key",
            )
            return
        maintenance_fd, vault_fd = lock_fds
        require(
            maintenance_fd is not None and vault_fd is not None,
            "Candidate vault check requires both locks",
        )
        result = subprocess.run(
            [str(helper), "staged-vault-check", str(maintenance_fd), str(vault_fd)],
            pass_fds=(maintenance_fd, vault_fd),
            timeout=VAULT_CHECK_TIMEOUT,
            env={"PATH": SYSTEM_PATH},
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
        )
        require(
            result.returncode == 0 and result.stdout == STAGED_VAULT_REPORT,
            "Candidate helper cannot read the existing vault",
        )

    def finish(self, transaction, snapshot, rollback, *, lock_fds, vault_checked=False):
        self.require_no_uninstall()
        self.validate_transaction(transaction)
        stage = self.staging / transaction["stage"]
        candidate = transaction["new"]
        previous = transaction["previous"]
        previous_binaries = transaction["previous_binaries"]
        old = self.read_staged(stage / "previous", previous_binaries)
        if rollback:
            selected, receipt = old, previous
            # Legacy releases lack -require-empty. Keep the preflight scanner
            # separately so restoring them does not execute the candidate set.
            scanner = "egresslab-lab-recover"
            if previous is None:
                self.read_staged(
                    stage / "preflight", {scanner: candidate["binaries"][scanner]}
                )
                scan_directory = stage / "preflight"
            else:
                scan_directory = stage / "previous"
            helper = None
        else:
            scan_directory = stage / "candidate"
            selected, receipt = (
                self.read_staged(scan_directory, candidate["binaries"]),
                candidate,
            )
            helper = scan_directory / "egresslab-helper"
        self.check_processes()
        if (
            old
            or os.path.lexists(self.config / "vault")
            or os.path.lexists(self.state / "vault")
        ):
            self.check_reservations(snapshot)
        self.scan(scan_directory / "egresslab-lab-recover", helper)
        # install() checked under these same locks; a resume never trusts the interrupted run.
        # A rollback skips the check, so a candidate that cannot read the vault cannot block it.
        if not rollback and not vault_checked:
            self.check_candidate_vault(helper, lock_fds)
        self.check_processes()
        # Upgrade puts the maintenance-aware helper in place before its companions.
        # Rollback restores the helper last, including when the previous helper was legacy.
        helper = "egresslab-helper"
        companions = [name for name in BINARIES if name != helper]
        ordered = [*companions, helper] if rollback else [helper, *companions]
        for name in ordered:
            if name in selected:
                atomic_write(self.bin / name, selected[name], EXECUTABLE)
            else:
                (self.bin / name).unlink(missing_ok=True)
                fsync_directory(self.bin)
            if name == "egresslab-helper" and not rollback:
                self.check_processes()
        require(
            self.snapshot_binaries() == selected,
            "Installed runtime differs from the staged set",
        )
        if receipt is None:
            self.receipt.unlink(missing_ok=True)
            fsync_directory(self.config)
        else:
            write_json(self.receipt, receipt, 0o644)
            require(
                self.read_state(self.receipt, 0o644) == receipt,
                "Installation receipt readback failed",
            )
        self.transaction.unlink()
        fsync_directory(self.maintenance)
        # Committed: a cleanup failure is reported, never undone. The next install retries it.
        result = self.inspect()
        try:
            self.clean_leftovers()
        except (OSError, REFUSED) as exc:
            result["cleanup_pending"] = True
            print(
                f"WARNING: installation committed; cleanup pending: {exc}",
                file=sys.stderr,
            )
        return result

    def install(self, candidate, binaries, snapshot, *, lock_fds):
        self.require_no_uninstall()
        require(
            self.read_state(self.transaction, 0o600) is None,
            "An installation is interrupted; finish or roll back",
        )
        previous = self.read_state(self.receipt, 0o644)
        old = self.snapshot_binaries()
        old_digests = {
            name: hashlib.sha256(data).hexdigest() for name, data in old.items()
        }
        if previous is not None:
            self.validate_receipt(previous)
            require(
                previous["binaries"] == old_digests,
                "Previous runtime fingerprints do not match its receipt",
            )
            if previous == candidate:
                self.clean_leftovers()
                self.keep_state_searchable()
                return self.inspect()
            require(
                version_key(previous["version"]) < version_key(candidate["version"]),
                "Version downgrade or release replacement refused",
            )
        self.check_processes()
        if (
            old
            or os.path.lexists(self.config / "vault")
            or os.path.lexists(self.state / "vault")
        ):
            self.check_reservations(snapshot)
        self.clean_leftovers()
        self.directory(self.staging, create=True)
        stage = Path(tempfile.mkdtemp(prefix="txn-", dir=self.staging))
        try:
            fsync_directory(self.staging)
            self.stage(stage / "candidate", binaries)
            self.stage(stage / "previous", old)
            self.stage(
                stage / "preflight",
                {"egresslab-lab-recover": binaries["egresslab-lab-recover"]},
            )
            self.scan(
                stage / "preflight" / "egresslab-lab-recover",
                stage / "candidate" / "egresslab-helper",
            )
            self.read_staged(stage / "candidate", candidate["binaries"])
            self.check_candidate_vault(
                stage / "candidate" / "egresslab-helper", lock_fds
            )
            self.check_processes()
            self.keep_state_searchable()
            transaction = {
                "state": "installing",
                "stage": stage.name,
                "new": candidate,
                "previous": previous,
                "previous_binaries": old_digests,
            }
            write_json(self.transaction, transaction, 0o600)
        except Exception:
            if not os.path.lexists(self.transaction):
                shutil.rmtree(stage)
            raise
        return self.finish(
            transaction, snapshot, rollback=False, lock_fds=lock_fds, vault_checked=True
        )

    def refuse_both_interrupted(self):
        require(
            not os.path.lexists(self.uninstall_marker)
            or not os.path.lexists(self.transaction),
            "Both an installation and an uninstall are interrupted; review them by hand",
        )

    def require_no_uninstall(self):
        self.refuse_both_interrupted()
        require(
            not os.path.lexists(self.uninstall_marker),
            "An uninstall is interrupted; resume it first",
        )

    def validate_uninstall_marker(self, fields):
        require(
            isinstance(fields, dict)
            and set(fields) == {"state", "runtime_id", "authority", "installation"}
            and fields["state"] == UNINSTALLING
            and isinstance(fields["runtime_id"], str)
            and RUNTIME_ID.fullmatch(fields["runtime_id"]) is not None
            and valid_authority(fields["authority"]),
            "Invalid uninstall transaction",
        )
        require(
            hmac.compare_digest(fields["runtime_id"], self.runtime_id()),
            "Uninstall runtime identity mismatch",
        )
        self.validate_receipt(fields["installation"])

    def remove(self, path):
        path.unlink()
        fsync_directory(path.parent)

    # In removal order; each must still be the binary the receipt names.
    def remaining_binaries(self, digests):
        if not os.path.lexists(self.bin):
            return []
        self.directory(self.bin)
        remaining = []
        for name in UNINSTALL_ORDER:
            try:
                data = self.owned_file(self.bin / name, EXECUTABLE)
            except FileNotFoundError:
                continue
            require(
                hashlib.sha256(data).hexdigest() == digests[name],
                f"Installed binary differs from its receipt: {name}",
            )
            remaining.append(name)
        return remaining

    def atomic_temporaries(self):
        found = []
        for directory in (
            self.bin,
            self.config,
            self.maintenance,
            self.completed_maintenance,
            self.state,
        ):
            if not os.path.lexists(directory):
                continue
            self.directory(directory)
            with os.scandir(directory) as entries:
                found += [
                    self.atomic_temporary(entry)
                    for entry in entries
                    if TEMPORARY.fullmatch(entry.name)
                ]
        return found

    def atomic_temporary(self, entry):
        info = entry.stat(follow_symlinks=False)
        require(
            stat.S_ISREG(info.st_mode)
            and info.st_uid == self.owner
            and info.st_nlink == 1
            and stat.S_IMODE(info.st_mode) in TEMPORARY_MODES
            and info.st_size <= MAX_TEMPORARY,
            f"Unsafe installer temporary: {entry.path}",
        )
        return Path(entry.path)

    # Only the installer's own transaction directories, and no mount anywhere below:
    # rmtree would delete through it. mountinfo lists bind mounts on the same filesystem too.
    def check_staging(self):
        if not os.path.lexists(self.staging):
            return
        self.directory(self.staging)
        for entry in self.staging.iterdir():
            info = entry.lstat()
            require(
                stat.S_ISDIR(info.st_mode)
                and info.st_uid == self.owner
                and TRANSACTION_STAGE.fullmatch(entry.name) is not None,
                f"Unexpected staging entry: {entry.name}",
            )
        with open(self.root / "proc/self/mountinfo", "rb") as stream:
            points = [line.split()[4] for line in stream]
        prefix = os.fsencode(self.staging)
        require(
            not any(p == prefix or p.startswith(prefix + b"/") for p in points),
            "A filesystem is mounted in the installer staging directory",
        )

    def sync_directories(self):
        for directory in (
            self.bin,
            self.config,
            self.staging,
            self.completed_maintenance,
            self.maintenance,
            self.state,
        ):
            if os.path.lexists(directory):
                fsync_directory(directory)

    # Resumable. A killed run continues only under the runtime, authority and receipt its marker
    # was written with. Configuration, vault, accounts and runtime identity are never touched.
    def uninstall(self, snapshot, approved):
        require(approved, "Uninstall requires explicit approval")
        self.refuse_both_interrupted()
        require(
            not os.path.lexists(self.transaction),
            "An installation is interrupted; finish or roll back first",
        )
        held = self.check_reservations(snapshot)["authority"]
        authority = {key: held[key] for key in ("id", "public_key_sha256")}
        marker = self.read_state(self.uninstall_marker, 0o644)
        if marker is not None:
            self.validate_uninstall_marker(marker)
            require(
                marker["authority"] == authority,
                "Reservation authority changed during uninstall",
            )
            return self.remove_runtime(marker, resumed=True)
        inspected = self.inspect()
        state = inspected["state"]
        if state == "absent":
            self.check_runtime_processes()
            return {
                **inspected,
                "uninstalled": True,
                "already_absent": True,
                "data_preserved": True,
            }
        require(
            state in STOPPED_STATES,
            f"Uninstall requires a stopped, verified runtime, not {state}",
        )
        marker = {
            "state": UNINSTALLING,
            "runtime_id": self.runtime_id(),
            "authority": authority,
            "installation": self.read_state(self.receipt, 0o644),
        }
        return self.remove_runtime(marker, resumed=False)

    # Every check runs before anything is removed; a refusal after the marker leaves it to resume.
    def remove_runtime(self, marker, resumed):
        receipt = marker["installation"]
        current = self.read_state(self.receipt, 0o644)
        require(
            current is None or current == receipt,
            "Installation receipt changed during uninstall",
        )
        remaining = self.remaining_binaries(receipt["binaries"])
        require(
            tuple(remaining) == UNINSTALL_ORDER[len(UNINSTALL_ORDER) - len(remaining) :]
            and (current is not None or not remaining),
            "Uninstall state is inconsistent; review it by hand",
        )
        self.check_runtime_processes()
        # A helper older than the marker ignores it, so a resume scans again while it can.
        if "egresslab-lab-recover" in remaining:
            self.scan(self.bin / "egresslab-lab-recover")
        temporaries = self.atomic_temporaries()
        self.check_staging()
        if resumed:
            # The killed run may have renamed or unlinked without syncing.
            self.sync_directories()
        else:
            write_json(self.uninstall_marker, marker, 0o644)
            require(
                self.read_state(self.uninstall_marker, 0o644) == marker,
                "Uninstall marker readback failed",
            )
        self.check_runtime_processes()
        require(not os.path.lexists(self.socket), "Helper socket still exists")
        for name in remaining:
            self.remove(self.bin / name)
        self.check_runtime_processes()
        if current is not None:
            self.remove(self.receipt)
        self.clean_staging()
        for path in temporaries:
            self.remove(path)
        require(
            not os.path.lexists(self.receipt)
            and not any(os.path.lexists(self.bin / name) for name in BINARIES),
            "Runtime files remain after uninstall",
        )
        self.sync_directories()
        self.remove(self.uninstall_marker)
        return {**self.inspect(), "uninstalled": True, "data_preserved": True}

    def provision_file_exists(self, path, mode, size=None):
        try:
            self.directory(path.parent)
            info = path.lstat()
        except FileNotFoundError:
            return False
        require(
            stat.S_ISREG(info.st_mode)
            and info.st_uid == self.owner
            and info.st_nlink == 1
            and stat.S_IMODE(info.st_mode) == mode,
            f"Unsafe provisioning file: {path.name}",
        )
        require(
            size is None or info.st_size == size,
            f"Invalid provisioning file size: {path.name}",
        )
        return True

    # Metadata only: whether the vault opens is for the helper to find out.
    def provision_vault_status(self):
        key_dir, data_dir = self.config / "vault", self.state / "vault"
        for directory in (key_dir, data_dir):
            if os.path.lexists(directory):
                self.directory(directory)
                require(
                    stat.S_IMODE(directory.lstat().st_mode) == PRIVATE_DIRECTORY,
                    f"Vault directory must be mode {PRIVATE_DIRECTORY:04o}",
                )
        key_exists = self.provision_file_exists(
            key_dir / VAULT_KEY_NAME, VAULT_FILE, size=VAULT_KEY_BYTES
        )
        data_exists = self.provision_file_exists(data_dir / VAULT_DATA_NAME, VAULT_FILE)
        if os.path.lexists(data_dir / VAULT_IMPORT_NAME):
            return "pending_import"
        if data_exists and not key_exists:
            return "recovery_required"
        return "key_present" if key_exists else "uninitialized"

    # An account in use is reported, never changed: a conflicting one is refused for review.
    def provision_workers_status(self, agent_user):
        try:
            agent = pwd.getpwnam(agent_user)
        except KeyError:
            raise REFUSED(f"Unknown agent user: {agent_user}") from None
        require(
            0 < agent.pw_uid < ID_LIMIT and 0 < agent.pw_gid < ID_LIMIT,
            "Agent must use non-root UID and GID",
        )
        used_uids, used_gids = {agent.pw_uid}, {agent.pw_gid}
        workers = {}
        for name in WORKER_ACCOUNTS:
            try:
                user = pwd.getpwnam(name)
            except KeyError:
                workers[name] = {"state": "missing"}
                continue
            require(
                0 < user.pw_uid < ID_LIMIT
                and 0 < user.pw_gid < ID_LIMIT
                and user.pw_uid not in used_uids
                and user.pw_gid not in used_gids,
                f"Conflicting worker identity: {name}",
            )
            require(
                user.pw_shell in NOLOGIN_SHELLS, f"Interactive worker shell: {name}"
            )
            require(
                set(os.getgrouplist(name, user.pw_gid)) == {user.pw_gid},
                f"Worker has supplementary groups: {name}",
            )
            self.require_dedicated(user)
            used_uids.add(user.pw_uid)
            used_gids.add(user.pw_gid)
            workers[name] = {"state": "present", "uid": user.pw_uid, "gid": user.pw_gid}
        return workers

    # Local accounts on the Ubuntu guest; enumeration proves nothing for a remote directory service.
    def require_dedicated(self, user):
        name = user.pw_name
        try:
            group = grp.getgrgid(user.pw_gid)
        except KeyError:
            raise REFUSED(f"Worker requires a dedicated group: {name}") from None
        require(group.gr_name == name, f"Worker requires a dedicated group: {name}")
        require(
            all(member == name for member in group.gr_mem),
            f"Worker group contains another user: {name}",
        )
        for account in pwd.getpwall():
            if account.pw_name == name:
                continue
            require(account.pw_uid != user.pw_uid, f"Worker UID is shared: {name}")
            require(
                account.pw_gid != user.pw_gid, f"Worker primary GID is shared: {name}"
            )

    # A group left without its account is never adopted.
    def require_no_worker_group(self, name):
        try:
            grp.getgrnam(name)
        except KeyError:
            return
        raise REFUSED(f"Existing group requires manual review: {name}")

    # Never usermod, groupmod or userdel: an account in place is checked and kept, a bad one refused.
    def create_worker(self, name):
        require(name in WORKER_ACCOUNTS, "Unsupported worker account")
        useradd = shutil.which("useradd", path=SYSTEM_PATH)
        require(useradd is not None, "Missing runtime dependency: useradd")
        require(
            (self.root / WORKER_SHELL.removeprefix("/")).is_file(),
            "Missing nologin shell",
        )
        self.require_no_worker_group(name)
        subprocess.run(
            [
                useradd,
                "--system",
                "--user-group",
                "--no-create-home",
                "--shell",
                WORKER_SHELL,
                name,
            ],
            check=True,
            timeout=USERADD_TIMEOUT,
            env={"PATH": SYSTEM_PATH},
            stdin=subprocess.DEVNULL,
            stdout=sys.stderr,
        )

    # Guest-side traces only: a runtime once trusted or used also needs the host authority checked.
    def require_fresh_provisioning(self, expected_runtime_id):
        require(RUNTIME_ID.fullmatch(expected_runtime_id), "Invalid runtime ID")
        self.check_processes()
        installation = self.inspect()
        require(
            installation["state"] == ACTIVATION_PENDING,
            f"Expected a stopped, verified runtime, not {installation['state']}",
        )
        require(
            hmac.compare_digest(self.runtime_id(), expected_runtime_id),
            "Runtime identity mismatch",
        )
        self.require_unused_runtime()
        self.scan(self.bin / "egresslab-lab-recover")
        self.check_processes()

    def require_unused_runtime(self):
        vault = self.state / "vault"
        for name in (VAULT_DATA_NAME, VAULT_IMPORT_NAME, EPOCH_LEDGER_NAME):
            require(
                not os.path.lexists(vault / name),
                f"Existing runtime state requires review: {name}",
            )

    # The vault data is the helper's to create, read and write.
    def prepare_vault_directories(self):
        for directory in (self.config / "vault", self.state / "vault"):
            self.directory(directory, create=True, mode=PRIVATE_DIRECTORY)
            require(
                stat.S_IMODE(directory.lstat().st_mode) == PRIVATE_DIRECTORY,
                f"Unsafe vault directory: {directory}",
            )

    # Missing, or a private directory of the installer's owner; anything else is refused for review.
    def relay_store_present(self):
        directory = self.state / RELAY_STORE
        try:
            info = directory.lstat()
        except FileNotFoundError:
            return False
        require(
            stat.S_ISDIR(info.st_mode)
            and info.st_uid == self.owner
            and stat.S_IMODE(info.st_mode) == PRIVATE_DIRECTORY,
            f"Unsafe relay store: {directory}",
        )
        return True

    # Only provisioning of an unused runtime creates it; the helper opens it and never makes it again.
    def prepare_relay_store(self):
        if not self.relay_store_present():
            self.directory(self.state / RELAY_STORE, create=True, mode=PRIVATE_DIRECTORY)
            require(self.relay_store_present(), "Relay store not created")

    # Under the maintenance lock. A worker made before a failure is checked, not removed, on the next run.
    def prepare_provisioning(self, agent_user, expected_runtime_id):
        self.require_fresh_provisioning(expected_runtime_id)
        status = self.provision_status(agent_user)
        require(
            status["vault"] in {"uninitialized", "key_present"},
            "Vault requires manual recovery",
        )
        self.relay_store_present()
        missing = [
            name
            for name, worker in status["workers"].items()
            if worker["state"] == "missing"
        ]
        for name in missing:
            self.require_no_worker_group(name)
        for name in missing:
            self.create_worker(name)
        workers = self.provision_workers_status(agent_user)
        require(
            all(worker["state"] == "present" for worker in workers.values()),
            "Worker provisioning incomplete",
        )
        self.prepare_vault_directories()
        self.prepare_relay_store()
        return self.provision_status(agent_user)

    # Configures the key only; whether the controller authenticates the running helper is J3.C.08.
    def pair_controller(
        self, agent_user, expected_runtime_id, public_key_data, expected_fingerprint
    ):
        raw_key = parse_public_key(public_key_data)
        fingerprint = public_key_fingerprint(raw_key)
        require(DIGEST.fullmatch(expected_fingerprint), "Invalid expected fingerprint")
        require(
            hmac.compare_digest(fingerprint, expected_fingerprint),
            "Controller fingerprint mismatch",
        )
        self.require_fresh_provisioning(expected_runtime_id)
        status = self.provision_status(agent_user)
        require(
            all(worker["state"] == "present" for worker in status["workers"].values()),
            "Prepare the worker accounts first",
        )
        require(status["vault"] == "key_present", "Vault key is not initialized")
        path = self.config / PUBLIC_KEY_FILE
        try:
            paired = parse_public_key(
                self.owned_file(path, PUBLIC_KEY_MODE, MAX_PUBLIC_KEY)
            )
        except FileNotFoundError:
            paired = None
        if paired is None:
            atomic_write(path, raw_key.hex().encode() + b"\n", PUBLIC_KEY_MODE)
            state = "configured"
        else:
            require(
                hmac.compare_digest(paired, raw_key),
                "Runtime is paired with another controller key",
            )
            state = "unchanged"
        return {
            "runtime_id": status["runtime_id"],
            "pairing_state": state,
            "public_key_sha256": fingerprint,
            "authenticated": False,
            "activation_allowed": False,
        }

    def paired_fingerprint(self):
        try:
            key = parse_public_key(
                self.owned_file(
                    self.config / PUBLIC_KEY_FILE, PUBLIC_KEY_MODE, MAX_PUBLIC_KEY
                )
            )
        except FileNotFoundError:
            return None
        return public_key_fingerprint(key)

    # Under the maintenance lock. A stage left by a killed run was never configuration; anything else
    # under a stage name is refused for review.
    def clear_pin_stages(self):
        cleared = False
        for name in sorted(os.listdir(self.config)):
            if not PIN_STAGE.fullmatch(name):
                continue
            stage = self.config / name
            info = stage.lstat()
            entries = os.listdir(stage) if stat.S_ISDIR(info.st_mode) else None
            require(
                entries is not None
                and info.st_uid == self.owner
                and stat.S_IMODE(info.st_mode) == PRIVATE_DIRECTORY
                and set(entries) <= {PIN_FILE},
                f"Unsafe provisioning stage: {name}",
            )
            if entries:
                self.owned_file(stage / PIN_FILE, PIN_MODE, MAX_PIN)
                (stage / PIN_FILE).unlink()
            stage.rmdir()
            cleared = True
        if cleared:
            fsync_directory(self.config)

    def check_pin(self, path, address):
        result = subprocess.run(
            [str(self.bin / "egresslab-helper"), "check-multi-probe-pin", str(path)],
            check=True,
            timeout=PIN_CHECK_TIMEOUT,
            env={"PATH": SYSTEM_PATH},
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
        )
        require(
            result.stdout == address.encode() + b"\n",
            "Helper read another multi-probe pin",
        )

    # The address is chosen and verified by the operator; the helper's own rules decide the file.
    def set_multi_probe_pin(self, expected_runtime_id, address):
        require(canonical_ipv4(address), "Invalid multi-probe pin address")
        self.require_fresh_provisioning(expected_runtime_id)
        self.clear_pin_stages()
        path = self.config / PIN_FILE
        data = address.encode() + b"\n"
        try:
            existing = self.owned_file(path, PIN_MODE, MAX_PIN)
        except FileNotFoundError:
            existing = None
        if existing is not None:
            require(
                existing.removesuffix(b"\n") == address.encode(),
                "Runtime already has another multi-probe pin",
            )
            self.check_pin(path, address)
            state = "unchanged"
        else:
            stage = Path(tempfile.mkdtemp(prefix=f".{PIN_FILE}.", dir=self.config))
            staged = stage / PIN_FILE
            try:
                fd = os.open(
                    staged,
                    os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                    PIN_MODE,
                )
                with os.fdopen(fd, "wb") as stream:
                    stream.write(data)
                    stream.flush()
                    os.fsync(stream.fileno())
                self.check_pin(staged, address)
                os.rename(staged, path)
                fsync_directory(self.config)
            finally:
                staged.unlink(missing_ok=True)
                stage.rmdir()
            state = "configured"
        return {
            "runtime_id": self.runtime_id(),
            "pin_state": state,
            "authenticated": False,
            "activation_allowed": False,
        }

    def provision(
        self,
        command,
        agent_user,
        expected_runtime_id,
        approved,
        public_key_data=None,
        fingerprint=None,
        address=None,
    ):
        require(approved, "Explicit provisioning approval required")
        state = self.inspect()["state"]
        require(
            state == ACTIVATION_PENDING,
            f"Expected a stopped, verified runtime, not {state}",
        )
        self.directory(self.maintenance)
        with ExitStack() as locked:
            locked.enter_context(self.lock(self.maintenance / "maintenance.lock"))
            vault = self.state / "vault"
            if os.path.lexists(vault):
                self.directory(vault)
                locked.enter_context(self.lock(vault / "vault.lock"))
            if command == "prepare-provisioning":
                return self.prepare_provisioning(agent_user, expected_runtime_id)
            if command == "set-multi-probe-pin":
                return self.set_multi_probe_pin(expected_runtime_id, address)
            return self.pair_controller(
                agent_user, expected_runtime_id, public_key_data, fingerprint
            )

    def provision_status(self, agent_user):
        installation = self.inspect()
        require(
            installation["state"] in STOPPED_STATES,
            f"Provisioning requires a stopped, verified installation, not {installation['state']}",
        )
        pin = self.provision_file_exists(self.config / PIN_FILE, PIN_MODE)
        return {
            "installation_state": installation["state"],
            "runtime_id": self.runtime_id(),
            "workers": self.provision_workers_status(agent_user),
            "vault": self.provision_vault_status(),
            "multi_probe_pin": "present" if pin else "missing",
            "authenticated": False,
            "activation_allowed": False,
        }

    # Reads only the committed files, takes no lock and writes nothing; every mutating command checks
    # again. The guest cannot see the host authority, so a used runtime is only ever reviewed.
    def provision_recovery_status(
        self, agent_user, expected_runtime_id, expected_fingerprint
    ):
        require(RUNTIME_ID.fullmatch(expected_runtime_id), "Invalid runtime ID")
        require(DIGEST.fullmatch(expected_fingerprint), "Invalid expected fingerprint")
        require(
            hmac.compare_digest(self.runtime_id(), expected_runtime_id),
            "Runtime identity mismatch",
        )
        state = self.inspect()["state"]
        result = {
            "runtime_id": expected_runtime_id,
            "installation_state": state,
            "next_action": None,
            "activation_allowed": False,
            "host_authority_checked": False,
        }
        if state == INTERRUPTED:
            result["next_action"] = NEXT_RESUME_OR_ROLLBACK
            return result
        require(
            state == ACTIVATION_PENDING or state in USED_STATES,
            f"Provisioning recovery requires a managed installation, not {state}",
        )
        paired = self.paired_fingerprint()
        require(
            paired is None or hmac.compare_digest(paired, expected_fingerprint),
            "Runtime is paired with another controller key",
        )
        result["pairing"] = "missing" if paired is None else "matches"
        if state in USED_STATES:
            result["next_action"] = NEXT_REVIEW_USED
            return result
        status = self.provision_status(agent_user)
        require(
            status["vault"] in {"uninitialized", "key_present"},
            "Vault requires manual recovery",
        )
        self.require_unused_runtime()
        for name, worker in status["workers"].items():
            if worker["state"] == "missing":
                self.require_no_worker_group(name)
        directories = self.relay_store_present() and all(
            os.path.lexists(directory / "vault")
            for directory in (self.config, self.state)
        )
        if not directories or any(
            worker["state"] == "missing" for worker in status["workers"].values()
        ):
            next_action = NEXT_PREPARE
        elif status["vault"] == "uninitialized":
            next_action = NEXT_VAULT_INIT
        elif paired is None:
            next_action = NEXT_PAIR
        elif status["multi_probe_pin"] == "missing":
            next_action = NEXT_SET_PIN
        else:
            next_action = NEXT_START_HELPER
        result.update(
            workers=status["workers"],
            vault=status["vault"],
            multi_probe_pin=status["multi_probe_pin"],
            next_action=next_action,
        )
        return result

    def inspect(self):
        marker = self.read_state(self.uninstall_marker, 0o644)
        if marker is not None:
            self.refuse_both_interrupted()
            self.validate_uninstall_marker(marker)
            return {"state": UNINSTALL_INTERRUPTED}
        if os.path.lexists(self.transaction):
            return {"state": INTERRUPTED}
        receipt = self.read_state(self.receipt, 0o644)
        if receipt is None:
            state = (
                "unmanaged"
                if any(os.path.lexists(self.bin / name) for name in BINARIES)
                else "absent"
            )
            return {"architecture": self.arch, "state": state}
        self.validate_receipt(receipt)
        if self.installed_digests() != receipt["binaries"]:
            state = "modified"
        elif os.path.lexists(self.socket) or self.helper_process():
            state = ACTIVE
        elif os.path.lexists(self.state / "vault" / EPOCH_LEDGER_NAME):
            state = ACTIVATED
        else:
            state = ACTIVATION_PENDING
        return {"state": state, "installation": receipt}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("inspect")
    provision = commands.add_parser(
        "provision-status", help="report worker accounts and the vault; changes nothing"
    )
    provision.add_argument("--agent-user", required=True)
    recovery_status = commands.add_parser(
        "provision-recovery-status",
        help="report the next provisioning step; changes nothing",
    )
    for option in ("--agent-user", "--runtime-id", "--fingerprint"):
        recovery_status.add_argument(option, required=True)
    prepare = commands.add_parser(
        "prepare-provisioning",
        help="create missing worker accounts, the vault directories and the relay store",
    )
    pair = commands.add_parser(
        "pair", help="configure the controller public key, read from stdin"
    )
    pin = commands.add_parser(
        "set-multi-probe-pin",
        help="install the verified ident.me address on a fresh runtime",
    )
    for command in (prepare, pair):
        command.add_argument("--agent-user", required=True)
    for command in (prepare, pair, pin):
        command.add_argument("--runtime-id", required=True)
        command.add_argument("--approve", action="store_true")
    pair.add_argument("--fingerprint", required=True)
    pin.add_argument("--address", required=True)
    install = commands.add_parser("install")
    install.add_argument("archive", type=Path)
    install.add_argument("--sha256", required=True)
    release["release_arguments"](install)
    install.add_argument(
        "--reservations",
        choices=("-",),
        help="read the host maintenance snapshot from stdin",
    )
    uninstall = commands.add_parser(
        "uninstall", help="remove verified runtime binaries; preserve user data"
    )
    uninstall.add_argument("--approve", action="store_true")
    uninstall.add_argument(
        "--reservations",
        choices=("-",),
        required=True,
        help="read the host maintenance snapshot from stdin",
    )
    seal = commands.add_parser(
        "seal-maintenance",
        help="return the sealed receipt, or seal the ticket of a stable runtime; installs nothing",
    )
    seal.add_argument(
        "--reservations",
        choices=("-",),
        required=True,
        help="read the host maintenance input from stdin",
    )
    for operation in ("resume", "rollback"):
        recovery = commands.add_parser(operation)
        recovery.add_argument(
            "--reservations",
            choices=("-",),
            help="read the host maintenance snapshot from stdin",
        )
    args = parser.parse_args()
    os.umask(0o077)
    try:
        require(
            platform.system() == "Linux" and platform.machine() in ARCH,
            "Expected a supported Linux guest",
        )
        require(
            os.geteuid() == 0 and os.getegid() == 0,
            "Run as root inside the target Linux guest",
        )
        installer = Installer(Path("/"), ARCH[platform.machine()], 0)
        if args.command == "inspect":
            print(json.dumps(installer.inspect(), indent=2, sort_keys=True))
            return 0
        if args.command == "provision-status":
            print(
                json.dumps(
                    installer.provision_status(args.agent_user),
                    indent=2,
                    sort_keys=True,
                )
            )
            return 0
        if args.command == "provision-recovery-status":
            result = installer.provision_recovery_status(
                args.agent_user, args.runtime_id, args.fingerprint
            )
            print(json.dumps(result, indent=2, sort_keys=True))
            return 0
        if args.command in {"prepare-provisioning", "pair", "set-multi-probe-pin"}:
            key_data = (
                sys.stdin.buffer.read(MAX_PUBLIC_KEY + 1)
                if args.command == "pair"
                else None
            )
            result = installer.provision(
                args.command,
                getattr(args, "agent_user", None),
                args.runtime_id,
                args.approve,
                key_data,
                getattr(args, "fingerprint", None),
                getattr(args, "address", None),
            )
            print(json.dumps(result, indent=2, sort_keys=True))
            return 0
        if args.command == "install":
            release["validate_release"](args.version, args.commit)
            require(
                DIGEST.fullmatch(args.sha256),
                "Expected an independently verified SHA-256 digest",
            )
            report, binaries = release["verify_archive"](
                args.archive,
                args.sha256,
                args.version,
                args.commit,
                "runtime",
                "linux",
                installer.arch,
            )
            candidate = {
                key: report[key] for key in ("version", "commit", "goarch", "binaries")
            }
        snapshot = read_snapshot(sys.stdin.buffer) if args.reservations == "-" else None
        if args.command == "seal-maintenance":
            print(json.dumps(installer.seal_pending(snapshot), indent=2, sort_keys=True))
            return 0
        installer.directory(installer.maintenance, create=True)
        with installer.maintenance_locks() as lock_fds:

            def operation():
                if args.command == "uninstall":
                    return installer.uninstall(snapshot, args.approve)
                installer.prepare()
                if args.command == "install":
                    return installer.install(
                        candidate, binaries, snapshot, lock_fds=lock_fds
                    )
                pending = installer.read_state(installer.transaction, 0o600)
                require(pending is not None, "No interrupted installation to reconcile")
                return installer.finish(
                    pending,
                    snapshot,
                    rollback=args.command == "rollback",
                    lock_fds=lock_fds,
                )

            result = installer.maintain(snapshot, operation)
    except (*release["ARCHIVE_ERRORS"], subprocess.SubprocessError, ValueError) as exc:
        print(f"REFUSED: {exc}", file=sys.stderr)
        return 1
    print(json.dumps(result, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
