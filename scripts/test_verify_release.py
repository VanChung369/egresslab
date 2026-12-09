import hashlib
import io
from pathlib import Path
import runpy
import struct
import tarfile
import tempfile
import tracemalloc
import unittest
from unittest import mock
import warnings
import zipfile
import zlib

VERIFY = runpy.run_path(str(Path(__file__).with_name("verify-release.py")))
verify_pair = VERIFY["verify_pair"]
VerificationError = VERIFY["VerificationError"]
VERSION = "v0.3.0-alpha.7"
COMMIT = "a" * 40


def executable(os_name, arch):
    fixed = bytearray(256)
    arm = arch == "arm64"
    if os_name == "linux":
        fixed[:7] = b"\x7fELF\x02\x01\x01"
        struct.pack_into("<HH", fixed, 16, 2, 183 if arm else 62)
    elif os_name == "darwin":
        struct.pack_into(
            "<IIII", fixed, 0, 0xFEEDFACF, 0x100000C if arm else 0x1000007, 0, 2
        )
    else:
        fixed[:2] = b"MZ"
        struct.pack_into(
            "<I4sHHIIIHHH",
            fixed,
            60,
            64,
            b"PE\0\0",
            0xAA64 if arm else 0x8664,
            0,
            0,
            0,
            0,
            2,
            2,
            0x20B,
        )
    return bytes(fixed)


LOCAL, CENTRAL = (b"PK\x03\x04", 30), (b"PK\x01\x02", 46)


def header(data, kind, name):
    signature, name_at = kind
    offset = data.index(signature)
    while data[offset + name_at : offset + name_at + len(name)] != name:
        offset = data.index(signature, offset + 4)
    return offset


def declare_zeros(data, name, size):
    crc = zlib.crc32(bytes(size))
    for kind, crc_at, size_at in ((LOCAL, 14, 22), (CENTRAL, 16, 24)):
        offset = header(data, kind, name)
        struct.pack_into("<I", data, offset + crc_at, crc)
        struct.pack_into("<I", data, offset + size_at, size)


def single_zip(*members):
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w") as archive:
        for name, contents in members:
            archive.writestr(name, contents)
    return bytearray(buffer.getvalue())


class PackageFixture(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)

    def package(
        self,
        role,
        os_name,
        arch,
        *,
        omit=None,
        extra=None,
        duplicate=None,
        owner=None,
        mode=None,
        link=None,
        metadata=None,
        binary_arch=None,
        compression=zipfile.ZIP_STORED,
        bomb=0,
    ):
        windows = os_name == "windows"
        names = (
            VERIFY["RUNTIME_BINARIES"]
            if role == "runtime"
            else VERIFY["CONTROLLER_BINARIES"]
        )
        binaries = {name + (".exe" if windows else "") for name in names}
        manifest = dict(
            version=VERSION, commit=COMMIT, role=role, goos=os_name, goarch=arch
        )
        manifest.update(metadata or {})
        members = [
            (name, b"documentation")
            for name in sorted(VERIFY["COMMON_FILES"] - {"RELEASE-INFO.txt"})
        ]
        members.append(
            (
                "RELEASE-INFO.txt",
                "".join(f"{k}={v}\n" for k, v in manifest.items()).encode(),
            )
        )
        members.extend(
            (name, executable(os_name, binary_arch or arch))
            for name in sorted(binaries)
        )
        if windows:
            members.append(("docs/", b""))
        members = [(name, contents) for name, contents in members if name != omit]
        if extra:
            members.append((extra, b"unwanted"))
        if duplicate:
            members.append(next(item for item in members if item[0] == duplicate))
        path = self.directory / (
            f"egresslab-{role}-{os_name}-{arch}" + (".zip" if windows else ".tar.gz")
        )
        if windows:
            buffer = io.BytesIO()
            with zipfile.ZipFile(
                buffer, "w", compression
            ) as archive, warnings.catch_warnings():
                warnings.simplefilter("ignore", UserWarning)
                for name, contents in members:
                    if link and name == "README.md":
                        member = zipfile.ZipInfo(name)
                        member.create_system = 3
                        member.external_attr = 0o120777 << 16
                        archive.writestr(member, b"somewhere")
                    elif bomb and name == "README.md":
                        member = zipfile.ZipInfo(name)
                        member.compress_type = zipfile.ZIP_DEFLATED
                        chunk = bytes(1024 * 1024)
                        with archive.open(member, "w") as stream:
                            for _ in range(bomb // len(chunk)):
                                stream.write(chunk)
                    else:
                        archive.writestr(name, contents)
            data = bytearray(buffer.getvalue())
            if bomb:
                declare_zeros(data, b"README.md", len(b"documentation"))
            path.write_bytes(data)
        else:
            with tarfile.open(path, "w:gz") as archive:
                for name, contents in members:
                    member = tarfile.TarInfo(name)
                    member.size = len(contents)
                    member.mode = (mode or 0o755) if name in binaries else 0o644
                    member.uid = owner or 0
                    if link and name == "README.md":
                        member.type = link
                        member.linkname = "LICENSE"
                        member.size = 0
                    archive.addfile(member, io.BytesIO(contents))
        return path

    def checksums(self, duplicate=None):
        manifest = [
            f"{hashlib.sha256(p.read_bytes()).hexdigest()}  ./{p.name}\n"
            for p in sorted(self.directory.iterdir())
            if p.name != "SHA256SUMS"
        ]
        if duplicate is not None:
            manifest.append(
                next(
                    line for line in manifest if line.rstrip().endswith(duplicate)
                ).replace("  ./", "  ")
            )
        (self.directory / "SHA256SUMS").write_text("".join(manifest))

    def pair(self, os_name="darwin", host="arm64", guest="arm64", **runtime_options):
        self.package("controller", os_name, host)
        runtime = self.package("runtime", "linux", guest, **runtime_options)
        self.checksums()
        return runtime

    def verify(self, os_name="darwin", host="arm64", guest="arm64"):
        return verify_pair(self.directory, VERSION, COMMIT, os_name, host, guest)

    def test_release_pairs(self):
        for os_name, host, guest in (
            ("windows", "amd64", "amd64"),
            ("darwin", "arm64", "arm64"),
            ("linux", "amd64", "arm64"),
            ("windows", "arm64", "amd64"),
        ):
            with self.subTest(os_name=os_name, host=host, guest=guest):
                self.pair(os_name, host, guest)
                report = self.verify(os_name, host, guest)
                self.assertEqual(report["runtime"]["goarch"], guest)
                self.assertEqual(report["controller"]["goarch"], host)
                self.assertEqual(len(report["runtime"]["binaries"]), 6)

    def test_metadata_mismatch(self):
        for changed in (
            dict(commit="b" * 40),
            dict(version="v0.3.0-alpha.6"),
            dict(goarch="amd64"),
        ):
            with self.subTest(changed=changed):
                self.pair(metadata=changed)
                with self.assertRaisesRegex(VerificationError, "metadata mismatch"):
                    self.verify()

    def test_strict_tar_members(self):
        for mistake in (
            dict(omit="egresslab-probe"),
            dict(omit="RELEASE-INFO.txt"),
            dict(extra="unwanted"),
            dict(extra="../LICENSE"),
            dict(extra="/etc/passwd"),
            dict(duplicate="egresslab-helper"),
            dict(owner=42),
            dict(mode=0o644),
            dict(link=tarfile.SYMTYPE),
            dict(link=tarfile.LNKTYPE),
            dict(binary_arch="amd64"),
        ):
            with self.subTest(mistake=mistake):
                self.pair(**mistake)
                with self.assertRaises(VerificationError):
                    self.verify()

    def test_strict_zip_members(self):
        self.pair("windows")
        for mistake in (
            dict(link=True),
            dict(duplicate="RELEASE-INFO.txt"),
            dict(extra="../LICENSE"),
            dict(extra="Docs/"),
            dict(omit="egresslab-controller.exe"),
        ):
            with self.subTest(mistake=mistake):
                self.package("controller", "windows", "arm64", **mistake)
                self.checksums()
                with self.assertRaises(VerificationError):
                    self.verify("windows")

    def test_checksum_rejects_modified_and_duplicate_entries(self):
        archive = self.pair()
        archive.write_bytes(archive.read_bytes() + b"tampered")
        with self.assertRaisesRegex(VerificationError, "SHA-256 mismatch"):
            self.verify()
        self.checksums(duplicate=archive.name)
        with self.assertRaisesRegex(VerificationError, "Duplicate checksum entry"):
            self.verify()

    def test_size_limits_and_corrupt_payload(self):
        path = self.pair()
        with mock.patch.dict(verify_pair.__globals__, {"MAX_ARCHIVE": 64}):
            with self.assertRaisesRegex(VerificationError, "size limit"):
                self.verify()
        with mock.patch.dict(verify_pair.__globals__, {"MAX_UNPACKED": 1024}):
            with self.assertRaisesRegex(VerificationError, "unpacked size limit"):
                self.verify()
        path.write_bytes(path.read_bytes()[:-6])
        self.checksums()
        with self.assertRaises(EOFError):
            self.verify()

    def test_deflated_zip_members(self):
        self.pair("windows")
        self.package("controller", "windows", "arm64", compression=zipfile.ZIP_DEFLATED)
        self.checksums()
        self.assertEqual(len(self.verify("windows")["controller"]["binaries"]), 2)

    def test_zip_refuses_other_compression(self):
        self.pair("windows")
        for compression in (zipfile.ZIP_BZIP2, zipfile.ZIP_LZMA):
            with self.subTest(compression=compression):
                self.package("controller", "windows", "arm64", compression=compression)
                self.checksums()
                with self.assertRaisesRegex(VerificationError, "Unsafe zip member"):
                    self.verify("windows")

    def test_zip_deflate_bomb_refused_within_bound(self):
        bomb = 32 * 1024 * 1024
        self.pair("windows")
        self.package(
            "controller",
            "windows",
            "arm64",
            compression=zipfile.ZIP_DEFLATED,
            bomb=bomb,
        )
        self.checksums()
        unpack, peaks = VERIFY["unpack_zip"], []

        def measured(*args):
            tracemalloc.reset_peak()
            try:
                return unpack(*args)
            finally:
                peaks.append(tracemalloc.get_traced_memory()[1])

        tracemalloc.start()
        try:
            with mock.patch.dict(verify_pair.__globals__, {"unpack_zip": measured}):
                with self.assertRaisesRegex(VerificationError, "declared size"):
                    self.verify("windows")
        finally:
            tracemalloc.stop()
        self.assertLess(max(peaks), bomb // 8)

    def test_zip_member_with_altered_stream_refused(self):
        self.pair("windows")
        path = self.package(
            "controller", "windows", "arm64", compression=zipfile.ZIP_DEFLATED
        )
        data = bytearray(path.read_bytes())
        declare_zeros(data, b"LICENSE", len(b"documentation"))
        path.write_bytes(data)
        self.checksums()
        with self.assertRaisesRegex(VerificationError, "CRC"):
            self.verify("windows")

    def test_zip_header_offset_must_lie_before_central_directory(self):
        data = single_zip(("README.md", b"documentation"))
        fake = b"FAKE-CONTENT"
        record = data[: 30 + len(b"README.md")] + fake
        struct.pack_into("<III", record, 14, zlib.crc32(fake), len(fake), len(fake))
        struct.pack_into(
            "<III",
            data,
            header(data, CENTRAL, b"README.md") + 16,
            zlib.crc32(fake),
            len(fake),
            len(fake),
        )
        end = data.rindex(b"PK\x05\x06")
        tail = record + b"PADDING!"
        struct.pack_into("<H", data, end + 20, len(tail))
        struct.pack_into(
            "<I",
            data,
            end + 16,
            struct.unpack_from("<I", data, end + 16)[0] + len(tail),
        )
        data += tail
        with zipfile.ZipFile(io.BytesIO(bytes(data))) as archive:
            self.assertLess(archive.infolist()[0].header_offset, 0)
        with self.assertRaisesRegex(VerificationError, "Invalid zip member header"):
            VERIFY["unpack_zip"](bytes(data), {"README.md"})

    def test_zip_member_ranges_must_not_overlap(self):
        inner = single_zip(("LICENSE", b"documentation"))
        record = bytes(inner[: 30 + len(b"LICENSE") + len(b"documentation")])
        data = single_zip(("README.md", record), ("LICENSE", b"documentation"))
        struct.pack_into(
            "<I", data, header(data, CENTRAL, b"LICENSE") + 42, 30 + len(b"README.md")
        )
        with self.assertRaisesRegex(VerificationError, "Overlapping zip members"):
            VERIFY["unpack_zip"](bytes(data), {"README.md", "LICENSE"})

    def test_zip_local_header_must_match_central_directory(self):
        for field, value in ((6, 0x800), (14, 1), (18, 1), (22, 1)):
            with self.subTest(field=field):
                data = single_zip(
                    ("README.md", b"documentation"), ("LICENSE", b"documentation")
                )
                offset = header(data, LOCAL, b"LICENSE") + field
                size = 2 if field == 6 else 4
                original = int.from_bytes(data[offset : offset + size], "little")
                data[offset : offset + size] = (original ^ value).to_bytes(
                    size, "little"
                )
                with self.assertRaisesRegex(
                    VerificationError, "Invalid zip member header"
                ):
                    VERIFY["unpack_zip"](bytes(data), {"README.md", "LICENSE"})

    def test_zip_refuses_flags_the_standard_reader_refuses(self):
        for flag in (0x01, 0x20, 0x40):
            with self.subTest(flag=flag):
                data = single_zip(("README.md", b"documentation"))
                for kind, field in ((LOCAL, 6), (CENTRAL, 8)):
                    offset = header(data, kind, b"README.md") + field
                    struct.pack_into(
                        "<H",
                        data,
                        offset,
                        struct.unpack_from("<H", data, offset)[0] | flag,
                    )
                with self.assertRaisesRegex(VerificationError, "Unsafe zip member"):
                    VERIFY["unpack_zip"](bytes(data), {"README.md"})

    def test_read_and_unpack_errors_become_verification_failures(self):
        self.pair("windows")
        read_file = VERIFY["read_file"]
        for error in (MemoryError(), zlib.error("corrupt")):

            def read_archive(path, limit, error=error):
                if path.name == "SHA256SUMS":
                    return read_file(path, limit)
                raise error

            for step, fault in (
                ("read_file", read_archive),
                ("unpack_zip", mock.Mock(side_effect=error)),
                ("unpack_tar", mock.Mock(side_effect=error)),
            ):
                with self.subTest(error=error, step=step), mock.patch.dict(
                    verify_pair.__globals__, {step: fault}
                ):
                    with self.assertRaisesRegex(
                        VerificationError, "cannot be read or unpacked"
                    ):
                        self.verify("windows")


if __name__ == "__main__":
    unittest.main()
