import hashlib
import io
import json
import os
from pathlib import Path
import runpy
import tarfile
import tempfile
import unittest
from unittest import mock

SCRIPT = runpy.run_path(str(Path(__file__).with_name("verify-transport-artifact.py")))
verify = SCRIPT["verify"]
load_manifest = SCRIPT["load_manifest"]
read_capped = SCRIPT["read_capped"]
VerificationError = SCRIPT["VerificationError"]
PLATFORMS = SCRIPT["PLATFORMS"]
PINNED = Path(__file__).resolve().parents[1] / "third_party" / "wstunnel" / "release.json"
VERSION = "1.2.3"
PLATFORM = "linux_arm64"
EXECUTABLE = b"\x7fELF relay executable"


def archive(*members):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as tar:
        for name, data, kind in members:
            info = tarfile.TarInfo(name)
            info.type, info.size = kind, len(data)
            tar.addfile(info, io.BytesIO(data) if data else None)
    return buffer.getvalue()


def regular(name, data=b"text"):
    return (name, data, tarfile.REGTYPE)


PAYLOAD = archive(regular("LICENSE"), regular("README.md"), regular("relay", EXECUTABLE))


def artifact_name(platform, version=VERSION):
    return f"relay_{version}_{platform}.tar.gz"


def manifest_for(payload, version=VERSION, executable=EXECUTABLE):
    digests = {p: hashlib.sha256(payload + p.encode()).hexdigest() for p in PLATFORMS}
    digests[PLATFORM] = hashlib.sha256(payload).hexdigest()
    inner = hashlib.sha256(executable).hexdigest()
    return {
        "repository": "owner/relay",
        "version": version,
        "commit": "b" * 40,
        "license": "BSD-3-Clause",
        "artifacts": {
            p: {"filename": artifact_name(p, version), "sha256": digests[p], "executable_sha256": inner}
            for p in PLATFORMS
        },
    }


class VerifyTransportArtifactTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.manifest = self.write_manifest(manifest_for(PAYLOAD))
        self.artifact = self.directory / artifact_name(PLATFORM)
        self.artifact.write_bytes(PAYLOAD)

    def write_manifest(self, manifest, raw=None):
        path = self.directory / "release.json"
        path.write_text(raw if raw is not None else json.dumps(manifest), encoding="utf-8")
        return path

    def refuses(self, artifact=None, platform=PLATFORM):
        with self.assertRaises(VerificationError):
            verify(self.manifest, artifact or self.artifact, platform)

    def test_accepts_the_pinned_artifact(self):
        report = verify(self.manifest, self.artifact, PLATFORM)
        self.assertEqual(report["sha256"], hashlib.sha256(PAYLOAD).hexdigest())
        self.assertEqual(report["filename"], artifact_name(PLATFORM))
        self.assertEqual(report["platform"], PLATFORM)
        self.assertEqual(report["executable_sha256"], hashlib.sha256(EXECUTABLE).hexdigest())

    def test_accepts_a_fork_version(self):
        version = "1.2.3-egresslab.1"
        self.manifest = self.write_manifest(manifest_for(PAYLOAD, version))
        artifact = self.directory / artifact_name(PLATFORM, version)
        artifact.write_bytes(PAYLOAD)
        self.assertEqual(verify(self.manifest, artifact, PLATFORM)["version"], version)

    def test_refuses_changed_bytes(self):
        self.artifact.write_bytes(PAYLOAD + b"\0")
        self.refuses()

    def test_refuses_another_platform_entry(self):
        other = self.directory / artifact_name("linux_amd64")
        other.write_bytes(PAYLOAD)
        self.refuses(other, "linux_amd64")
        self.refuses(self.artifact, "linux_amd64")

    def test_refuses_a_renamed_artifact(self):
        renamed = self.directory / ("renamed-" + artifact_name(PLATFORM))
        renamed.write_bytes(PAYLOAD)
        self.refuses(renamed)

    def test_refuses_unknown_platform(self):
        self.refuses(platform="linux_riscv64")

    def test_refuses_missing_and_non_regular_files(self):
        self.artifact.unlink()
        self.refuses()
        self.artifact.mkdir()
        try:
            self.refuses()
        finally:
            self.artifact.rmdir()

    @unittest.skipUnless(hasattr(os, "symlink"), "no symlinks")
    def test_refuses_a_symlink(self):
        target = self.directory / "target"
        target.write_bytes(PAYLOAD)
        self.artifact.unlink()
        try:
            self.artifact.symlink_to(target)
        except OSError:
            self.skipTest("symlinks need privileges here")
        self.refuses()

    def test_refuses_an_oversized_artifact(self):
        with mock.patch.dict(verify.__globals__, {"MAX_ARTIFACT": len(PAYLOAD) - 1}):
            self.refuses()

    def test_refuses_an_artifact_that_grows_while_read(self):
        with self.assertRaises(VerificationError):
            read_capped(io.BytesIO(PAYLOAD), len(PAYLOAD) - 1)

    def test_refuses_an_archive_whose_executable_differs(self):
        self.manifest = self.write_manifest(manifest_for(PAYLOAD, executable=EXECUTABLE + b"\0"))
        self.refuses()

    def test_refuses_an_unexpected_archive_layout(self):
        link = ("relay", b"", tarfile.SYMTYPE)
        cases = {
            "no executable": archive(regular("LICENSE")),
            "executable twice": archive(regular("relay", EXECUTABLE), regular("relay", EXECUTABLE)),
            "executable as a link": archive(link),
            "executable as a hard link": archive(regular("LICENSE"), ("relay", b"", tarfile.LNKTYPE)),
            "executable in a folder": archive(regular("bin/relay", EXECUTABLE)),
            "parent path": archive(regular("relay", EXECUTABLE), regular("../relay")),
            "dot prefix": archive(regular("./relay", EXECUTABLE)),
            "a folder": archive(regular("relay", EXECUTABLE), ("docs", b"", tarfile.DIRTYPE)),
            "a device": archive(regular("relay", EXECUTABLE), ("null", b"", tarfile.CHRTYPE)),
            "contiguous executable": archive(("relay", EXECUTABLE, tarfile.CONTTYPE)),
            "too many members": archive(regular("relay", EXECUTABLE), *(regular(f"f{i}") for i in range(16))),
            "not an archive": b"transport archive bytes",
            "truncated": PAYLOAD[: len(PAYLOAD) // 2],
        }
        for name, payload in cases.items():
            with self.subTest(name):
                self.manifest = self.write_manifest(manifest_for(payload))
                self.artifact.write_bytes(payload)
                self.refuses()

    def test_refuses_an_oversized_executable(self):
        with mock.patch.dict(verify.__globals__, {"MAX_EXECUTABLE": len(EXECUTABLE) - 1}):
            self.refuses()

    @unittest.skipUnless(hasattr(os, "mkfifo"), "no FIFOs")
    def test_refuses_a_fifo_even_when_its_empty_read_would_match(self):
        self.write_manifest(manifest_for(b""))
        self.artifact.unlink()
        os.mkfifo(self.artifact)
        self.refuses()

    def test_refuses_a_malformed_manifest(self):
        good = manifest_for(PAYLOAD)
        cases = {
            "not json": "{",
            "duplicate key": json.dumps(good)[:-1] + ', "license": "MIT"}',
            "a list": "[]",
        }
        for name, raw in cases.items():
            with self.subTest(name):
                self.write_manifest(None, raw)
                self.refuses()

        def changed(edit):
            manifest = json.loads(json.dumps(good))
            edit(manifest)
            return manifest

        edits = {
            "extra field": lambda m: m.update(url="https://example.invalid"),
            "missing commit": lambda m: m.pop("commit"),
            "short commit": lambda m: m.update(commit="d1bc22c"),
            "uppercase digest": lambda m: m["artifacts"][PLATFORM].update(
                sha256=m["artifacts"][PLATFORM]["sha256"].upper()
            ),
            "no executable digest": lambda m: m["artifacts"][PLATFORM].pop("executable_sha256"),
            "short executable digest": lambda m: m["artifacts"][PLATFORM].update(executable_sha256="c" * 63),
            "path in filename": lambda m: m["artifacts"][PLATFORM].update(
                filename="../" + artifact_name(PLATFORM)
            ),
            "filename without version": lambda m: m["artifacts"][PLATFORM].update(
                filename="relay_linux_arm64.tar.gz"
            ),
            "unknown platform": lambda m: m["artifacts"].update(
                windows_amd64={"filename": artifact_name("windows"), "sha256": "c" * 64}
            ),
            "artifact field": lambda m: m["artifacts"][PLATFORM].update(url="x"),
            "shared filename": lambda m: m["artifacts"]["linux_amd64"].update(
                filename=artifact_name(PLATFORM)
            ),
            "no artifact": lambda m: m.update(artifacts={}),
            "bad version": lambda m: m.update(version="latest"),
            "fork version without number": lambda m: m.update(manifest_for(PAYLOAD, "1.2.3-egresslab")),
            "fork version zero": lambda m: m.update(manifest_for(PAYLOAD, "1.2.3-egresslab.0")),
            "other prerelease": lambda m: m.update(manifest_for(PAYLOAD, "1.2.3-rc.1")),
            "prefixed version": lambda m: m.update(manifest_for(PAYLOAD, "v1.2.3")),
            "filename with another version": lambda m: m["artifacts"][PLATFORM].update(
                filename=artifact_name(PLATFORM, "1.2.3-egresslab.1")
            ),
            "filename for another platform": lambda m: m["artifacts"][PLATFORM].update(
                filename="other_1.2.3_linux_amd64.tar.gz"
            ),
            "filename with a dotted name": lambda m: m["artifacts"][PLATFORM].update(
                filename="re.lay_1.2.3_linux_arm64.tar.gz"
            ),
            "empty license": lambda m: m.update(license=""),
        }
        for name, edit in edits.items():
            with self.subTest(name):
                path = self.write_manifest(changed(edit))
                with self.assertRaises(VerificationError):
                    load_manifest(path)

    def test_refuses_an_oversized_manifest(self):
        with mock.patch.dict(verify.__globals__, {"MAX_MANIFEST": 16}):
            self.refuses()

    def test_pinned_manifest_is_well_formed(self):
        manifest = load_manifest(PINNED)
        self.assertEqual(set(manifest["artifacts"]), set(PLATFORMS))
        for platform, artifact in manifest["artifacts"].items():
            self.assertTrue(artifact["filename"].endswith(f"_{manifest['version']}_{platform}.tar.gz"))


if __name__ == "__main__":
    unittest.main()
