#!/usr/bin/env python3
"""Manage the Vsmart guest's USB filesystems and its mergerfs mount."""

import argparse
import errno
import fcntl
import os
from pathlib import Path
import re
import shlex
import signal
import subprocess
import sys
import tempfile
import threading
import time
from typing import NamedTuple


BASE = Path("/run/vsmart-storage")
LAYOUT = BASE / "layout"
VIEW = BASE / "mounts"
POOL = VIEW / "pool"
PUBLIC = Path("/srv/storage")
REGISTRY = Path("/etc/vsmart-storage/volumes")
BINARY = "/usr/local/bin/mergerfs"
POOL_NAME = "vsmart-storage"
BRANCHES = "user.mergerfs.branches"
FILESYSTEMS = {"exfat": "exfat", "vfat": "vfat", "ext4": "ext4", "ntfs": "ntfs3"}
EJECTED = "Ejected until this disk reconnects."


class Mount(NamedTuple):
    device: str
    fstype: str
    source: str
    flags: set
    super_flags: set
    root: str
    mount_id: str


def volume_id(text):
    if not re.fullmatch(r"(?:[0-9a-f]{4}-[0-9a-f]{4}|[0-9a-f]{16}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})",
                        text, re.IGNORECASE):
        raise ValueError(f"Invalid filesystem UUID: {text!r}")
    return text.upper()


def signature(line):
    try:
        words = shlex.split(line)
        fields = dict(w.split("=", 1) for w in words[1:] if "=" in w)
        return volume_id(fields["UUID"]), fields["TYPE"]
    except (KeyError, ValueError):
        return None


def usb_nodes(index=Path("/sys/block")):
    nodes = {}
    for disk in index.glob("sd*"):
        if not any(re.fullmatch(r"usb[0-9]+", p) for p in disk.resolve().parts):
            continue
        try:
            sequence = (disk / "diskseq").read_text().strip()
            partitions = [p for p in disk.glob(disk.name + "*") if (p / "partition").is_file()]
            for part in partitions or [disk]:
                nodes[part.name] = (part.joinpath("dev").read_text().strip(), sequence)
        except FileNotFoundError:
            continue  # USB topology changed during the scan.
    return nodes


def probe(name):
    try:
        result = subprocess.run(["blkid", "/dev/" + name], capture_output=True, text=True,
                                errors="replace", timeout=10)
    except subprocess.TimeoutExpired:
        return None
    return signature(result.stdout) if result.returncode == 0 else None


def eligible(ids, devices):
    wanted = {}
    for uid in ids:
        matches = [(name, sig[1]) for name, sig in devices.items() if sig and sig[0] == uid]
        if len(matches) == 1 and matches[0][1] in FILESYSTEMS:
            wanted[uid] = matches[0]
    return wanted


def mount_table(data=None):
    if data is None:
        data = Path("/proc/self/mountinfo").read_text()
    result = {}
    for line in data.splitlines():
        start, end = line.split(" - ", 1)
        before, after = start.split(), end.split()
        path = re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), before[4])
        result[Path(path)] = Mount(before[2], after[0], after[1], set(before[5].split(",")),
                                   set(after[2].split(",")), before[3], before[0])
    return result


def registered():
    if not REGISTRY.exists():
        return []
    return list(dict.fromkeys(volume_id(s) for s in REGISTRY.read_text().splitlines() if s))


def atomic_text(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as f:
        tmp = Path(f.name)
        try:
            f.write(text)
            f.flush()
            os.fsync(f.fileno())
            os.replace(tmp, path)
            sync_directory(path.parent)
        finally:
            tmp.unlink(missing_ok=True)


def sync_directory(path):
    directory = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


def run(*args):
    subprocess.run(args, check=True, timeout=25)


def prepare_paths(ids):
    if os.path.lexists(PUBLIC) and (not PUBLIC.is_symlink() or PUBLIC.readlink() != POOL):
        raise RuntimeError(f"Existing path at {PUBLIC}; refusing to cover it")
    LAYOUT.mkdir(parents=True, exist_ok=True)
    VIEW.mkdir(exist_ok=True)
    table = mount_table()
    if VIEW not in table:
        if any(VIEW.iterdir()):
            raise RuntimeError(f"Unexpected files at {VIEW}")
        run("mount", "--bind", LAYOUT, VIEW)
    if not os.path.samefile(LAYOUT, VIEW):
        raise RuntimeError(f"Unexpected mount at {VIEW}")
    if "ro" not in mount_table()[VIEW].flags:
        run("mount", "-o", "remount,bind,ro", LAYOUT, VIEW)
    if "ro" not in mount_table()[VIEW].flags:
        raise RuntimeError("Read-only backing for empty mount points unavailable")
    for name in ["pool", "empty", *ids]:
        (LAYOUT / name).mkdir(exist_ok=True)
    if not PUBLIC.is_symlink():
        PUBLIC.symlink_to(POOL)


def branch_value(ids):
    return ":".join(f"{VIEW}/{uid}/VsmartPool=RW" for uid in ids) or f"{VIEW}/empty=RO"


def member_data(uid):
    root = VIEW / uid
    folder = root / "VsmartPool"
    marker = root / ".vsmart-storage-owner"
    expected = f"vsmart-storage-v1 {uid}\n"
    if folder.is_symlink() or marker.is_symlink():
        raise RuntimeError(f"{uid}: unexpected symlink at the pool directory or ownership marker")
    if any(p == folder or folder in p.parents for p in mount_table()):
        raise RuntimeError(f"{uid}: unexpected mount inside its pool directory")
    if marker.exists():
        if not marker.is_file() or marker.stat().st_size != len(expected) or marker.read_bytes() != expected.encode():
            raise RuntimeError(f"{uid}: unexpected ownership marker")
    folder.mkdir(exist_ok=True)
    if not folder.is_dir() or folder.stat().st_dev != root.stat().st_dev:
        raise RuntimeError(f"{uid}: pool directory is outside this volume")
    if not marker.exists():
        if next(folder.iterdir(), None) is not None:
            raise RuntimeError(f"{uid}: an unmanaged VsmartPool directory already contains files")
        atomic_text(marker, expected)
    # Even a valid marker can remain cached after an earlier USB write failed.
    # Exercise this attachment before giving clients a writable branch.
    with tempfile.TemporaryFile(dir=folder) as check:
        check.write(os.urandom(4096))
        check.flush()
        os.fsync(check.fileno())
    sync_directory(folder)
    return folder


def current_branches():
    try:
        return os.getxattr(POOL / ".mergerfs", BRANCHES).decode()
    except OSError as exc:
        if exc.errno == errno.ENOTCONN:
            return None
        raise


def publish(ids, *, start=True):
    desired = branch_value(ids)
    info = mount_table().get(POOL)
    if info:
        if info[1:3] != ("fuse.mergerfs", POOL_NAME):
            raise RuntimeError(f"Unexpected filesystem at {POOL}")
        if current_branches() is None:
            run("umount", "-l", POOL)  # ENOTCONN confirmed; old client handles cannot recover.
            info = None
    if not info:
        if not start:
            return
        options = ("fsname=" + POOL_NAME + ",category.create=mfs,category.search=ff,func.unlink=ff,func.truncate=ff,"
                   "minfreespace=0,allow_other,default_permissions,nosuid,nodev,noexec,statfs_ignore=ro")
        run(BINARY, "-o", options, desired, POOL)
        info = mount_table().get(POOL)
    if not info or info[1:3] != ("fuse.mergerfs", POOL_NAME):
        raise RuntimeError(f"Unexpected filesystem at {POOL}")
    control = POOL / ".mergerfs"
    if os.getxattr(control, BRANCHES).decode() != desired:
        os.setxattr(control, BRANCHES, desired.encode())
    if os.getxattr(control, BRANCHES).decode() != desired:
        raise RuntimeError("mergerfs did not accept the requested members")


def lease(uid):
    return BASE / "leases" / uid


def failed_attachment(uid):
    return BASE / "failed" / uid


def hold_attachment(uid, identity, error):
    atomic_text(failed_attachment(uid), " ".join(identity) + "\n" + str(error).replace("\n", " ")[:256] + "\n")


def is_held(uid, identity):
    path = failed_attachment(uid)
    return path.is_file() and path.read_text().splitlines()[:1] == [" ".join(identity)]


def disk_is_mounted(identity, nodes, table):
    siblings = {device for device, sequence in nodes.values() if sequence == identity[1]}
    return any(m.device in siblings for m in table.values())


def owned_mount(stamp, info):
    return (len(stamp) == 4 and stamp[0] == info.device and info.root == "/"
            and info.source == "/dev/" + stamp[2] and info.fstype in FILESYSTEMS.values()
            and stamp[3] in (info.mount_id, "pending"))


def inventory(nodes):
    # A mount verified against this physical attachment keeps its identity across slow probes.
    known = {}
    kinds = {kernel: kind for kind, kernel in FILESYSTEMS.items()}
    for path, info in mount_table().items():
        if path.parent == VIEW and info.fstype in kinds and lease(path.name).is_file():
            stamp = lease(path.name).read_text().split()
            if owned_mount(stamp, info) and stamp[3] == info.mount_id:
                try:
                    known[tuple(stamp[:2])] = (volume_id(path.name), kinds[info.fstype])
                except ValueError:
                    continue
    return {name: known.get(identity) or probe(name) for name, identity in nodes.items()}


def reconcile(ids, nodes, devices, *, stopping=False):
    prepare_paths(ids)
    wanted = eligible(ids, devices)
    table = mount_table()
    ready, stale, problems = set(), [], []
    for path, info in table.items():
        if path.parent != VIEW or path == POOL:
            continue
        try:
            uid = volume_id(path.name)
        except ValueError:
            problems.append(f"Unexpected mount at {path}; left in place")
            continue
        record = lease(uid)
        stamp = record.read_text().split() if record.exists() else []
        if not owned_mount(stamp, info):
            problems.append(f"Unrecognized mount at {path}; left in place")
            continue
        if uid in wanted and tuple(stamp[:2]) == nodes[wanted[uid][0]] and not is_held(uid, stamp[:2]):
            folder = path / "VsmartPool"
            if any(p == folder or folder in p.parents for p in table):
                problems.append(f"{uid} has an unexpected mount inside its pool directory")
            elif "rw" in info.flags and "rw" in info.super_flags:
                try:
                    if stamp[3] == "pending":
                        member_data(uid)
                        atomic_text(record, " ".join([*stamp[:3], info.mount_id]) + "\n")
                    ready.add(uid)
                except (OSError, RuntimeError) as exc:
                    hold_attachment(uid, stamp[:2], exc)
                    stale.append((uid, path))
                    problems.append(str(exc))
            else:
                hold_attachment(uid, stamp[:2], "filesystem went read-only")
                stale.append((uid, path))
                problems.append(f"{uid} is mounted read-only; check the drive")
        else:
            stale.append((uid, path))

    # Stop routing new opens to a removed member before attempting a normal unmount.
    publish([uid for uid in ids if uid in ready], start=not stopping)
    for uid, path in stale:
        try:
            run("umount", path)
            lease(uid).unlink(missing_ok=True)
        except (OSError, subprocess.SubprocessError) as exc:
            problems.append(f"{uid} could not unmount: {exc}")
    for uid, (name, kind) in wanted.items():
        path, source = VIEW / uid, Path("/dev") / name
        identity = nodes[name]
        if uid in ready or path in mount_table() or is_held(uid, identity):
            continue
        attempted = False
        try:
            if any(m.device == identity[0] for m in mount_table().values()):
                raise RuntimeError(f"{source} already mounted elsewhere")
            if usb_nodes().get(name) != identity or probe(name) != (uid, kind):
                raise RuntimeError("device changed before mount")
            stamp = [*identity, name, "pending"]
            atomic_text(lease(uid), " ".join(stamp) + "\n")
            options = "rw,nosuid,nodev,noexec,noatime"
            if kind in ("exfat", "vfat", "ntfs"):
                options += ",uid=0,gid=0,fmask=0133,dmask=0022"
            if kind == "ntfs":
                options += ",iocharset=utf8"
            attempted = True
            run("mount", "-t", FILESYSTEMS[kind], "-o", options, source, path)
            info = mount_table().get(path)
            if (not info or not owned_mount(stamp, info) or "rw" not in info.flags or "rw" not in info.super_flags
                    or usb_nodes().get(name) != identity):
                raise RuntimeError("writable USB mount identity did not verify")
            member_data(uid)
            atomic_text(lease(uid), " ".join([*stamp[:3], info.mount_id]) + "\n")
            ready.add(uid)
        except (OSError, RuntimeError, subprocess.SubprocessError) as exc:
            problems.append(f"{uid}: {exc}")
            if attempted:
                hold_attachment(uid, identity, exc)
                info = mount_table().get(path)
                if info and owned_mount(stamp, info):
                    try:
                        run("umount", path)
                        lease(uid).unlink(missing_ok=True)
                    except (OSError, subprocess.SubprocessError) as unmount_error:
                        problems.append(f"{uid} could not unmount: {unmount_error}")
    publish([uid for uid in ids if uid in ready], start=not stopping)
    if problems:
        raise RuntimeError("; ".join(problems))
    return ready


def apply(action="sync", uid=None):
    BASE.mkdir(exist_ok=True)
    with (BASE / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if action == "stop":
            if VIEW in mount_table():
                try:
                    reconcile([], {}, {}, stopping=True)
                finally:
                    if mount_table().get(POOL, (None, None, None))[1:3] == ("fuse.mergerfs", POOL_NAME):
                        run("umount", POOL)
            return
        ids = registered()
        if action == "init":
            prepare_paths(ids)
            info = mount_table().get(POOL)
            if info and info[1:3] != ("fuse.mergerfs", POOL_NAME):
                raise RuntimeError(f"Unexpected filesystem at {POOL}")
            if not info or current_branches() is None:
                publish([])
            return
        nodes = usb_nodes()
        devices = inventory(nodes)
        if action == "eject":
            target = eligible([uid], devices).get(uid)
            if uid not in ids or not target:
                raise ValueError("Expected one connected, enrolled filesystem with that UUID")
            identity = nodes[target[0]]
            if usb_nodes().get(target[0]) != identity:
                raise RuntimeError("USB attachment changed before eject")
            hold_attachment(uid, identity, EJECTED)
        if action == "add":
            failed_attachment(uid).unlink(missing_ok=True)
        if action == "add" and uid not in ids:
            if uid not in eligible([uid], devices):
                raise ValueError("Expected one attached USB filesystem with that UUID and a supported type")
            ids.append(uid)
            atomic_text(REGISTRY, "".join(i + "\n" for i in ids))
        elif action == "remove" and uid in ids:
            ids.remove(uid)
            atomic_text(REGISTRY, "".join(i + "\n" for i in ids))
        ready = reconcile(ids, nodes, devices)
        if action == "add" and uid not in ready:
            raise RuntimeError(f"{uid} is enrolled but unavailable")
        if action == "remove" and VIEW / uid in mount_table():
            raise RuntimeError(f"{uid} is still mounted")
        if action == "eject" and disk_is_mounted(identity, nodes, mount_table()):
            raise RuntimeError("A filesystem on this disk is still mounted. Keep it connected.")


def status():
    ids, nodes, table = registered(), usb_nodes(), mount_table()
    inventory_cache = inventory(nodes)
    for name, sig in inventory_cache.items():
        if sig:
            uid, kind = sig
            print(f"/dev/{name}  {uid}  {kind}  {'enrolled' if uid in ids else 'available'}")
    members = ""
    if table.get(POOL, (None, None, None))[1:3] == ("fuse.mergerfs", POOL_NAME):
        members = os.getxattr(POOL / ".mergerfs", BRANCHES).decode()
    active = []
    for uid in ids:
        if branch_value([uid]) in members.split(":"):
            active.append(uid)
        else:
            print(f"{uid}  offline or unavailable")
            for name, sig in inventory_cache.items():
                if sig and sig[0] == uid and is_held(uid, nodes[name]):
                    reason = failed_attachment(uid).read_text().splitlines()[1]
                    if reason != EJECTED:
                        print("  Attachment held after failure:", reason)
                    elif disk_is_mounted(nodes[name], nodes, table):
                        print("  Eject pending. A filesystem on this disk is still mounted.")
                    else:
                        print("  Safely ejected. Waiting for reconnection.")
    print(f"{PUBLIC}: {len(active)} active member(s)")
    if active:
        stats = os.statvfs(POOL)
        print(f"{stats.f_blocks * stats.f_frsize} bytes total; {stats.f_bavail * stats.f_frsize} bytes available")


def watch():
    stopped = threading.Event()
    signal.signal(signal.SIGTERM, lambda signum, frame: stopped.set())
    previous = None
    next_check = 0
    while not stopped.is_set():
        try:
            table = mount_table()
            own_pool = table.get(POOL, (None, None, None))[1:3] == ("fuse.mergerfs", POOL_NAME)
            mounts = {p: info for p, info in table.items() if VIEW in p.parents}
            fingerprint = (usb_nodes(), registered(), mounts, current_branches() if own_pool else None)
            if fingerprint != previous or time.monotonic() >= next_check:
                apply()
                previous = fingerprint
                next_check = time.monotonic() + 300
        except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as exc:
            print(exc, file=sys.stderr, flush=True)
            previous = None
        stopped.wait(15)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="action", required=True)
    for name in ("status", "sync", "init", "watch", "stop"):
        sub.add_parser(name)
    for name in ("add", "remove", "eject"):
        sub.add_parser(name).add_argument("uuid", type=volume_id)
    args = parser.parse_args()
    if args.action == "watch":
        watch()
    elif args.action == "status":
        status()
    else:
        apply(args.action, getattr(args, "uuid", None))
        if args.action == "eject":
            print(f"{args.uuid} ejected. You can unplug the disk. Enrollment is saved.")


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as error:
        sys.exit(str(error))
