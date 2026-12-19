"""Offline checks and file operations for a supervised Immich storage move.

No command-line write entry point. The caller holds the maintenance lock,
verifies the enrolled device and enforces one writer, power and rate limits.
All paths are private. Do not put exceptions with filenames in service logs.
"""

from contextlib import contextmanager, nullcontext
import hashlib
import os
import re
import stat


ROOTS = {"backups", "encoded-video", "library", "profile", "thumbs", "upload"}
INTERNAL = ".vsmart-internal-id"
DIRECTORY = os.O_RDONLY | os.O_NOFOLLOW | os.O_DIRECTORY
CHUNK = 64 * 1024
FLUSH = 4 * 1024 * 1024


def require(condition):
    if not condition:
        raise ValueError("Unverified storage transition")


def pieces(rel):
    # This move has only ASCII names. Avoid ambiguous NTFS spellings.
    parts = rel.split("/")
    require(parts[0] in ROOTS)
    for p in parts:
        require(re.fullmatch(r"[a-zA-Z0-9()_ .,+~-]{1,255}", p) and not p.endswith((" ", ".")))
        require(not re.fullmatch(r"(?i:con|prn|aux|nul|com[0-9]|lpt[0-9])", p.split(".")[0].rstrip()))
    return parts


def validate_tree(tree):
    files, dirs, hidden = tree["files"], set(tree["dirs"]), set(tree["other"])
    require(len(dirs) == len(tree["dirs"]) and ROOTS <= dirs)
    require(not hidden.intersection(files) and not dirs.intersection(files.keys() | hidden))
    require(set(tree["opaque"]) <= dirs)
    for p in dirs | files.keys() | hidden:
        if p == INTERNAL:
            require(p in files and files[p][0] == 33)
            continue
        parts = pieces(p)
        if len(parts) > 1:
            require(p.rsplit("/", 1)[0] in dirs)
        else:
            require(p in dirs)
        if p in files:
            size, mtime, links = files[p]
            require(size > 0 and mtime > 0 and links == 1)
    return dirs


def plan(trees, rows):
    """Accept only an additive delta and explicitly retired backup archives.

    Inputs are independent snapshots of the lower disk, upper phone and
    active merged view, plus every referenced original and derivative.
    """
    lower, upper, view = (trees[k] for k in "LUV")
    ld, ud, vd = (validate_tree(trees[k]) for k in "LUV")
    old, new, live = (trees[k]["files"] for k in "LUV")
    require(not lower["other"] and not view["other"] and not lower["opaque"] and not view["opaque"])
    require(not ld.intersection(upper["opaque"]) and ld | ud == vd)
    require(INTERNAL not in old and INTERNAL in new)
    marks = {d + "/.immich" for d in ROOTS}
    require(old.keys() & new.keys() == marks)
    retire = {}
    for p, entry in upper["other"].items():
        require(entry == "whiteout" and re.fullmatch(r"backups/[^/]+[.]gz", p) and p in old)
        require(p not in rows)
        retire[p] = old[p]
    expected = {**old, **new}
    for p in retire:
        del expected[p]
    require(live == expected)
    all_paths = vd | old.keys() | new.keys()
    require(len({p.lower() for p in all_paths}) == len(all_paths))
    add = {p: new[p] for p in sorted(new) if p != INTERNAL and p not in marks}
    originals = {}
    require(rows and rows.keys() <= live.keys() - marks - {INTERNAL})
    for rel, item in rows.items():
        if "h" in item:
            require(re.fullmatch("[0-9a-f]{40}", item["h"]) and live[rel][0] == item["n"])
            if rel in add:
                originals[rel] = item["h"]
        else:
            require(item.get("kind") in ("thumbnail", "preview", "fullsize", "encoded_video"))
    require(originals)
    return dict(add=add, retire=retire, originals=originals, mkdir=sorted(vd - ld), dirs=sorted(vd),
                final={**{p: meta for p, meta in old.items() if p not in retire}, **add})


def same_meta(a, b):
    # NTFS stores timestamps in multiples of 100 ns.
    return a[0] == b[0] and a[1] // 100 == b[1] // 100 and a[2] == b[2] == 1


def check_final(manifest, tree):
    require(sorted(validate_tree(tree)) == manifest["dirs"])
    require(not tree["other"] and not tree["opaque"])
    expected = manifest["final"]
    require(expected.keys() == tree["files"].keys())
    for p, meta in tree["files"].items():
        require(same_meta(expected[p], meta))


@contextmanager
def parent(root, rel):
    parts = pieces(rel)
    fd = os.open(root, DIRECTORY)
    try:
        device = os.fstat(fd).st_dev
        for part in parts[:-1]:
            child = os.open(part, DIRECTORY, dir_fd=fd)
            os.close(fd)
            fd = child
            require(os.fstat(fd).st_dev == device)
        yield fd, parts[-1]
    finally:
        os.close(fd)


def verify_file(s, device, info):
    require(stat.S_ISREG(s.st_mode) and s.st_dev == device)
    require(same_meta([s.st_size, s.st_mtime_ns, s.st_nlink], info))


@contextmanager
def create(root, rel):
    # Parents must already have been created under exclusive control.
    with parent(root, rel) as (fd, name):
        out = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=fd)
        try:
            yield out
        finally:
            os.close(out)


def transfer(source, rel, info, tick, *, expected_sha1=None, expected_sha256=None, target=None):
    """Read and hash one regular file. A copy always needs an independent digest.

    tick(0) checks health before opening files. Positive ticks are cumulative
    work increments. Any error leaves a new partial file isolated in staging.
    """
    require(target is None or expected_sha256 is not None)
    tick(0)
    a, b = hashlib.sha1(), hashlib.sha256()
    with parent(source, rel) as (fd, name):
        device = os.fstat(fd).st_dev
        with os.fdopen(os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd),
                       "rb", buffering=0) as f:
            before = os.fstat(f.fileno())
            verify_file(before, device, info)
            with (create(target, rel) if target is not None else nullcontext()) as out:
                count = unsynced = 0
                while count < info[0]:
                    chunk = f.read(min(CHUNK, info[0] - count))
                    require(chunk)
                    count += len(chunk)
                    if expected_sha1:
                        a.update(chunk)
                    b.update(chunk)
                    if out is not None:
                        require(os.write(out, chunk) == len(chunk))
                        unsynced += len(chunk)
                        if unsynced >= FLUSH:
                            os.fsync(out)
                            unsynced = 0
                    tick(len(chunk))
                after = os.fstat(f.fileno())
                require(not f.read(1) and before.st_mtime_ns == after.st_mtime_ns
                        and before.st_ctime_ns == after.st_ctime_ns)
                verify_file(after, device, info)
                require(expected_sha1 is None or a.hexdigest() == expected_sha1)
                require(expected_sha256 is None or b.hexdigest() == expected_sha256)
                if out is not None:
                    os.utime(out, ns=(info[1], info[1]))
                    os.fsync(out)
    return b.hexdigest()


def move_new(source, target, rel, info):
    """Move an already verified staged file while all other writers are stopped.

    Use the same function with reversed roots for a supervised rollback.
    Both roots must be on the same volume. The caller keeps a move journal.
    """
    with parent(source, rel) as (src, name), parent(target, rel) as (dst, _):
        device = os.fstat(src).st_dev
        require(os.fstat(dst).st_dev == device)
        before = os.stat(name, dir_fd=src, follow_symlinks=False)
        verify_file(before, device, info)
        try:
            os.stat(name, dir_fd=dst, follow_symlinks=False)
        except FileNotFoundError:
            pass
        else:
            raise FileExistsError("Destination occupied")
        os.rename(name, name, src_dir_fd=src, dst_dir_fd=dst)
        after = os.stat(name, dir_fd=dst, follow_symlinks=False)
        require(os.path.samestat(before, after))
        verify_file(after, device, info)
