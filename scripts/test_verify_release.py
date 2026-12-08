import hashlib
import io
from pathlib import Path
import runpy
import struct
import tarfile
import tempfile
import unittest
from unittest import mock
import warnings
import zipfile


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
        struct.pack_into("<IIII", fixed, 0, 0xFEEDFACF, 0x100000C if arm else 0x1000007, 0, 2)
    else:
        fixed[:2] = b"MZ"
        struct.pack_into("<I4sHHIIIHHH", fixed, 60, 64, b"PE\0\0",
                         0xAA64 if arm else 0x8664, 0, 0, 0, 0, 2, 2, 0x20B)
    return bytes(fixed)


class PackageFixture(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)

    def package(self, role, os_name, arch, *, omit=None, extra=None, duplicate=None, owner=None,
                mode=None, link=None, metadata=None, binary_arch=None):
        windows = os_name == "windows"
        names = VERIFY["RUNTIME_BINARIES"] if role == "runtime" else VERIFY["CONTROLLER_BINARIES"]
        binaries = {name + (".exe" if windows else "") for name in names}
        manifest = dict(version=VERSION, commit=COMMIT, role=role, goos=os_name, goarch=arch)
        manifest.update(metadata or {})
        members = [(name, b"documentation") for name in sorted(VERIFY["COMMON_FILES"] - {"RELEASE-INFO.txt"})]
        members.append(("RELEASE-INFO.txt", "".join(f"{k}={v}\n" for k, v in manifest.items()).encode()))
        members.extend((name, executable(os_name, binary_arch or arch)) for name in sorted(binaries))
        if windows:
            members.append(("docs/", b""))
        members = [(name, contents) for name, contents in members if name != omit]
        if extra:
            members.append((extra, b"unwanted"))
        if duplicate:
            members.append(next(item for item in members if item[0] == duplicate))
        path = self.directory / (f"egresslab-{role}-{os_name}-{arch}" + (".zip" if windows else ".tar.gz"))
        if windows:
            with zipfile.ZipFile(path, "w") as archive, warnings.catch_warnings():
                warnings.simplefilter("ignore", UserWarning)
                for name, contents in members:
                    if link and name == "README.md":
                        member = zipfile.ZipInfo(name)
                        member.create_system = 3
                        member.external_attr = 0o120777 << 16
                        archive.writestr(member, b"somewhere")
                    else:
                        archive.writestr(name, contents)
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
        manifest = [f"{hashlib.sha256(p.read_bytes()).hexdigest()}  ./{p.name}\n"
                    for p in sorted(self.directory.iterdir()) if p.name != "SHA256SUMS"]
        if duplicate is not None:
            manifest.append(next(line for line in manifest if line.rstrip().endswith(duplicate)).replace("  ./", "  "))
        (self.directory / "SHA256SUMS").write_text("".join(manifest))

    def pair(self, os_name="darwin", host="arm64", guest="arm64", **runtime_options):
        self.package("controller", os_name, host)
        runtime = self.package("runtime", "linux", guest, **runtime_options)
        self.checksums()
        return runtime

    def verify(self, os_name="darwin", host="arm64", guest="arm64"):
        return verify_pair(self.directory, VERSION, COMMIT, os_name, host, guest)

    def test_release_pairs(self):
        for os_name, host, guest in (("windows", "amd64", "amd64"), ("darwin", "arm64", "arm64"),
                                     ("linux", "amd64", "arm64"), ("windows", "arm64", "amd64")):
            with self.subTest(os_name=os_name, host=host, guest=guest):
                self.pair(os_name, host, guest)
                report = self.verify(os_name, host, guest)
                self.assertEqual(report["runtime"]["goarch"], guest)
                self.assertEqual(report["controller"]["goarch"], host)
                self.assertEqual(len(report["runtime"]["binaries"]), 6)

    def test_metadata_mismatch(self):
        for changed in (dict(commit="b"*40), dict(version="v0.3.0-alpha.6"), dict(goarch="amd64")):
            with self.subTest(changed=changed):
                self.pair(metadata=changed)
                with self.assertRaisesRegex(VerificationError, "metadata mismatch"):
                    self.verify()

    def test_strict_tar_members(self):
        for mistake in (dict(omit="egresslab-probe"), dict(omit="RELEASE-INFO.txt"),
                        dict(extra="unwanted"), dict(extra="../LICENSE"), dict(extra="/etc/passwd"),
                        dict(duplicate="egresslab-helper"), dict(owner=42), dict(mode=0o644),
                        dict(link=tarfile.SYMTYPE), dict(link=tarfile.LNKTYPE),
                        dict(binary_arch="amd64")):
            with self.subTest(mistake=mistake):
                self.pair(**mistake)
                with self.assertRaises(VerificationError):
                    self.verify()

    def test_strict_zip_members(self):
        self.pair("windows")
        for mistake in (dict(link=True), dict(duplicate="RELEASE-INFO.txt"), dict(extra="../LICENSE"),
                        dict(extra="Docs/"), dict(omit="egresslab-controller.exe")):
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


if __name__ == "__main__":
    unittest.main()
