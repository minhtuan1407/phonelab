"""Check the combined or HDD-only library against Immich's actual mount.

Runs in the admin chroot. The caller opens the merged directory as fd 3
before chroot so checks use the exact mount exposed to the server.
"""
import os
from pathlib import Path
import stat
import sys


PREFIX = "/usr/src/app/upload/"


def checked_dir(path):
    if not stat.S_ISDIR(path.lstat().st_mode):
        raise ValueError("Expected a real directory")


def mirror_dirs(lower, upper):
    """Create directories only, while the overlay is still unmounted.

    Android disallows copying a fuseblk directory label onto F2FS. Creating
    ordinary empty directories gives new writes the native data-file label.
    """
    checked_dir(lower)
    checked_dir(upper)
    with os.scandir(lower) as entries:
        for entry in entries:
            if entry.is_dir(follow_symlinks=False):
                child = upper / entry.name
                child.mkdir(mode=0o700, exist_ok=True)
                mirror_dirs(lower / entry.name, child)
            elif not entry.is_file(follow_symlinks=False):
                raise ValueError("Unexpected entry in library")


def regular_size(root, rel):
    # Check each directory, including ancestors of files not present in
    # one layer. Ignore ENOENT only. Any failed read must abort startup.
    try:
        at = rel.split("/")
        for i in range(1, len(at)):
            s = os.stat("/".join(at[:i]), dir_fd=root, follow_symlinks=False)
            if not stat.S_ISDIR(s.st_mode):
                raise ValueError("Unexpected parent")
        s = os.stat(rel, dir_fd=root, follow_symlinks=False)
    except FileNotFoundError:
        return None
    if not stat.S_ISREG(s.st_mode) or s.st_size == 0:
        raise ValueError("Invalid media file")
    return s.st_size


def check_space(first, second, combined):
    """Compare bytes. The two drives have different filesystem block sizes."""
    if any(fs.f_flag & os.ST_RDONLY for fs in (first, second, combined)):
        raise ValueError("A pool member is read-only")
    for field in ("f_blocks", "f_bavail"):
        expected = sum(fs.f_frsize * getattr(fs, field) for fs in (first, second))
        if expected <= 0 or combined.f_frsize * getattr(combined, field) != expected:
            raise ValueError("Combined space mismatch")


def check_pool(view):
    first = Path("/mnt/first")
    second = Path("/mnt/extra/VsmartPool/immich")
    merged = Path("/mnt/merged")
    for path in (first, second, merged):
        checked_dir(path)
    if len({p.stat().st_dev for p in (first, second, merged)}) != 3:
        raise ValueError("Expected distinct devices")
    if not os.path.samestat(os.fstat(view), merged.stat()):
        raise ValueError("Unexpected upload bind")
    branches = os.getxattr(merged / ".mergerfs", "user.mergerfs.branches")
    if branches != f"{first}=RW:{second}=RW".encode():
        raise ValueError("Unexpected storage branches")
    check_space(os.statvfs(first), os.statvfs(second), os.fstatvfs(view))
    return first, second


def verify(lines, lower, upper, view, *, pool=False):
    """Check a complete read-only SQL result without logging private paths."""
    count = derived = 0
    done = False
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    usb = os.open(lower, flags)
    try:
        phone = os.open(upper, flags) if upper is not None else None
        try:
            if phone is None and not os.path.samestat(os.fstat(usb), os.fstat(view)):
                raise ValueError("Upload bind does not point to the HDD library")
            for line in lines:
                if done:
                    raise ValueError("Unexpected trailing data")
                if line == "END\n":
                    done = True
                    continue
                kind, size, encoded = line.strip().split("|")
                path = bytes.fromhex(encoded).decode()
                if not path.startswith(PREFIX):
                    raise ValueError("Unexpected library path")
                rel = path[len(PREFIX):]
                if any(p in ("", ".", "..") for p in rel.split("/")):
                    raise ValueError("Invalid relative path")
                old = regular_size(usb, rel)
                new = regular_size(phone, rel) if phone is not None else None
                if pool and old and new:
                    raise ValueError("Duplicate path on pool members")
                actual = regular_size(view, rel) if phone is not None else old
                if not actual or actual != (new or old):
                    raise ValueError("File missing from combined view")
                if kind == "original":
                    if old and new:
                        raise ValueError("Original covered by internal file")
                    # Metadata can still be queued after an interrupted upload.
                    if int(size) != -1 and int(size) != actual:
                        raise ValueError("Original length mismatch")
                    count += 1
                elif kind == "derived":
                    derived += 1
                else:
                    raise ValueError("Invalid row")
        finally:
            if phone is not None:
                os.close(phone)
    finally:
        os.close(usb)
    if not count or not done:
        raise ValueError("Empty or incomplete inventory")
    return count, derived


def main():
    os.umask(0o077)
    lower = Path("/mnt/hdd/VsmartPool/immich")
    upper = Path("/native/immich-temporary/upper")
    if sys.argv[1:] == ["prepare"]:
        if not os.statvfs(lower).f_flag & os.ST_RDONLY:
            raise ValueError("Expected a read-only source")
        mirror_dirs(lower, upper)
    elif sys.argv[1:] == ["check"]:
        total, derived = verify(sys.stdin, lower, upper, 3)
        print(f"Verified combined view of {total} originals and {derived} associated files")
    elif sys.argv[1:] == ["primary"]:
        total, derived = verify(sys.stdin, lower, None, 3)
        print(f"Verified HDD view of {total} originals and {derived} associated files")
    elif sys.argv[1:] == ["pool"]:
        first, second = check_pool(3)
        total, derived = verify(sys.stdin, first, second, 3, pool=True)
        check_pool(3)
        print(f"Verified two-drive view of {total} originals and {derived} associated files")
    else:
        raise ValueError("Invalid action")


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, RecursionError) as exc:
        # Avoid paths, SQL data or credentials in the service log.
        print(f"Immich storage check failed ({type(exc).__name__})", file=sys.stderr)
        sys.exit(1)
