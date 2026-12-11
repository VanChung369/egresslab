#!/usr/bin/env python3
"""Check a downloaded transport archive and its executable against the pinned release manifest, without extracting it."""

import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import stat
import sys
import tarfile

MAX_MANIFEST = 64 * 1024
MAX_ARTIFACT = 64 * 1024 * 1024
MAX_EXECUTABLE = 128 * 1024 * 1024
MAX_MEMBERS = 16
REPOSITORY = re.compile(r"[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9][A-Za-z0-9._-]*")
# Upstream releases are X.Y.Z; the fork's are X.Y.Z-egresslab.N.
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+(-egresslab\.[1-9][0-9]*)?")
COMMIT = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"[0-9a-f]{64}")
NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9-]*")
MEMBER = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]*")
PLATFORMS = ("linux_amd64", "linux_arm64")
MANIFEST_FIELDS = {"repository", "version", "commit", "license", "artifacts"}
ARTIFACT_FIELDS = {"filename", "sha256", "executable_sha256"}


class VerificationError(ValueError):
    pass


def open_regular(path, limit):
    flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NONBLOCK", 0)
    flags |= getattr(os, "O_NOFOLLOW", 0)
    if path.is_symlink():
        raise VerificationError(f"Expected a regular file: {path.name}")
    try:
        stream = os.fdopen(os.open(path, flags), "rb")
    except OSError as exc:
        raise VerificationError(f"Cannot open {path.name}: {exc.strerror}") from None
    info = os.fstat(stream.fileno())
    if not stat.S_ISREG(info.st_mode) or info.st_size > limit:
        stream.close()
        raise VerificationError(f"Expected a regular file within the size limit: {path.name}")
    return stream


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise VerificationError(f"Duplicate manifest key: {key}")
        result[key] = value
    return result


def load_manifest(path):
    with open_regular(path, MAX_MANIFEST) as stream:
        data = stream.read(MAX_MANIFEST + 1)
    if len(data) > MAX_MANIFEST:
        raise VerificationError("Manifest exceeds size limit")
    try:
        manifest = json.loads(data.decode("utf-8"), object_pairs_hook=unique_object)
    except (UnicodeDecodeError, json.JSONDecodeError):
        raise VerificationError("Malformed manifest") from None
    check_manifest(manifest)
    return manifest


def text(value, pattern=None):
    return isinstance(value, str) and value != "" and (pattern is None or pattern.fullmatch(value))


def check_manifest(manifest):
    if not isinstance(manifest, dict) or set(manifest) != MANIFEST_FIELDS:
        raise VerificationError("Manifest fields differ from the pinned format")
    if not (
        text(manifest["repository"], REPOSITORY)
        and text(manifest["version"], VERSION)
        and text(manifest["commit"], COMMIT)
        and text(manifest["license"])
    ):
        raise VerificationError("Malformed manifest identity")
    artifacts = manifest["artifacts"]
    if not isinstance(artifacts, dict) or not artifacts:
        raise VerificationError("Manifest lists no artifact")
    names = set()
    for platform, artifact in artifacts.items():
        if platform not in PLATFORMS:
            raise VerificationError(f"Unsupported platform: {platform}")
        if not isinstance(artifact, dict) or set(artifact) != ARTIFACT_FIELDS:
            raise VerificationError(f"Malformed artifact entry: {platform}")
        filename = artifact["filename"]
        suffix = f"_{manifest['version']}_{platform}.tar.gz"
        if not text(filename) or not filename.endswith(suffix) or not NAME.fullmatch(filename[: -len(suffix)]):
            raise VerificationError(f"Malformed artifact filename: {platform}")
        if not text(artifact["sha256"], DIGEST) or not text(artifact["executable_sha256"], DIGEST):
            raise VerificationError(f"Malformed artifact digest: {platform}")
        if filename in names:
            raise VerificationError(f"Duplicate artifact filename: {filename}")
        names.add(filename)


def read_capped(stream, limit):
    data = stream.read(limit + 1)
    if len(data) > limit:
        raise VerificationError("Artifact exceeds size limit")
    return data


def executable_digest(data, name):
    found, seen = None, set()
    try:
        with tarfile.open(fileobj=io.BytesIO(data), mode="r|gz") as archive:
            for member in archive:
                if (len(seen) >= MAX_MEMBERS or member.type not in (tarfile.REGTYPE, tarfile.AREGTYPE) or member.name in seen
                        or not MEMBER.fullmatch(member.name) or member.size > MAX_EXECUTABLE):
                    raise VerificationError(f"Unexpected archive member: {member.name!r}")
                seen.add(member.name)
                if member.name == name:
                    found = hashlib.sha256(archive.extractfile(member).read()).hexdigest()
    except (tarfile.TarError, EOFError, OSError, RecursionError):
        raise VerificationError("Malformed archive") from None
    if found is None:
        raise VerificationError(f"Archive has no executable: {name}")
    return found


def verify(manifest_path, artifact_path, platform):
    manifest = load_manifest(Path(manifest_path))
    expected = manifest["artifacts"].get(platform)
    if expected is None:
        raise VerificationError(f"Manifest has no artifact for {platform}")
    artifact = Path(artifact_path)
    if artifact.name != expected["filename"]:
        raise VerificationError(f"Unexpected artifact filename: {artifact.name}")
    with open_regular(artifact, MAX_ARTIFACT) as stream:
        data = read_capped(stream, MAX_ARTIFACT)
    actual = hashlib.sha256(data).hexdigest()
    if actual != expected["sha256"]:
        raise VerificationError(f"Artifact checksum mismatch: {artifact.name}")
    executable = artifact.name[: -len(f"_{manifest['version']}_{platform}.tar.gz")]
    if executable_digest(data, executable) != expected["executable_sha256"]:
        raise VerificationError(f"Executable checksum mismatch: {executable}")
    return {
        "repository": manifest["repository"],
        "version": manifest["version"],
        "commit": manifest["commit"],
        "platform": platform,
        "filename": artifact.name,
        "sha256": actual,
        "executable_sha256": expected["executable_sha256"],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("manifest")
    parser.add_argument("artifact")
    parser.add_argument("platform", choices=PLATFORMS)
    args = parser.parse_args()
    try:
        report = verify(args.manifest, args.artifact, args.platform)
    except VerificationError as exc:
        print(f"REFUSED: {exc}", file=sys.stderr)
        return 1
    print(json.dumps(report, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
