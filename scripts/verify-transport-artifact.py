#!/usr/bin/env python3
"""Check a downloaded transport archive against its pinned release manifest, without extracting it."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import sys

MAX_MANIFEST = 64 * 1024
MAX_ARTIFACT = 64 * 1024 * 1024
CHUNK = 1024 * 1024
REPOSITORY = re.compile(r"[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9][A-Za-z0-9._-]*")
# Upstream releases are X.Y.Z; the fork's are X.Y.Z-egresslab.N.
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+(-egresslab\.[1-9][0-9]*)?")
COMMIT = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"[0-9a-f]{64}")
NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9-]*")
PLATFORMS = ("linux_amd64", "linux_arm64")
MANIFEST_FIELDS = {"repository", "version", "commit", "license", "artifacts"}
ARTIFACT_FIELDS = {"filename", "sha256"}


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
        if not text(artifact["sha256"], DIGEST):
            raise VerificationError(f"Malformed artifact digest: {platform}")
        if filename in names:
            raise VerificationError(f"Duplicate artifact filename: {filename}")
        names.add(filename)


def sha256(stream, limit):
    digest = hashlib.sha256()
    total = 0
    while chunk := stream.read(CHUNK):
        total += len(chunk)
        if total > limit:
            raise VerificationError("Artifact exceeds size limit")
        digest.update(chunk)
    return digest.hexdigest()


def verify(manifest_path, artifact_path, platform):
    manifest = load_manifest(Path(manifest_path))
    expected = manifest["artifacts"].get(platform)
    if expected is None:
        raise VerificationError(f"Manifest has no artifact for {platform}")
    artifact = Path(artifact_path)
    if artifact.name != expected["filename"]:
        raise VerificationError(f"Unexpected artifact filename: {artifact.name}")
    with open_regular(artifact, MAX_ARTIFACT) as stream:
        actual = sha256(stream, MAX_ARTIFACT)
    if actual != expected["sha256"]:
        raise VerificationError(f"Artifact checksum mismatch: {artifact.name}")
    return {
        "repository": manifest["repository"],
        "version": manifest["version"],
        "commit": manifest["commit"],
        "platform": platform,
        "filename": artifact.name,
        "sha256": actual,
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
