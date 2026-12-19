"""Exercise the Immich storage modes without USB or a mount syscall."""
from contextlib import contextmanager
import fcntl
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


NATIVE = Path(__file__).resolve().parents[1] / "native"


def check_mount_lock(case):
    """The caller must own the lock while NTFS starts. Its daemon must not inherit it."""
    box = case.root / "box"
    pattern = "*/ntfs-3g)"
    case.assertEqual(box.read_text().count(pattern), 1)
    box.write_text(box.read_text().replace(pattern, pattern + """
                flock -n run/hdd-overlay.lock true && exit 78
                for fd in /proc/$$/fd/*; do
                    if [ "$fd" -ef run/hdd-overlay.lock ]; then
                        echo 'daemon inherited mount lock' >&2
                        exit 79
                    fi
                done"""))
    lock = case.root / "run/hdd-overlay.lock"
    result = case.invoke("hdd.sh", "mount")
    case.assertEqual(result.returncode, 0, result.stderr)
    with lock.open("a") as other:
        fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)
        for action in ("mount", "umount"):
            for args in ([], ["locked"]):
                case.assertNotEqual(case.invoke("hdd.sh", action, *args).returncode, 0)
    case.assertEqual(case.invoke("hdd.sh", "umount").returncode, 0)


def load_helper():
    spec = importlib.util.spec_from_file_location("immich_overlay", NATIVE / "immich-overlay.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@contextmanager
def directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        yield fd
    finally:
        os.close(fd)


class Inventory(unittest.TestCase):
    def setUp(self):
        self.helper = load_helper()
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.lower, self.upper, self.view = (Path(temp.name) / p for p in ("usb", "phone", "merged"))
        for p in (self.lower, self.upper, self.view):
            p.mkdir()
        self.photo = "library/one/hình.jpg"
        self.video = "upload/two/clip.mp4"
        self.thumb = "thumbs/one/old.webp"
        for src, rel in [(self.lower, self.photo), (self.upper, self.video), (self.lower, self.thumb)]:
            (src / rel).parent.mkdir(parents=True)
            (src / rel).write_bytes(b"123")
            (self.view / rel).parent.mkdir(parents=True)
            os.link(src / rel, self.view / rel)
        self.lines = [self.row(self.photo), self.row(self.video), self.row(self.thumb, "derived", -1), "END\n"]

    @staticmethod
    def row(path, kind="original", size=3):
        return f"{kind}|{size}|{('/usr/src/app/upload/' + path).encode().hex()}\n"

    def audit(self):
        with directory(self.view) as fd:
            return self.helper.verify(self.lines, self.lower, self.upper, fd)

    def test_both_sources_must_be_visible(self):
        self.assertEqual(self.audit(), (2, 1))
        (self.view / self.photo).unlink()
        with self.assertRaises((OSError, ValueError)):
            self.audit()

    def test_original_cannot_be_shadowed_even_by_same_size_copy(self):
        (self.upper / self.photo).parent.mkdir(parents=True)
        (self.upper / self.photo).write_bytes(b"abc")
        with self.assertRaises(ValueError):
            self.audit()

    def test_pool_rejects_shadowed_derivatives_without_breaking_overlay(self):
        (self.upper / self.thumb).parent.mkdir(parents=True)
        (self.upper / self.thumb).write_bytes(b"abc")
        self.assertEqual(self.audit(), (2, 1))
        with directory(self.view) as fd, self.assertRaises(ValueError):
            self.helper.verify(self.lines, self.lower, self.upper, fd, pool=True)

    def test_pool_counts_real_free_space_on_both_filesystems(self):
        from types import SimpleNamespace

        def fs(unit, total, free):
            return SimpleNamespace(f_frsize=unit, f_blocks=total, f_bavail=free, f_flag=0)

        a = fs(4096, 122096385, 79993696)
        b = fs(131072, 3815512, 3815274)
        merged = fs(4096, 244192769, 202082464)
        self.helper.check_space(a, b, merged)
        for total, free in ((122096385, 79993696), (244192769, 122088768),
                            (244192769, 244192769), (244192770, 202082464)):
            with self.assertRaises(ValueError):
                self.helper.check_space(a, b, fs(4096, total, free))
        a.f_flag = os.ST_RDONLY
        with self.assertRaises(ValueError):
            self.helper.check_space(a, b, merged)

    def test_size_missing_view_and_empty_generated_file(self):
        for field in (self.photo, self.video, self.thumb):
            with self.subTest(field=field):
                (self.view / field).write_bytes(b"")
                with self.assertRaises(ValueError):
                    self.audit()
                (self.view / field).write_bytes(b"123")

    def test_failed_query_path_traversal_and_partial_inventory(self):
        for rows in ([], ["END\n"], self.lines[:-1], self.lines + ["END\n"],
                     [self.row("../other"), "END\n"], [self.row("/etc/passwd"), "END\n"],
                     [self.row(self.photo, "unexpected"), "END\n"]):
            self.lines = rows
            with self.assertRaises(ValueError):
                self.audit()

    def test_no_symlink_traversal(self):
        p = self.view / "library"
        p.rename(self.view / "outside")
        p.symlink_to(self.view / "outside")
        with self.assertRaises((ValueError, OSError)):
            self.audit()

    def test_prepare_only_copies_directory_structure(self):
        self.helper.mirror_dirs(self.lower, self.upper)
        self.assertTrue((self.upper / "library/one").is_dir())
        self.assertFalse((self.upper / self.photo).exists())
        self.assertEqual((self.upper / self.video).read_bytes(), b"123")
        (self.lower / "link").symlink_to(self.view)
        with self.assertRaises(ValueError):
            self.helper.mirror_dirs(self.lower, self.upper)

    def test_primary_inventory_uses_exact_hdd_directory(self):
        (self.lower / self.video).parent.mkdir(parents=True)
        (self.lower / self.video).write_bytes(b"123")
        with directory(self.lower) as fd:
            self.assertEqual(self.helper.verify(self.lines, self.lower, None, fd), (2, 1))
            for invalid in (self.lines[:-1], [self.row(self.video, size=4), "END\n"]):
                with self.assertRaises(ValueError):
                    self.helper.verify(invalid, self.lower, None, fd)
            (self.lower / self.thumb).unlink()
            with self.assertRaises(ValueError):
                self.helper.verify(self.lines, self.lower, None, fd)
        with directory(self.view) as fd, self.assertRaises(ValueError):
            self.helper.verify(self.lines, self.lower, None, fd)


class Hold(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        for name in ("config", "bin", "block", "run", "rootfs/admin/mnt/hdd", "rootfs/immich/usr/src/app/upload"):
            (self.root / name).mkdir(parents=True)
        self.mounts = self.root / "mounts"
        self.mounts.touch()
        self.events = self.root / "events"
        self.events.touch()
        for name in ("hdd.sh", "hdd-overlay.sh", "hdd-primary.sh", "hdd-pool.sh", "svc.sh"):
            if (NATIVE / name).is_file():
                (self.root / "bin" / name).write_text((NATIVE / name).read_text()
                    .replace("/data/vsmart-native", str(self.root))
                    .replace("/data/adb/magisk/busybox", str(self.root / "box"))
                    .replace("/system/bin/sh", "/bin/sh")
                    .replace("/proc/mounts", str(self.mounts))
                    .replace("/proc/self/mountinfo", str(self.root / "mountinfo"))
                    .replace("/dev/.vsmart-pool-", str(self.root / "run/.vsmart-pool-"))
                    .replace("/dev/block", str(self.root / "block"))
                    .replace("/sys/block", str(self.root / "sys/block"))
                    .replace("[ -b ", "[ -f "))
        (self.root / "box").write_text("""#!/bin/sh
case "$1" in
    flock) shift; exec flock "$@" ;;
    blkid|mount|umount|chroot|blockdev|setsid)
        echo "$*" >>events
        if [ "$1" = blkid ]; then echo 'UUID="A011B022C033D044"'; fi ;;
    *) exec busybox "$@" ;;
esac
""")
        (self.root / "box").chmod(0o700)
        self.device = self.root / "block/sda1"
        self.device.touch()
        self.flag = self.root / "config/hdd-internal-overlay"
        self.hold = self.root / "config/hdd-maintenance"
        self.layer = self.root / "immich-temporary"
        self.main = self.root / "rootfs/admin/mnt/hdd"
        self.upload = self.root / "rootfs/immich/usr/src/app/upload"

    def invoke(self, name, *args):
        return subprocess.run([shutil.which("busybox"), "sh", str(self.root / "bin" / name), *args],
                              cwd=self.root, text=True, timeout=4, capture_output=True)

    def held(self):
        result = self.invoke("hdd.sh", "status")
        self.assertFalse(result.stdout.startswith("mounted "))
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertNotEqual(self.invoke("svc.sh", "start", "immich").returncode, 0)
        self.assertNotRegex(self.events.read_text(), r"(?m)^(mount|umount|chroot|blockdev|setsid) ")

    def test_maintenance_prevents_probe_mount_and_direct_service_launch(self):
        self.hold.touch()
        self.assertEqual(self.invoke("hdd.sh", "status").stdout.strip(), "not mounted (maintenance)")
        self.held()
        self.assertEqual(self.events.read_text(), "")

    def test_incomplete_overlay_never_falls_back_to_writable_disk(self):
        self.flag.write_text("incomplete")
        self.held()
        self.flag.unlink()
        self.layer.mkdir()
        self.held()
        self.flag.symlink_to(self.root / "absent")
        self.held()

    def test_incomplete_pool_never_falls_back_to_direct_bind(self):
        for name in ("config/hdd-pool", "config/hdd-pool.staged", "run/hdd-pool.mount"):
            flag = self.root / name
            flag.touch()
            self.held()
            flag.unlink()
        self.assertEqual(self.events.read_text(), "")

    def test_ordinary_bind_mount_is_not_a_union(self):
        self.flag.touch()
        self.layer.mkdir()
        self.mounts.write_text(f"{self.device} {self.main} fuseblk rw 0 0\n"
                               f"{self.device} {self.upload} fuseblk rw 0 0\n")
        self.held()

    def pair(self):
        self.layer.mkdir(mode=0o700)
        for name in ("upper", "work"):
            (self.layer / name).mkdir()
        self.flag.write_text("a" * 32 + "\n")
        (self.root / "config/hdd-no-readahead").touch()
        marker = ".vsmart-internal-id"
        (self.layer / "upper" / marker).write_bytes(self.flag.read_bytes())
        (self.upload / marker).write_bytes(self.flag.read_bytes())
        lower = self.main / "VsmartPool/immich"
        for folder in ("library", "upload", "thumbs", "encoded-video", "profile", "backups"):
            for p in (self.upload, lower):
                (p / folder).mkdir(parents=True)
                (p / folder / ".immich").touch()
        self.dev = self.root / "sys/block/sda"
        for path, value in {
            "size": "976773168", "sda1/start": "2048", "sda1/size": "976771087",
            "device/state": "running", "device/ioerr_cnt": "0x0", "ro": "1", "sda1/ro": "1",
            "queue/read_ahead_kb": "0",
        }.items():
            p = self.dev / path
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(value + "\n")
        (self.root / "block/sda").touch()
        self.mounts.write_text(
            f"{self.device} {self.main} fuseblk ro,noatime 0 0\n"
            f"vsmart-immich {self.upload} overlay rw,seclabel,lowerdir={lower},"
            f"upperdir={self.layer}/upper,workdir={self.layer}/work 0 0\n")
        (self.root / "mountinfo").write_text(
            f"53 20 8:1 / {self.main} ro\n54 20 0:51 / {self.upload} rw\n")
        boot = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
        (self.root / "run/hdd-overlay.mount").write_text(f"{boot} {self.dev} 53 54\n")
        # The test runner owns this private temporary directory.
        helper = self.root / "bin/hdd-overlay.sh"
        helper.write_text(helper.read_text().replace("= 0:700", f"= {os.getuid()}:700"))

    def test_correct_pair_requires_no_disk_probe(self):
        self.pair()
        result = self.invoke("hdd.sh", "status")
        self.assertEqual(result.stdout.strip(), f"mounted {self.device}", result.stderr)
        self.assertEqual(self.invoke("hdd.sh", "mode").stdout.strip(), "internal")
        self.assertEqual(self.events.read_text(), "")

    def test_wrong_layers_nested_mounts_and_write_enabled_disk(self):
        self.pair()
        rows = self.mounts.read_text()
        for wrong in (rows.replace("fuseblk ro", "fuseblk rw"), rows.replace("overlay rw", "overlay ro"),
                      rows.replace("upperdir=", "upperdir=/wrong"), rows.replace("lowerdir=", "lowerdir=/wrong"),
                      rows.replace("workdir=", "workdir=/wrong"), rows.replace("overlay ", "fuseblk "),
                      rows + rows, rows + f"tmpfs {self.upload}/library tmpfs rw 0 0\n",
                      rows.splitlines()[0] + "\n", rows.splitlines()[1] + "\n"):
            self.mounts.write_text(wrong)
            self.held()

    def test_stale_receipt_dirty_link_missing_marker_and_identity(self):
        self.pair()
        for p, value in (
            (self.flag, "b" * 32 + "\n"),
            (self.dev / "device/ioerr_cnt", "0x1"),
            (self.dev / "queue/read_ahead_kb", "128"),
            (self.dev / "ro", "0"),
            (self.dev / "sda1/ro", "0"),
            (self.root / "run/hdd-overlay.mount", "old"),
            (self.upload / ".vsmart-internal-id", "other"),
        ):
            old = p.read_bytes()
            p.write_text(value)
            with self.subTest(path=p):
                self.held()
            p.write_bytes(old)
        (self.upload / "library/.immich").unlink()
        self.held()

    def fresh(self):
        self.pair()
        self.rows = self.mounts.read_text()
        self.mounts.write_text("")
        (self.root / "run/hdd-overlay.mount").unlink()
        # Move the simulated media aside until the fake tools mount it.
        self.main.rename(self.root / "disk-root")
        self.upload.rename(self.root / "union-root")
        self.main.mkdir()
        self.upload.mkdir()
        (self.root / "role").write_text("host\n")
        self.dev.joinpath("ro").write_text("0")
        self.dev.joinpath("sda1/ro").write_text("0")
        self.dev.joinpath("queue/read_ahead_kb").write_text("128\n")
        lower, view = self.rows.splitlines()
        (self.root / "pair").write_text(self.rows)
        overlay = self.root / "bin/hdd-overlay.sh"
        overlay.write_text(overlay.read_text().replace(
            "/sys/class/dual_role_usb/dual-role-type_c_port0/data_role", str(self.root / "role")))
        (self.root / "bin/boot-power.sh").write_text('test ! -e no-power\n')
        (self.root / "bin/svc.sh").write_text("""
case "$1" in
    status) if [ -e live ]; then echo "immich running"; else echo "immich stopped"; fi ;;
    run) [ "$2" = "admin-prep" ] ;;
    *) exit 1 ;;
esac
""")
        box = self.root / "box"
        box.write_text(f"""#!/bin/sh
case "$1" in
    flock) shift; exec flock "$@" ;;
    blkid) echo 'UUID="A011B022C033D044"' ;;
    blockdev)
        [ "$2" = --setro ] || exit 4
        echo "lock $3" >>events
        if [ "$3" = "{self.device}" ]; then echo 1 >sys/block/sda/sda1/ro
        else echo 1 >sys/block/sda/ro; fi ;;
    chroot)
        [ "$(cat sys/block/sda/ro)" = 1 ] && [ "$(cat sys/block/sda/sda1/ro)" = 1 ] || exit 4
        [ "$(cat sys/block/sda/queue/read_ahead_kb)" = 0 ] || exit 4
        case "$3" in
            */ntfs-3g.probe) [ "$4" = --readonly ] && [ ! -e probe-error ] ;;
            */ntfs-3g)
                [ "$7" = ro,noatime,norecover,uid=0,gid=0 ] || exit 4
                echo ntfs >>events
                echo '{lower}' >>mounts
                cp -a disk-root/. "{self.main}" ;;
            *) exit 4 ;;
        esac ;;
    mount)
        [ "$2" = -t ] && [ "$3" = overlay ] && [ "$6" = vsmart-immich ] || exit 5
        [ ! -e overlay-error ] || exit 5
        echo overlay >>events
        echo '{view}' >>mounts
        cp -a union-root/. "{self.upload}" ;;
    sync) [ "$2" = -f ] && [ "$3" = "{self.layer}/upper" ] || exit 6
        echo sync-internal >>events ;;
    umount) echo "unmount $2" >>events
        if [ "$2" = "{self.upload}" ] && [ -e busy ]; then exit 6; fi ;;
    *) exec busybox "$@" ;;
esac
""")

    def test_combined_mount_lock_lifetime(self):
        self.fresh()
        check_mount_lock(self)

    def test_fresh_read_only_mount_and_reverse_shutdown_order(self):
        self.fresh()
        result = self.invoke("hdd.sh", "mount")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.invoke("hdd.sh", "mode").stdout.strip(), "internal")
        self.assertEqual(self.invoke("hdd.sh", "mount").stdout.strip(), "already mounted")
        self.assertEqual(self.invoke("hdd.sh", "umount").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines(), [
            f"lock {self.device}", f"lock {self.root}/block/sda", "ntfs", "overlay",
            "sync-internal", f"unmount {self.upload}", f"unmount {self.main}"])

    def test_partial_mount_cannot_be_covered_or_retried_as_writable(self):
        self.fresh()
        (self.root / "overlay-error").touch()
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertEqual(self.mounts.read_text(), self.rows.splitlines()[0] + "\n")
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertNotEqual(self.invoke("hdd.sh", "mode").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines().count("ntfs"), 1)

    def test_power_service_and_ntfs_probe_interlocks(self):
        self.fresh()
        for name in ["no-power", "live", "probe-error"]:
            flag = self.root / name
            flag.touch()
            self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
            self.assertFalse(self.mounts.read_text())
            flag.unlink()
        (self.root / "role").write_text("device\n")
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertFalse(self.mounts.read_text())

    def test_busy_view_or_running_service_never_unmounts_hdd(self):
        self.fresh()
        self.assertEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.hold.touch()
        for name in ("live", "busy"):
            flag = self.root / name
            flag.touch()
            self.assertNotEqual(self.invoke("hdd.sh", "umount").returncode, 0)
            self.assertNotIn(f"unmount {self.main}", self.events.read_text())
            flag.unlink()


class Primary(unittest.TestCase):
    """Use mountinfo and an emulated NTFS device. No real mounts."""

    pair = Hold.pair
    invoke = Hold.invoke
    held = Hold.held

    def setUp(self):
        Hold.setUp(self)
        self.pair()
        self.original = self.root / "config/hdd-primary"
        self.flag.rename(self.original)
        self.original.chmod(0o600)
        self.marker = self.main / "VsmartPool/.immich-primary"
        self.marker.write_bytes(self.original.read_bytes())
        self.info = self.root / "mountinfo"
        self.info.write_text(
            f"81 20 8:1 / {self.main} rw,noatime shared:50 - fuseblk {self.device} rw\n"
            f"82 20 8:1 /VsmartPool/immich {self.upload} rw,noatime - fuseblk {self.device} rw\n")
        self.mounts.write_text(f"{self.device} {self.main} fuseblk rw,noatime 0 0\n"
                               f"{self.device} {self.upload} fuseblk rw,noatime 0 0\n")
        for p in ("ro", "sda1/ro"):
            (self.dev / p).write_text("0\n")
        (self.dev / "inflight").write_text("0 0\n")
        (self.dev / "sda1/dev").write_text("8:1\n")
        (self.dev.parent / "devnum").write_text("8\n")
        self.receipt = self.root / "run/hdd-primary.mount"
        boot = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
        self.receipt.write_text(f"{boot} {self.dev} 8 81 82\n")
        self.power = self.root / "bin/boot-power.sh"
        self.power.write_text('test ! -e no-power\n')
        (self.root / "role").write_text("host\n")
        for name in ("hdd-primary.sh", "hdd-overlay.sh"):
            p = self.root / "bin" / name
            if p.is_file():
                p.write_text(p.read_text()
                    .replace("/sys/class/dual_role_usb/dual-role-type_c_port0/data_role", str(self.root / "role"))
                    .replace("= 0:600", f"= {os.getuid()}:600"))

    def test_valid_primary_does_not_read_the_inactive_layer(self):
        self.layer.rename(self.root / "retained")
        self.assertEqual(self.invoke("hdd.sh", "mode").stdout.strip(), "hdd")
        self.assertEqual(self.invoke("hdd.sh", "status").stdout.strip(), f"mounted {self.device}")
        self.assertEqual(self.invoke("hdd.sh", "mount").stdout.strip(), "already mounted")
        self.assertEqual(self.events.read_text(), "")

    def test_mismatched_view_never_starts_immich(self):
        good = self.info.read_text()
        for bad in (good + good, good.replace("/VsmartPool/immich", "/somewhere"),
                    good.replace("rw,", "ro,"), good.replace("8:1 /V", "8:2 /V"),
                    good.replace("82 20", "83 20"), good.replace("fuseblk", "overlay"),
                    good.replace("rw\n", "ro\n"), good.splitlines()[0] + "\n",
                    good + f"99 82 0:11 / {self.upload}/library rw - tmpfs tmpfs rw\n"):
            with self.subTest(row=bad):
                self.info.write_text(bad)
                self.held()

    def test_failed_link_or_conflicting_enrollment_blocks_writes(self):
        for path, val in ((self.dev / "device/ioerr_cnt", "0x1"),
                          (self.dev / "ro", "1"), (self.dev / "sda1/ro", "1"),
                          (self.dev / "queue/read_ahead_kb", "32"),
                          (self.dev / "sda1/dev", "8:2"),
                          (self.dev.parent / "devnum", "9"), (self.receipt, "old"),
                          (self.marker, "b" * 32 + "\n"), (self.original, "truncated")):
            with self.subTest(path=path):
                original = path.read_text()
                path.write_text(val)
                self.held()
                path.write_text(original)
        self.flag.write_bytes(self.original.read_bytes())
        self.held()

    def test_stop_before_unmount(self):
        (self.root / "bin/svc.sh").write_text('echo "immich running"\n')
        self.assertNotEqual(self.invoke("hdd.sh", "umount").returncode, 0)
        self.assertFalse(self.events.read_text())

    def cold(self):
        # Model the two independent ntfs-3g mounts and a directory bind.
        volume_id = (self.root / "bin/hdd.sh").read_text().split("\nUUID=", 1)[1].splitlines()[0]
        self.info.write_text("")
        self.mounts.write_text("")
        self.receipt.unlink()
        self.main.rename(self.root / "volume")
        self.main.mkdir()
        self.upload.rename(self.root / "old-view")
        self.upload.mkdir()
        (self.dev / "queue/read_ahead_kb").write_text("128\n")
        (self.root / "bin/svc.sh").write_text("""
case "$1" in
    status) if [ -e live ]; then echo "immich running"; else echo "immich stopped"; fi ;;
    run) [ "$2" = "admin-prep" ] ;;
    *) exit 1 ;;
esac
""")
        (self.root / "box").write_text(f"""#!/bin/sh
set -e
case "$1" in
    flock) shift; exec flock "$@" ;;
    blkid) echo 'UUID="{volume_id}"' ;;
    blockdev) echo unexpected >>events; exit 1 ;;
    chroot)
        [ "$(cat sys/block/sda/queue/read_ahead_kb)" = 0 ]
        case "$3" in
            */ntfsinfo)
                [ "$4" = -m ] && [ "$5" = "{self.device}" ] || exit 1
                if [ -e flags ]; then cat flags; else echo 'Volume Flags: 0x0000'; fi
                [ ! -e fail-info ] ;;
            */ntfs-3g.probe)
                echo "$4" >>events
                [ ! -e "fail$4" ] ;;
            */ntfs-3g)
                case "$7" in
                    ro,noatime,norecover,uid=0,gid=0) mode=ro ;;
                    rw,noatime,norecover,uid=0,gid=0,windows_names) mode=rw ;;
                    *) exit 1 ;;
                esac
                echo "$mode" >>events
                rmdir "{self.main}"
                mv volume "{self.main}"
                echo "81 20 8:1 / {self.main} $mode,noatime - fuseblk {self.device} $mode" >mountinfo ;;
            *) exit 1 ;;
        esac ;;
    mount)
        [ "$2" = -o ] && [ "$3" = bind ] && [ "$4" = "{self.main}/VsmartPool/immich" ] && [ "$5" = "{self.upload}" ] || exit 2
        echo bind >>events
        [ ! -e fail-bind ]
        cp -a "$4/." "$5"
        echo "82 20 8:1 /VsmartPool/immich {self.upload} rw,noatime - fuseblk {self.device} rw" >>mountinfo ;;
    sync)
        [ "$2" = -f ] && [ "$3" = "{self.upload}" ] || exit 3
        echo flush >>events
        [ ! -e fail-sync ] ;;
    umount)
        if [ "$2" = "{self.main}" ]; then
            echo detach >>events
            mv "{self.main}" volume
            mkdir "{self.main}"
            : >mountinfo
            if [ -e reconnect ]; then echo 9 >sys/block/devnum; fi
        elif [ "$2" = "{self.upload}" ]; then
            echo unbind >>events
            [ ! -e busy ]
            sed -i '/^82 /d' mountinfo
        else exit 4; fi ;;
    *) exec busybox "$@" ;;
esac
""")

    def test_primary_mount_lock_lifetime(self):
        self.cold()
        check_mount_lock(self)

    def test_cold_mount_verifies_before_writing_and_unmount_flushes(self):
        self.cold()
        result = self.invoke("hdd.sh", "mount")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.invoke("hdd.sh", "mode").stdout.strip(), "hdd")
        self.assertEqual(self.invoke("hdd.sh", "umount").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines(), [
            "--readonly", "ro", "detach", "--readwrite", "rw", "bind", "flush", "unbind", "detach"])

    def test_cold_mount_does_not_enable_a_locked_or_unpowered_disk(self):
        self.cold()
        for name in ("no-power", "live", "config/hdd-maintenance"):
            p = self.root / name
            p.touch()
            self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
            p.unlink()
        (self.dev / "sda1/ro").write_text("1\n")
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertFalse(self.events.read_text())

    def test_cold_wrong_disk_never_mounted_writable(self):
        self.cold()
        (self.root / "volume/VsmartPool/.immich-primary").write_text("b" * 32 + "\n")
        for _ in range(2):
            self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines(), ["--readonly", "ro"])

    def test_dirty_unknown_or_ambiguous_volume_does_not_get_a_writer(self):
        self.cold()
        for flags in ("Volume Flags: 0x0001", "", "Volume Flags: 0x0000\nVolume Flags: 0x0000"):
            (self.root / "flags").write_text(flags + "\n")
            self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
            self.assertNotIn("--readwrite", self.events.read_text())
            self.assertFalse(self.info.read_text())
        (self.root / "flags").unlink()
        (self.root / "fail-info").touch()
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertNotIn("--readwrite", self.events.read_text())

    def test_changed_enumeration_between_mounts_stays_detached(self):
        self.cold()
        (self.root / "reconnect").touch()
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines(), ["--readonly", "ro", "detach"])

    def test_failed_probe_or_bind_never_retries_over_partial_mount(self):
        self.cold()
        flag = self.root / "fail--readwrite"
        flag.touch()
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertFalse(self.info.read_text())
        flag.unlink()
        (self.root / "fail-bind").touch()
        for _ in range(2):
            self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
            self.assertFalse(self.invoke("hdd.sh", "mode").stdout)
        self.assertEqual(self.events.read_text().splitlines().count("rw"), 1)
        self.assertFalse(self.receipt.exists())

    def test_failed_flush_or_busy_bind_never_detaches_drive(self):
        self.cold()
        self.assertEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.events.write_text("")
        for name in ("fail-sync", "busy"):
            p = self.root / name
            p.touch()
            self.assertNotEqual(self.invoke("hdd.sh", "umount").returncode, 0)
            p.unlink()
        self.assertEqual(self.events.read_text().splitlines(), ["flush", "flush", "unbind"])


class Pool(unittest.TestCase):
    """Use the primary fixture and a second USB identity with separate receipts."""

    pair = Hold.pair
    invoke = Hold.invoke
    held = Hold.held

    def setUp(self):
        Primary.setUp(self)
        self.first = self.main.parent / "first"
        self.extra = self.main.parent / "extra"
        self.merged = self.main.parent / "merged"
        shutil.copytree(self.upload, self.first)
        shutil.copytree(self.upload, self.merged)
        self.config = self.root / "config/hdd-pool"
        self.config.write_text("b" * 32 + "\n")
        self.config.chmod(0o600)
        (self.extra / "VsmartPool/immich").mkdir(parents=True)
        self.second_marker = self.extra / "VsmartPool/.immich-secondary"
        self.second_marker.write_bytes(self.config.read_bytes())
        self.second = self.root / "block/sdb1"
        self.second.write_bytes(bytes(512))
        (self.root / "block/sdb").touch()
        self.other = self.root / "sys/usb2/sdb"
        (self.dev / "stat").write_text("7 0 80 12 11 0 64 24 0 3 8\n")
        shutil.copytree(self.dev, self.other)
        for disk in (self.dev, self.other):
            (disk / "queue/max_sectors_kb").write_text("4\n")
            (disk / "queue/max_hw_sectors_kb").write_text("120\n")
            (disk / "queue/nr_requests").write_text("4\n")
        (self.other / "sda1").rename(self.other / "sdb1")
        (self.other / "sdb1/dev").write_text("8:17\n")
        (self.other / "sdb1/size").write_text("976771120\n")
        (self.other.parent / "devnum").write_text("19\n")
        (self.dev.parent / "sdb").symlink_to(self.other)
        self.info.write_text(self.info.read_text().replace(str(self.upload), str(self.first)) +
            f"83 20 8:17 / {self.extra} rw,nosuid,nodev - fuseblk {self.second} rw\n"
            f"84 20 0:45 / {self.merged} rw,nosuid,nodev,noexec - fuse.mergerfs vsmart-immich rw\n"
            f"85 20 0:45 / {self.upload} rw,nosuid,nodev,noexec - fuse.mergerfs vsmart-immich rw\n")
        self.pool_receipt = self.root / "run/hdd-pool.mount"
        self.pool_receipt.write_text(f"{self.receipt.read_text().strip()} {self.other} 19 83 84 85 0:45\n")
        script = self.root / "bin/hdd-pool.sh"
        if script.exists():
            script.write_text(script.read_text().replace("= 0:600", f"= {os.getuid()}:600"))

    def test_exact_pair_can_be_reused_without_block_device_reads(self):
        self.assertEqual(self.invoke("hdd.sh", "status").stdout.strip(), f"mounted {self.device}")
        self.assertEqual(self.invoke("hdd.sh", "mode").stdout.strip(), "pool")
        self.assertEqual(self.invoke("hdd.sh", "mount").stdout.strip(), "already mounted")
        self.assertFalse(self.events.read_text())

    def test_reversed_device_order_keeps_disk_roles(self):
        def reverse(text):
            for before, after in (("sda", "sdb"), ("8:17", "8:1")):
                text = text.replace(before, "PLACEHOLDER").replace(after, before).replace("PLACEHOLDER", after)
            return text

        for file in (self.info, self.receipt, self.pool_receipt):
            file.write_text(reverse(file.read_text()))
        for root, part, newpart, num in ((self.dev, "sda", "sdb", "8:17"), (self.other, "sdb", "sda", "8:1")):
            (root / (part + "1")).rename(root / (newpart + "1"))
            (root / (newpart + "1") / "dev").write_text(num + "\n")
        (self.dev.parent / "sdb").unlink()
        self.dev.rename(self.dev.parent / "sdb")
        self.other.rename(self.other.parent / "sda")
        self.dev.symlink_to(self.other.parent / "sda")
        self.assertEqual(self.invoke("hdd.sh", "mode").stdout.strip(), "pool")
        self.assertEqual(self.invoke("hdd.sh", "status").stdout.strip(), f"mounted {self.second}")

    def test_idle_read_is_direct_and_guarded(self):
        box = self.root / "box"
        box.write_text(box.read_text().replace('case "$1" in', '''case "$1" in
    dd) echo "$*" >>events; exit 0 ;;''', 1))
        def probe():
            return self.invoke("hdd.sh", "probe").returncode
        cmds = [f"dd if={d} of=/dev/null bs=4096 count=1 skip={n} iflag=direct"
                for d, n in ((self.device, 7168), (self.second, 8192))]
        self.assertEqual(probe(), 0)
        self.assertFalse(self.events.read_text())
        (self.other / "stat").write_text("8 0 88 12 11 0 64 24 0 3 8\n")
        self.assertEqual(probe(), 0)
        self.assertEqual(self.events.read_text().splitlines(), cmds[:1])
        self.events.write_text("")
        self.assertEqual(probe(), 0)
        self.assertEqual(self.events.read_text().splitlines(), cmds)
        self.events.write_text("")
        (self.dev / "stat").write_text("7 0 80 12 11 0 64 24 1 3 8\n")
        self.assertEqual(probe(), 0)
        self.assertEqual(self.events.read_text().splitlines(), cmds[1:])
        self.events.write_text("")
        for inhibit in (self.hold, self.root / "no-power"):
            inhibit.touch()
            self.assertNotEqual(probe(), 0)
            inhibit.unlink()
        with (self.root / "run/hdd-overlay.lock").open("a") as fd:
            fcntl.flock(fd, fcntl.LOCK_EX)
            self.assertNotEqual(probe(), 0)
        (self.other.parent / "devnum").write_text("22\n")
        self.assertNotEqual(probe(), 0)
        self.assertFalse(self.events.read_text())

    def test_idle_read_does_not_mask_the_next_idle_sample(self):
        box = self.root / "box"
        box.write_text(box.read_text().replace('case "$1" in', '''case "$1" in
    dd)
        echo "$*" >>events
        # Account for the single read in the same way as the block layer.
        disk=${2##*/}
        sed -i -e 's/^8 /9 /' -e 's/^7 /8 /' "sys/block/${disk%1}/stat"
        exit 0 ;;''', 1))
        for _ in range(3):
            self.assertEqual(self.invoke("hdd.sh", "probe").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines(), [
            f"dd if={d} of=/dev/null bs=4096 count=1 skip={n} iflag=direct"
            for n in (7168, 8192) for d in (self.device, self.second)])

    def test_failed_idle_read_blocks_the_same_pair(self):
        box = self.root / "box"
        box.write_text(box.read_text().replace('case "$1" in', '''case "$1" in
    dd) echo "failed" >>events; exit 1 ;;''', 1))
        self.assertEqual(self.invoke("hdd.sh", "probe").returncode, 0)
        self.assertNotEqual(self.invoke("hdd.sh", "probe").returncode, 0)
        self.held()
        self.assertEqual(self.events.read_text().splitlines(), ["failed"])

    def test_partial_or_wrong_union_cannot_start(self):
        good = self.info.read_text()
        for bad in (good + good, good.replace("8:17", "8:1"), good.replace("0:45", "0:55"),
                    good.replace("84 20", "99 20"), good.replace("fuse.mergerfs", "fuseblk"),
                    good.replace("vsmart-immich", "unrelated"), good.replace("rw,nosuid", "ro,nosuid"),
                    good.replace("85 20 0:45 / ", "85 20 0:45 /library "),
                    good + f"90 85 0:67 / {self.upload}/upload rw - tmpfs none rw\n",
                    *("".join(row for row in good.splitlines(True) if not row.startswith(f"{i} "))
                      for i in range(81, 86))):
            with self.subTest(row=bad):
                self.info.write_text(bad)
                self.held()

    def test_status_detects_stalled_member_even_when_scsi_still_says_running(self):
        for drive, name in ((self.dev, "sda"), (self.other, "sdb")):
            with self.subTest(drive=name):
                stat = drive / "stat"
                idle = stat.read_text()
                stat.write_text("7 0 80 12 11 0 64 24 1 3 8\n")
                def status():
                    return self.invoke("hdd.sh", "status").stdout.startswith("mounted ")

                self.assertTrue(status())
                tick = self.root / "run" / f"hdd-pool.{name}.io"
                since, *rest = tick.read_text().split()
                tick.write_text(f"{int(since) - 120} {' '.join(rest)}\n")
                stat.write_text("7 0 80 12 11 0 64 24 5 5 1315\n")
                self.assertFalse(status())
                stat.write_text("8 0 88 23 11 0 64 24 1 9 2034\n")
                self.assertFalse(status())
                stat.write_text(idle)
                self.assertFalse(status())
                failed = self.root / "run/hdd-pool.mount.failed"
                self.assertEqual(failed.read_text(), self.pool_receipt.read_text())
                failed.unlink()
                self.assertTrue(status())
                self.assertFalse(tick.exists())

    def test_latched_fault_allows_only_a_quiescent_verified_detach(self):
        self.cold()
        self.assertEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        failed = self.root / "run/hdd-pool.mount.failed"
        failed.write_text(self.pool_receipt.read_text())
        self.assertNotEqual(self.invoke("hdd.sh", "mode").returncode, 0)
        self.hold.touch()
        stat = self.other / "stat"
        idle = stat.read_text()
        stat.write_text("7 0 80 12 11 0 64 24 1 9 2034\n")
        self.assertNotEqual(self.invoke("hdd.sh", "umount").returncode, 0)
        stat.write_text(idle)
        self.assertEqual(self.invoke("hdd.sh", "umount").returncode, 0)
        self.assertFalse(self.info.read_text())
        self.assertTrue(failed.exists())

    def test_second_bridge_reuse_and_missing_configuration_cannot_start(self):
        for path, value in ((self.other / "device/ioerr_cnt", "0x1"),
                            (self.dev / "queue/max_sectors_kb", "120"),
                            (self.other / "queue/max_sectors_kb", "120"),
                            (self.dev / "queue/nr_requests", "128"),
                            (self.other / "queue/nr_requests", "128"),
                            (self.other / "queue/read_ahead_kb", "128"),
                            (self.other / "device/state", "blocked"), (self.other / "ro", "1"),
                            (self.other / "sdb1/size", "976771087"), (self.other / "sdb1/dev", "8:1"),
                            (self.other.parent / "devnum", "20"), (self.dev.parent / "devnum", "3"),
                            (self.pool_receipt, "stale"), (self.receipt, "stale")):
            with self.subTest(file=path):
                old = path.read_bytes()
                path.write_text(value)
                self.held()
                path.write_bytes(old)
        self.config.unlink()
        self.held()

    def test_wrong_markers_fail_before_inventory_even_with_matching_mounts(self):
        for marker in (self.marker, self.second_marker, self.upload / "library/.immich"):
            value = marker.read_bytes()
            marker.unlink()
            self.assertNotEqual(self.invoke("hdd.sh", "check").returncode, 0)
            marker.write_bytes(value)
        self.assertEqual(self.events.read_text(), "")

    def test_unmount_refuses_while_running_or_sync_fails(self):
        service = self.root / "bin/svc.sh"
        service.write_text("echo 'immich running'\n")
        self.assertNotEqual(self.invoke("hdd.sh", "umount").returncode, 0)
        self.assertFalse(self.events.read_text())
        service.write_text("echo 'immich stopped'\n")
        box = self.root / "box"
        box.write_text(box.read_text().replace('case "$1" in',
            'case "$1" in\n    sync) echo flush >>events; exit 1 ;;'))
        self.assertNotEqual(self.invoke("hdd.sh", "umount").returncode, 0)
        self.assertEqual(self.events.read_text(), "flush\n")

    def cold(self):
        Primary.cold(self)
        for disk in (self.dev, self.other):
            (disk / "queue/nr_requests").write_text("128\n")
        (self.dev / "queue/max_sectors_kb").write_text("120\n")
        (self.other / "queue/read_ahead_kb").write_text("128\n")
        (self.other / "queue/max_sectors_kb").write_text("120\n")
        self.pool_receipt.unlink()
        self.extra.rename(self.root / "second")
        self.first.rename(self.root / "old-first")
        self.merged.rename(self.root / "old-merged")
        for path in (self.first, self.merged, self.extra):
            path.mkdir()
        box = self.root / "box"
        old = box.read_text().replace(str(self.upload), str(self.first))
        second_id = (NATIVE / "hdd-pool.sh").read_text().split("SECOND_UUID=", 1)[1].splitlines()[0]
        digest = (NATIVE / "hdd-pool.sh").read_text().split("MERGERFS_SHA=", 1)[1].splitlines()[0]
        box.write_text(old.replace('case "$1" in', f"""
case "$1" in
    sha256sum) echo '{digest}  mergerfs'; exit ;;
    blkid)
        if [ "$2" = "{self.second}" ]; then
            [ ! -e wrong-id ] || exit 2
            echo 'UUID="{second_id}" TYPE="exfat"'; exit
        fi ;;
    chroot)
        case "$3" in
            */ntfsresize)
                [ "$4 $5 $6 $7" = "--info --no-action --no-progress-bar {self.device}" ]
                for drive in sda sdb; do
                    [ "$(cat sys/block/$drive/queue/read_ahead_kb)" = 0 ] || exit 31
                    [ "$(cat sys/block/$drive/queue/max_sectors_kb)" = 4 ] || exit 32
                    [ "$(cat sys/block/$drive/queue/nr_requests)" = 4 ] || exit 33
                done
                echo scan-primary >>events; [ ! -e dirty-primary ]; exit ;;
            */fsck.exfat)
                [ "$4 $5" = "-n {self.second}" ]
                echo scan-secondary >>events; [ ! -e dirty-secondary ]; exit ;;
            */python3)
                [ "$4 $5 $6" = "-IB /native/bin/exfat-verify.py {self.second}" ] || exit 42
                echo check-bitmap >>events; [ ! -e orphan ]; exit ;;
            */mount.exfat-fuse)
                [ "$6 $7" = "{self.second} /mnt/extra" ]
                case "$5" in
                    ro,*) mode=ro ;;
                    rw,*) mode=rw ;;
                    *) exit 1 ;;
                esac
                rmdir "{self.extra}"
                mv second "{self.extra}"
                echo secondary-$mode >>events
                echo "83 20 8:17 / {self.extra} $mode,nosuid,nodev - fuseblk {self.second} $mode" >>mountinfo
                exit ;;
            */mergerfs)
                [ "$6 $7" = "/mnt/first=RW:/mnt/extra/VsmartPool/immich=RW /mnt/merged" ]
                case ",$5," in *,category.create=mfs,*) ;; *) exit 1 ;; esac
                echo combine >>events; [ ! -e fail-combine ]
                cp -a "{self.first}/." "{self.merged}"
                echo "84 20 0:45 / {self.merged} rw,nosuid,nodev,noexec - fuse.mergerfs vsmart-immich rw" >>mountinfo
                exit ;;
        esac ;;
    mount)
        if [ "$4" = "{self.merged}" ]; then
            [ "$5" = "{self.upload}" ]
            cp -a "$4/." "$5"
            echo publish >>events
            echo "85 20 0:45 / {self.upload} rw,nosuid,nodev,noexec - fuse.mergerfs vsmart-immich rw" >>mountinfo
            exit
        fi ;;
    sync)
        echo "sync ${{3##*/}}" >>events; exit ;;
    umount)
        if [ "$2" = "{self.extra}" ]; then
            echo detach-secondary >>events
            mv "{self.extra}" second; mkdir "{self.extra}"
            sed -i '/^83 /d' mountinfo
            if [ -e switch ]; then echo 45 >sys/usb2/devnum; fi
            exit
        elif [ "$2" = "{self.merged}" ] || [ "$2" = "{self.upload}" ]; then
            echo "detach ${{2##*/}}" >>events
            sed -i "\\| $2 |d" mountinfo
            exit
        fi ;;
esac
case "$1" in"""))

    def test_cold_mount_and_clean_shutdown(self):
        self.cold()
        self.assertEqual(self.invoke("hdd.sh", "status").stdout.strip(), f"not mounted ({self.device})")
        result = self.invoke("hdd.sh", "mount")
        self.assertEqual(result.returncode, 0, result.stderr + self.events.read_text())
        for disk in (self.dev, self.other):
            self.assertEqual((disk / "queue/max_sectors_kb").read_text().strip(), "4")
            self.assertEqual((disk / "queue/read_ahead_kb").read_text().strip(), "0")
        self.assertEqual(self.invoke("hdd.sh", "mode").stdout.strip(), "pool")
        self.assertEqual(self.invoke("hdd.sh", "umount").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines(), [
            "scan-primary", "scan-secondary", "check-bitmap", "secondary-ro", "detach-secondary",
            "--readonly", "ro", "detach", "--readwrite", "rw", "bind",
            "secondary-rw", "combine", "publish", "sync upload", "sync extra", "sync hdd",
            "detach upload", "detach merged", "detach-secondary", "unbind", "detach"])
        self.assertFalse(self.info.read_text())

    def test_polling_unmounted_disks_never_queues_another_read(self):
        self.cold()
        box = self.root / "box"
        box.write_text(box.read_text().replace('case "$1" in', '''case "$1" in
    blkid) echo "unexpected probe" >>events; exit 1 ;;''', 1))
        result = self.invoke("hdd.sh", "status")
        self.assertEqual(result.stdout.strip(), f"not mounted ({self.device})")
        self.assertEqual(self.events.read_text(), "")
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertIn("unexpected probe", self.events.read_text())

    def test_wrong_or_dirty_member_never_gets_a_writer(self):
        self.cold()
        for reason in ("wrong-id", "dirty-primary", "dirty-secondary", "orphan", "no-power", "live", "switch"):
            with self.subTest(reason=reason):
                flag = self.root / reason
                flag.touch()
                self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
                self.assertFalse(self.info.read_text())
                self.assertNotIn("rw", self.events.read_text())
                flag.unlink()
                (self.root / "run/hdd-pool.mount.scan-failed").unlink(missing_ok=True)

    def test_failed_offline_check_is_not_replayed_every_poll(self):
        self.cold()
        (self.root / "dirty-secondary").touch()
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines(), ["scan-primary", "scan-secondary"])
        (self.root / "dirty-secondary").unlink()
        self.assertTrue(self.invoke("hdd.sh", "status").stdout.startswith("not mounted (inspect"))
        self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertEqual(self.events.read_text().splitlines(), ["scan-primary", "scan-secondary"])
        (self.other.parent / "devnum").write_text("20\n")
        self.assertEqual(self.invoke("hdd.sh", "mount").returncode, 0)
        self.assertEqual(self.events.read_text().count("scan-secondary"), 2)

    def test_clean_exfat_scan_does_not_override_dirty_boot_flags(self):
        self.cold()
        for flags in (b"\x02\0", b"\x04\0", b""):
            self.second.write_bytes(bytes(106) + flags)
            self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
            self.assertFalse(self.info.read_text())
            self.assertNotIn("rw", self.events.read_text())

    def test_failed_union_never_exposes_just_one_disk_or_stacks_mounts(self):
        self.cold()
        (self.root / "fail-combine").touch()
        for _ in range(2):
            self.assertNotEqual(self.invoke("hdd.sh", "mount").returncode, 0)
            self.assertFalse(self.invoke("hdd.sh", "status").stdout.startswith("mounted "))
        self.assertEqual(self.events.read_text().splitlines().count("combine"), 1)
        self.assertNotIn("publish", self.events.read_text())
