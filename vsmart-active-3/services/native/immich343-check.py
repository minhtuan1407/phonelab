"""Private checks for the Vsmart at boot. Run in the existing admin chroot."""
import os
from pathlib import Path
import re
import stat
import struct
import sys


def identity(data, serial):
    if (len(data) != 512 or data[3:11] != b"NTFS    " or data[-2:] != b"\x55\xaa"
            or struct.unpack_from("<HB", data, 11) != (512, 8)
            or len(serial) != 16 or struct.unpack_from("<Q", data, 72)[0] != int(serial, 16)):
        raise ValueError("unexpected NTFS identity")


def size_at(root, parts):
    path = root
    try:
        for name in parts[:-1]:
            path = path / name
            if not stat.S_ISDIR(path.lstat().st_mode):
                raise ValueError("unexpected parent")
        entry = (path / parts[-1]).lstat()
    except FileNotFoundError:
        return None
    if not stat.S_ISREG(entry.st_mode) or not entry.st_size:
        raise ValueError("invalid original")
    return entry.st_size


def inventory(lines, branches):
    """SQL supplies the full mounted path as hex. Never read or log an original."""
    seen = set()
    prefix = "/usr/src/app/upload/"
    complete = False
    for line in lines:
        if complete:
            raise ValueError("trailing data")
        if line == "END\n":
            complete = True
            continue
        size, encoded = line.rstrip("\n").split("|")
        path = bytes.fromhex(encoded).decode("utf-8")
        if not path.startswith(prefix) or path in seen:
            raise ValueError("unexpected catalog entry")
        parts = path[len(prefix):].split("/")
        if (parts[0] not in ("library", "upload") or len(parts) < 2
                or any(p in ("", ".", "..") or "\x00" in p for p in parts)):
            raise ValueError("unexpected original path")
        present = [n for root in branches if (n := size_at(root, parts)) is not None]
        # A just-finished upload may still be waiting for EXIF extraction.
        if len(present) != 1 or int(size) not in (-1, present[0]):
            raise ValueError("ambiguous, missing or incomplete original")
        seen.add(path)
    if not complete or not seen:
        raise ValueError("incomplete inventory")
    return len(seen)


def queue_parts(root):
    """Read the local Valkey multipart manifest. Never infer parts by globbing."""
    manifest = root / "appendonly.aof.manifest"
    if not stat.S_ISDIR(root.lstat().st_mode) or not stat.S_ISREG(manifest.lstat().st_mode):
        raise ValueError("unsafe queue directory or manifest")
    active = []
    seen = set()
    last = 0
    with manifest.open("rb") as stream:
        for row in stream:
            match = re.fullmatch(
                rb"file (appendonly\.aof\.([1-9][0-9]{0,17})\.(base\.rdb|incr\.aof)) seq \2 type ([bhi])\n",
                row,
            )
            if not match or match[1] in seen:
                raise ValueError("invalid queue entry")
            seen.add(match[1])
            name, seq, part, kind = match.groups()
            if not active:
                if kind != b"b" or part != b"base.rdb":
                    raise ValueError("expected a base snapshot first")
            elif kind == b"h" and not last:
                # Rewrites can leave retired file names. Valkey never loads those.
                continue
            elif kind == b"i" and part == b"incr.aof" and int(seq) > last:
                last = int(seq)
            else:
                raise ValueError("invalid queue order")
            path = root / name.decode("ascii")
            info = path.lstat()
            if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
                raise ValueError("unsafe queue file")
            with path.open("rb") as source:
                if kind == b"b":
                    if not re.fullmatch(rb"(?:VALKEY|REDIS0)[0-9]{3}", source.read(9)):
                        raise ValueError("invalid snapshot header")
                elif info.st_size and source.read(1) not in (b"*", b"#"):
                    raise ValueError("invalid incremental log header")
            active.append(path.name)
    if not last:
        raise ValueError("incomplete queue manifest")
    # A torn manifest can end on a whole line. Never guess which orphan to load.
    for path in root.iterdir():
        if (path.name.startswith("appendonly.aof.") and path.name.endswith((".rdb", ".aof"))
                and os.fsencode(path.name) not in seen):
            raise ValueError("unlisted queue part")
    return active


def main(args):
    if len(args) == 3 and args[0] == "volume":
        with open(args[1], "rb", buffering=0) as fd:
            identity(fd.read(512), args[2])
    elif len(args) == 2 and args[0] == "queue":
        print(*queue_parts(Path(args[1])), sep="\n")
    elif len(args) == 2 and args[0] == "catalog":
        roots = [Path(args[1]) / d / "Immich" for d in ("Blue", "Black")]
        if len({r.lstat().st_dev for r in roots}) != 2:
            raise ValueError("members not distinct")
        for root in roots:
            if not stat.S_ISDIR(root.lstat().st_mode) or not os.statvfs(root).f_flag & os.ST_RDONLY:
                raise ValueError("need two read-only directories")
        print("Originals present", inventory(sys.stdin, roots))
    elif len(args) == 2 and args[0] == "capacity":
        info = os.statvfs(args[1])
        size = info.f_frsize * info.f_blocks / 2**30
        if not 931 < size < 932 or info.f_flag & os.ST_RDONLY:
            raise ValueError("wrong capacity or mode")
        print("Combined GiB", round(size, 3))
    else:
        raise ValueError("unexpected arguments")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (OSError, ValueError, struct.error) as error:
        # File names and database rows must stay out of operator logs.
        sys.exit("Boot storage check failed: " + type(error).__name__)
