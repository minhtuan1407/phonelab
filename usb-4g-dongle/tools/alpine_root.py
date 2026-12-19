"""Validate an official Alpine archive before creating a new, private root.

Configured roots and downloaded archives belong in ignored cache/, never Git.
Absolute Linux file symlinks are preserved, but archive writes never follow them.
"""
from dataclasses import dataclass, asdict
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import shutil
import struct
import tarfile
import tempfile


@dataclass(frozen=True)
class RootArtifact:
    version: str
    architecture: str
    size: int
    sha256: str


def _members(archive):
    members = {}
    total = 0
    for member in archive:
        parts = PurePosixPath(member.name).parts
        if member.name.startswith('/') or '..' in parts:
            raise ValueError('archive path escapes root')
        name = '/'.join(p for p in parts if p != '.')
        if not name:
            if not member.isdir():
                raise ValueError('invalid archive root')
            continue
        if name in members or not (member.isdir() or member.isfile() or member.issym() or member.islnk()):
            raise ValueError('duplicate or special archive member')
        total += member.size
        if len(members) >= 50000 or total > 512 * 1024 * 1024:
            raise ValueError('root archive exceeds limits')
        members[name] = member
    for name, member in members.items():
        for parent in PurePosixPath(name).parents:
            if str(parent) in members and not members[str(parent)].isdir():
                raise ValueError('archive parent is not a directory')
        if member.islnk():
            link = PurePosixPath(member.linkname)
            if link.is_absolute() or '..' in link.parts or str(link) not in members or not members[str(link)].isfile():
                raise ValueError('unsafe archive hardlink')
    return members


def inspect_rootfs(path: Path, artifact: RootArtifact) -> dict:
    if artifact.architecture != 'aarch64' or path.stat().st_size != artifact.size:
        raise ValueError('archive architecture or length mismatch')
    with path.open('rb') as source:
        digest = hashlib.file_digest(source, 'sha256').hexdigest()
    if digest != artifact.sha256:
        raise ValueError('archive SHA-256 mismatch')
    with tarfile.open(path, 'r:gz') as archive:
        members = _members(archive)
        for name in ('etc/alpine-release', 'bin/busybox'):
            if name not in members or not members[name].isfile():
                raise ValueError('required regular file absent')
        release = archive.extractfile(members['etc/alpine-release']).read(128)
        elf = archive.extractfile(members['bin/busybox']).read(64)
        if release != (artifact.version + '\n').encode():
            raise ValueError('Alpine release mismatch')
        if len(elf) != 64 or elf[:6] != b'\x7fELF\x02\x01' or struct.unpack_from('<H', elf, 18)[0] != 183:
            raise ValueError('busybox is not aarch64 ELF64')
    return {**asdict(artifact), 'members': len(members)}


def extract_rootfs(path: Path, target: Path, artifact: RootArtifact) -> dict:
    proof = inspect_rootfs(path, artifact)
    if target.exists() or target.is_symlink() or not target.parent.is_dir():
        raise ValueError('staging target must be new with an existing parent')
    temporary = Path(tempfile.mkdtemp(prefix='.alpine-root-', dir=target.parent))
    try:
        with tarfile.open(path, 'r:gz') as archive:
            members = _members(archive)
            for name, member in members.items():
                destination = temporary / name
                destination.parent.mkdir(parents=True, exist_ok=True)
                if member.isdir():
                    destination.mkdir(exist_ok=True)
                elif member.isfile():
                    with destination.open('xb') as output, archive.extractfile(member) as source:
                        shutil.copyfileobj(source, output)
            for name, member in members.items():
                destination = temporary / name
                if member.islnk():
                    os.link(temporary / str(PurePosixPath(member.linkname)), destination)
                elif member.issym():
                    destination.symlink_to(member.linkname)
            # Apply directory modes last so restrictive permissions cannot alter extraction.
            for name, member in reversed(list(members.items())):
                destination = temporary / name
                if not member.issym():
                    os.chmod(destination, member.mode & 0o7777)
                if os.geteuid() == 0:
                    os.chown(destination, member.uid, member.gid, follow_symlinks=False)
        os.chmod(temporary, 0o755)
        temporary.rename(target)
    except BaseException:
        shutil.rmtree(temporary)
        raise
    return proof


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('archive', type=Path)
    parser.add_argument('--version', required=True)
    parser.add_argument('--size', type=int, required=True)
    parser.add_argument('--sha256', required=True)
    parser.add_argument('--target', type=Path)
    args = parser.parse_args()
    artifact = RootArtifact(args.version, 'aarch64', args.size, args.sha256)
    proof = extract_rootfs(args.archive, args.target, artifact) if args.target else inspect_rootfs(args.archive, artifact)
    print(json.dumps(proof, sort_keys=True))


if __name__ == '__main__':
    main()
