"""Guest integration check. Run with unshare -m and the path to the mergerfs binary."""

import errno
from contextlib import redirect_stdout
from io import StringIO
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import storage_pool as pool


def cannot_create(path):
    try:
        with path.open("xb"):
            pass
    except OSError as error:
        assert error.errno in (errno.EROFS, errno.ENOSPC), error
        return
    path.unlink()
    raise AssertionError("Write reached an empty backing directory")


def free_loop():
    return Path(subprocess.check_output(["losetup", "-f"], text=True).strip())


def attach_image(device, image, visible, loops):
    pool.run("losetup", device, image)
    loops[device] = image
    sysdev = Path("/sys/block") / device.name
    visible[device.name] = ((sysdev / "dev").read_text().strip(),
                            (sysdev / "diskseq").read_text().strip())


def detach_image(device, image):
    backing = (Path("/sys/block") / device.name / "loop/backing_file").read_text().strip()
    if Path(backing) != image:
        raise RuntimeError(f"Unexpected backing file for {device}")
    pool.run("losetup", "-d", device)


def check_capacity(ids):
    def capacity(path):
        stats = os.statvfs(path)
        return stats.f_blocks * stats.f_frsize

    size = capacity(pool.PUBLIC)
    assert size == sum(capacity(pool.VIEW / uid) for uid in ids)
    print(f"{len(ids)} active member(s), {size} bytes combined", flush=True)


def storage_status():
    output = StringIO()
    with redirect_stdout(output):
        pool.status()
    return output.getvalue()


def main(binary):
    if os.readlink("/proc/self/ns/mnt") == os.readlink("/proc/1/ns/mnt"):
        raise SystemExit("Run under unshare -m")
    pool.run("mount", "--make-rprivate", "/")
    # A private tmpfs holds both regular image files and every path the manager can change.
    work = Path(tempfile.mkdtemp(prefix="vsmart-pool-fixture-", dir="/run"))
    pool.run("mount", "-t", "tmpfs", "-o", "size=256m", "tmpfs", work)
    pool.BASE, pool.REGISTRY = work / "run", work / "etc" / "volumes"
    pool.VIEW, pool.LAYOUT = pool.BASE / "mounts", pool.BASE / "layout"
    pool.PUBLIC, pool.POOL = work / "storage", pool.VIEW / "pool"
    pool.BINARY = binary
    visible, loops = {}, {}
    pool.usb_nodes = lambda: visible.copy()  # Map synthetic USB events to real loop devices.
    try:
        pool.apply("init")
        cannot_create(pool.PUBLIC / "missing")
        ids = []
        photo_name = "Ảnh-gia-đình.jpg"
        for i, mib in enumerate((48, 80, 112)):
            img = work / f"disk-{i}.img"
            with img.open("xb") as f:
                f.truncate(mib * 1024**2)
            if i == 0:
                pool.run("mkfs.vfat", "-n", "POOLTST0", img)
            else:
                # The two NTFS drives intentionally have the same label and separate UUIDs.
                pool.run("mkntfs", "-Q", "-F", "-s", "512", "-p", "0", "-L", "VSMART-HDD", img)
            device = free_loop()
            attach_image(device, img, visible, loops)
            uid, kind = pool.probe(device.name)
            assert uid not in ids and kind == ("vfat" if i == 0 else "ntfs"), (uid, kind)
            ids.append(uid)
            if i == 0:
                with patch.object(pool, "member_data", side_effect=OSError(errno.EIO, "flush failed")) as check:
                    try:
                        pool.apply("add", uid)
                    except RuntimeError as exc:
                        assert "flush failed" in str(exc)
                    else:
                        raise AssertionError("Drive with failed flush was accepted")
                    pool.apply()
                    pool.apply()
                    assert check.call_count == 1, "Failed disk retried without a reconnect or explicit add"
                cannot_create(pool.PUBLIC / "unverified")
                assert pool.VIEW / uid not in pool.mount_table()
            pool.apply("add", uid)
            check_capacity(ids)
            marker = f"through-pool-{i}"
            (pool.PUBLIC / marker).write_bytes(marker.encode())
            assert (pool.VIEW / uid / "VsmartPool" / marker).read_bytes() == marker.encode()
            assert sum((pool.VIEW / member / "VsmartPool" / marker).is_file() for member in ids) == 1
            if i == 1:
                (pool.PUBLIC / photo_name).write_bytes(b"photo")
        for i in range(len(ids)):
            marker = f"through-pool-{i}"
            assert (pool.PUBLIC / marker).read_bytes() == marker.encode()
        for uid in ids:
            folder = pool.VIEW / uid / "VsmartPool" / "albums"
            folder.mkdir()
            (folder / uid).write_text(uid)
        (pool.PUBLIC / "albums").rename(pool.PUBLIC / "renamed-albums")
        assert not (pool.PUBLIC / "albums").exists()
        assert sorted(p.name for p in (pool.PUBLIC / "renamed-albums").iterdir()) == sorted(ids)
        # Distinct pre-existing files can share a relative path on an incoming drive.
        for uid, value in zip(ids, (b"first", b"hidden")):
            (pool.VIEW / uid / "VsmartPool" / "duplicate").write_bytes(value)
        assert (pool.PUBLIC / "duplicate").read_bytes() == b"first"
        with (pool.PUBLIC / "duplicate").open("r+b") as f:
            f.truncate(2)
        assert (pool.VIEW / ids[1] / "VsmartPool" / "duplicate").read_bytes() == b"hidden"
        (pool.PUBLIC / "duplicate").unlink()
        assert (pool.PUBLIC / "duplicate").read_bytes() == b"hidden"
        foreign = pool.VIEW / ids[0]
        pool.run("mount", "-t", "tmpfs", "-o", "size=1m", "tmpfs", foreign)
        try:
            (foreign / "VsmartPool").mkdir()
            try:
                pool.apply()
            except RuntimeError as exc:
                assert "Unrecognized mount" in str(exc)
            else:
                raise AssertionError("Unexpected member mount was accepted")
            assert pool.mount_table()[foreign][1] == "tmpfs"
            assert not (pool.PUBLIC / "through-pool-0").exists()
            assert (pool.PUBLIC / "through-pool-1").is_file()
        finally:
            pool.run("umount", foreign)
        pool.apply()
        # Kill only the FUSE daemon in this private fixture namespace, then reconcile.
        own_namespace = os.readlink("/proc/self/ns/mnt")
        processes = []
        for p in Path("/proc").glob("[0-9]*"):
            try:
                if os.readlink(p / "ns/mnt") == own_namespace and os.path.samefile(p / "exe", binary):
                    processes.append(int(p.name))
            except (FileNotFoundError, PermissionError):
                continue
        assert len(processes) == 1, processes
        with (pool.PUBLIC / "through-pool-0").open("rb"):
            os.kill(processes[0], signal.SIGKILL)
            for _ in range(50):
                try:
                    os.getxattr(pool.POOL / ".mergerfs", pool.BRANCHES)
                except OSError:
                    break
                time.sleep(.1)
            pool.apply()
        assert (pool.PUBLIC / "through-pool-0").read_bytes() == b"through-pool-0"
        first = next(iter(visible))
        removed = visible.pop(first)
        pool.apply()
        assert not (pool.PUBLIC / "through-pool-0").exists()
        assert (pool.PUBLIC / "through-pool-1").is_file()
        assert (pool.PUBLIC / "through-pool-2").is_file()
        check_capacity(ids[1:])
        cannot_create(pool.VIEW / ids[0] / "fallen-through")
        visible[first] = removed
        pool.apply()
        assert (pool.PUBLIC / "through-pool-0").read_bytes() == b"through-pool-0"
        pool.apply("remove", ids[0])
        assert pool.registered() == ids[1:]

        # Return one same-label NTFS drive under a different block-device name.
        image = work / "disk-1.img"
        old = next(device for device, backing in loops.items() if backing == image)
        with (pool.VIEW / ids[1] / "VsmartPool" / photo_name).open("rb") as reader:
            try:
                pool.apply("eject", ids[1])
            except RuntimeError:
                assert reader.read() == b"photo"
                assert "Eject pending" in storage_status()
            else:
                raise AssertionError("Busy volume reported as safely ejected")
        pool.apply("eject", ids[1])
        pool.apply("eject", ids[1])
        pool.apply()
        assert pool.registered() == ids[1:]
        assert pool.VIEW / ids[1] not in pool.mount_table()
        assert "Safely ejected" in storage_status()
        check_capacity(ids[2:])
        assert not (pool.PUBLIC / photo_name).exists()
        del visible[old.name]
        pool.apply()
        check_capacity(ids[2:])
        assert not (pool.PUBLIC / photo_name).exists()
        assert (pool.PUBLIC / "through-pool-2").read_bytes() == b"through-pool-2"
        replacement = free_loop()
        assert replacement != old
        detach_image(old, image)
        del loops[old]
        attach_image(replacement, image, visible, loops)
        pool.apply()
        check_capacity(ids[1:])
        assert (pool.PUBLIC / photo_name).read_bytes() == b"photo"
        assert (pool.PUBLIC / "through-pool-1").read_bytes() == b"through-pool-1"
        assert (pool.PUBLIC / "through-pool-2").read_bytes() == b"through-pool-2"
        pool.apply("remove", ids[1])
        pool.apply("remove", ids[2])
        # Read the unmounted NTFS image with a second driver, as a separate computer would.
        names = subprocess.check_output(
            ["ntfsls", "-p", "/VsmartPool", work / "disk-1.img"],
            env={**os.environ, "LC_ALL": "C.UTF-8"}, encoding="utf-8",
        ).splitlines()
        assert photo_name in names, f"NTFS has the wrong Unicode filename: {names!r}"
        cannot_create(pool.PUBLIC / "no-members")
        pool.apply("stop")
        cannot_create(pool.PUBLIC / "stopped")
        print("Verified hot-add, combined capacity, whole-file placement, partial loss, "
              "reconnection, removal and read-only fallback.")
    finally:
        # Dispose only of fixture mount points and loops still backed by our own scratch images.
        for p in sorted((p for p in pool.mount_table() if p.is_relative_to(work)),
                        key=lambda p: len(p.parts), reverse=True):
            if p != work:
                pool.run("umount", p)
        for device, img in loops.items():
            detach_image(device, img)
        pool.run("umount", work)
        work.rmdir()


if __name__ == "__main__":
    main(sys.argv[1])
