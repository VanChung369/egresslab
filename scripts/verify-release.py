#!/usr/bin/env python3
"""Verify matching EgressLab release archives before extraction."""

import argparse
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import stat
import struct
import sys
import tarfile
import zipfile
import zlib

MAX_ARCHIVE = 128 * 1024 * 1024
MAX_UNPACKED = 256 * 1024 * 1024
MAX_MANIFEST = 64 * 1024
VERSION = re.compile(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?")
COMMIT = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"[0-9a-f]{64}")
CHECKSUM = re.compile(r"([0-9A-Fa-f]{64}) [ *](?:\./)?([A-Za-z0-9][A-Za-z0-9._-]*)")
COMMON_FILES = {
    "LICENSE",
    "README.md",
    "RELEASE-INFO.txt",
    "docs/ARCHITECTURE.md",
    "docs/DEV-LINUX-VM.md",
    "docs/PRIVILEGED-HELPER.md",
}
CONTROLLER_BINARIES = ("egresslab-controller", "egresslab-controller-lab")
RUNTIME_BINARIES = (
    "egresslab-agent",
    "egresslab-helper",
    "egresslab-helperctl",
    "egresslab-probe",
    "egresslab-proxy-dial",
    "egresslab-lab-recover",
)
METADATA_FIELDS = {"version", "commit", "role", "goos", "goarch"}
ARCHES = ("amd64", "arm64")
ZIP_METHODS = (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED)
ZIP_LOCAL_HEADER = struct.Struct("<4s5H3I2H")
ZIP_LOCAL_SIGNATURE = b"PK\x03\x04"
ZIP_DATA_DESCRIPTOR = 0x08
# Encrypted, compressed patched data and strong encryption: Python's reader refuses all three.
ZIP_UNSUPPORTED_FLAGS = 0x01 | 0x20 | 0x40


class VerificationError(ValueError):
    pass


def read_file(path, limit):
    flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NONBLOCK", 0)
    flags |= getattr(os, "O_NOFOLLOW", 0)
    with os.fdopen(os.open(path, flags), "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode):
            raise VerificationError(f"Expected a regular file: {path.name}")
        if info.st_size > limit:
            raise VerificationError(f"File exceeds size limit: {path.name}")
        data = stream.read(limit + 1)
    if len(data) > limit:
        raise VerificationError(f"File exceeds size limit: {path.name}")
    return data


def read_checksums(directory):
    entries = {}
    for line in (
        read_file(directory / "SHA256SUMS", MAX_MANIFEST).decode("ascii").splitlines()
    ):
        match = CHECKSUM.fullmatch(line)
        if not match:
            raise VerificationError("Malformed SHA256SUMS entry")
        digest, name = match.groups()
        if name in entries:
            raise VerificationError(f"Duplicate checksum entry: {name}")
        entries[name] = digest.lower()
    return entries


def release_info(data):
    if len(data) > MAX_MANIFEST:
        raise VerificationError("RELEASE-INFO.txt exceeds size limit")
    fields = {}
    for line in data.decode("ascii").splitlines():
        key, separator, value = line.partition("=")
        if not separator or key not in METADATA_FIELDS or key in fields or not value:
            raise VerificationError("Invalid RELEASE-INFO.txt")
        fields[key] = value
    if fields.keys() != METADATA_FIELDS:
        raise VerificationError("Incomplete RELEASE-INFO.txt")
    return fields


def executable_matches(data, os_name, arch):
    index = ARCHES.index(arch)
    if os_name == "linux":
        return (
            len(data) >= 64
            and data[:7] == b"\x7fELF\x02\x01\x01"
            and int.from_bytes(data[16:18], "little") in (2, 3)
            and int.from_bytes(data[18:20], "little") == (62, 183)[index]
        )
    if os_name == "darwin":
        return (
            len(data) >= 32
            and data[:4] == b"\xcf\xfa\xed\xfe"
            and int.from_bytes(data[4:8], "little") == (0x1000007, 0x100000C)[index]
            and int.from_bytes(data[12:16], "little") == 2
        )
    if len(data) < 64 or data[:2] != b"MZ":
        return False
    offset = int.from_bytes(data[60:64], "little")
    if offset < 64 or data[offset : offset + 4] != b"PE\0\0" or len(data) < offset + 26:
        return False
    machine, _, _, _, _, optional_size, characteristics = struct.unpack_from(
        "<HHIIIHH", data, offset + 4
    )
    return (
        machine == (0x8664, 0xAA64)[index]
        and characteristics & 0x2002 == 2
        and optional_size >= 2
        and len(data) >= offset + 24 + optional_size
        and data[offset + 24 : offset + 26] == b"\x0b\x02"
    )


def verify_members(members, expected):
    if members.keys() != expected:
        raise VerificationError("Archive is missing expected members")


def unpack_tar(data, expected, binaries):
    with gzip.GzipFile(fileobj=io.BytesIO(data)) as stream:
        payload = stream.read(MAX_UNPACKED + 1)
    if len(payload) > MAX_UNPACKED:
        raise VerificationError("Tar exceeds unpacked size limit")
    members = {}
    with tarfile.open(fileobj=io.BytesIO(payload), mode="r:") as archive:
        for member in archive:
            name = member.name
            if name not in expected or name in members:
                raise VerificationError("Unexpected or duplicate tar member")
            mode = 0o755 if name in binaries else 0o644
            if (
                member.type not in (tarfile.REGTYPE, tarfile.AREGTYPE)
                or member.sparse is not None
                or member.uid != 0
                or member.gid != 0
                or member.mode != mode
            ):
                raise VerificationError(f"Unsafe tar member: {name}")
            if name == "RELEASE-INFO.txt" and member.size > MAX_MANIFEST:
                raise VerificationError("RELEASE-INFO.txt exceeds size limit")
            with archive.extractfile(member) as stream:
                members[name] = stream.read()
        if len(payload) - archive.offset < 1024 or any(
            memoryview(payload)[archive.offset :]
        ):
            raise VerificationError("Invalid tar end of archive")
    verify_members(members, expected)
    return members


def zip_contents(data, member, directory, spans):
    offset = member.header_offset
    if offset < 0 or offset + ZIP_LOCAL_HEADER.size > directory:
        raise VerificationError(f"Invalid zip member header: {member.filename}")
    signature, _, flags, method, _, _, crc, compressed, size, name_size, extra_size = (
        ZIP_LOCAL_HEADER.unpack_from(data, offset)
    )
    start = offset + ZIP_LOCAL_HEADER.size
    name = data[start : start + name_size]
    start += name_size + extra_size
    stop = start + member.compress_size
    if (
        signature != ZIP_LOCAL_SIGNATURE
        or flags != member.flag_bits
        or method != member.compress_type
        or name != member.orig_filename.encode("ascii")
        or stop > directory
        or (
            not flags & ZIP_DATA_DESCRIPTOR
            and (crc, compressed, size)
            != (member.CRC, member.compress_size, member.file_size)
        )
    ):
        raise VerificationError(f"Invalid zip member header: {member.filename}")
    if any(offset < high and low < stop for low, high in spans):
        raise VerificationError(f"Overlapping zip members: {member.filename}")
    spans.append((offset, stop))
    raw = data[start:stop]
    if method == zipfile.ZIP_STORED:
        contents = raw
    else:
        inflater = zlib.decompressobj(-zlib.MAX_WBITS)
        contents = inflater.decompress(raw, member.file_size + 1)
        if not inflater.eof or inflater.unconsumed_tail or inflater.unused_data:
            raise VerificationError(
                f"Zip member does not match its declared size: {member.filename}"
            )
    if len(contents) != member.file_size or zlib.crc32(contents) != member.CRC:
        raise VerificationError(
            f"Zip member does not match its declared size or CRC: {member.filename}"
        )
    return contents


def unpack_zip(data, expected):
    members = {}
    spans = []
    total = 0
    with zipfile.ZipFile(io.BytesIO(data)) as archive:
        if not 0 <= archive.start_dir <= len(data):
            raise VerificationError("Invalid zip central directory")
        for member in archive.infolist():
            name = member.filename
            if member.orig_filename != name or name not in expected or name in members:
                raise VerificationError("Unexpected or duplicate zip member")
            file_type = stat.S_IFMT(member.external_attr >> 16)
            expected_type = stat.S_IFDIR if name == "docs/" else stat.S_IFREG
            if (
                file_type not in (0, expected_type)
                or member.flag_bits & ZIP_UNSUPPORTED_FLAGS
                or member.compress_type not in ZIP_METHODS
                or (name == "docs/" and member.file_size != 0)
            ):
                raise VerificationError(f"Unsafe zip member: {name}")
            total += member.file_size
            if total > MAX_UNPACKED or (
                name == "RELEASE-INFO.txt" and member.file_size > MAX_MANIFEST
            ):
                raise VerificationError("Zip member size limit exceeded")
            members[name] = zip_contents(data, member, archive.start_dir, spans)
    verify_members(members, expected)
    return members


def verify_archive(path, digest, version, commit, role, os_name, arch):
    binaries = RUNTIME_BINARIES if role == "runtime" else CONTROLLER_BINARIES
    try:
        data = read_file(path, MAX_ARCHIVE)
        if hashlib.sha256(data).hexdigest() != digest:
            raise VerificationError(f"SHA-256 mismatch: {path.name}")
        if os_name == "windows":
            binaries = tuple(name + ".exe" for name in binaries)
            members = unpack_zip(data, COMMON_FILES | set(binaries) | {"docs/"})
        else:
            members = unpack_tar(data, COMMON_FILES | set(binaries), binaries)
    except (MemoryError, zlib.error) as exc:
        raise VerificationError(
            f"Archive cannot be read or unpacked: {path.name}"
        ) from exc
    metadata = dict(
        version=version, commit=commit, role=role, goos=os_name, goarch=arch
    )
    if release_info(members["RELEASE-INFO.txt"]) != metadata:
        raise VerificationError(f"Release metadata mismatch: {path.name}")
    files = {name: members[name] for name in binaries}
    for name, contents in files.items():
        if not executable_matches(contents, os_name, arch):
            raise VerificationError(f"Executable platform mismatch: {name}")
    return {
        **metadata,
        "archive": path.name,
        "sha256": digest,
        "binaries": {
            name: hashlib.sha256(data).hexdigest() for name, data in files.items()
        },
    }, files


def release_arguments(parser):
    parser.add_argument("--version", required=True)
    parser.add_argument("--commit", required=True)


def validate_release(version, commit):
    if not VERSION.fullmatch(version) or not COMMIT.fullmatch(commit):
        raise VerificationError(
            "Expected a release version and a full lowercase commit SHA"
        )


def verify_pair(directory, version, commit, host_os, host_arch, guest_arch):
    validate_release(version, commit)
    digests = read_checksums(directory)
    extension = ".zip" if host_os == "windows" else ".tar.gz"
    controller = f"egresslab-controller-{host_os}-{host_arch}{extension}"
    runtime = f"egresslab-runtime-linux-{guest_arch}.tar.gz"
    if controller not in digests or runtime not in digests:
        raise VerificationError("Missing checksum for the requested release pair")
    report, _ = verify_archive(
        directory / controller,
        digests[controller],
        version,
        commit,
        "controller",
        host_os,
        host_arch,
    )
    guest, _ = verify_archive(
        directory / runtime,
        digests[runtime],
        version,
        commit,
        "runtime",
        "linux",
        guest_arch,
    )
    return {"controller": report, "runtime": guest}


ARCHIVE_ERRORS = (
    OSError,
    VerificationError,
    UnicodeError,
    EOFError,
    tarfile.TarError,
    zipfile.BadZipFile,
    zlib.error,
    NotImplementedError,
    RuntimeError,
)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("release_directory", type=Path)
    release_arguments(parser)
    parser.add_argument(
        "--host-os", choices=("windows", "darwin", "linux"), required=True
    )
    parser.add_argument("--host-arch", choices=ARCHES, required=True)
    parser.add_argument("--guest-arch", choices=ARCHES, required=True)
    args = parser.parse_args()
    try:
        report = verify_pair(
            args.release_directory,
            args.version,
            args.commit,
            args.host_os,
            args.host_arch,
            args.guest_arch,
        )
    except ARCHIVE_ERRORS as exc:
        print(f"REFUSED: {exc}", file=sys.stderr)
        return 1
    print(json.dumps(report, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
