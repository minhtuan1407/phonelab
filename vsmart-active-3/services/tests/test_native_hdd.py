"""Exercise the Android watcher helper without real devices or mounts."""
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "native/hdd.sh"


class DiskReconnect(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        (self.root / "bin").mkdir()
        (self.root / "block").mkdir()
        self.events = self.root / "events"
        self.events.touch()
        self.mounts = self.root / "mounts"
        self.disk = self.root / "block/sdb1"
        self.disk.write_text("A011B022C033D044")
        self.old = self.root / "block/sda1"
        self.admin = self.root / "rootfs/admin/mnt/hdd"
        self.upload = self.root / "rootfs/immich/usr/src/app/upload"
        self.helper = self.root / "hdd.sh"
        self.helper.write_text(SCRIPT.read_text()
            .replace("/dev/block", str(self.root / "block"))
            .replace("/sys/block", str(self.root / "sys/block"))
            .replace("/data/vsmart-native", str(self.root))
            .replace("/data/adb/magisk/busybox", str(self.root / "box"))
            .replace("/proc/mounts", str(self.mounts))
            .replace("[ -b ", "[ -f "))
        (self.root / "bin/svc.sh").write_text("""
case "$1" in
    status) echo "immich stopped" ;;
    *) echo "$*" >> events ;;
esac
""")
        box = self.root / "box"
        box.write_text("""#!/bin/sh
case "$1" in
    blkid) printf 'UUID="%s"\\n' "$(cat "$2")" ;;
    umount)
        echo "$*" >>events
        [ ! -f busy ] || exit 1
        awk -v m="$2" '$2!=m' mounts >next && mv next mounts ;;
    chroot) echo "mount $4" >>events ;;
    *) exec busybox "$@" ;;
esac
""")
        box.chmod(0o700)

    def mounted(self, main, bind=None):
        rows = [(main, self.admin), (bind, self.upload)]
        self.mounts.write_text("".join(f"{d} {p} fuseblk rw 0 0\n" for d, p in rows if d))

    def call(self, action, success=True):
        result = subprocess.run([shutil.which("busybox"), "sh", str(self.helper), action],
                                cwd=self.root, text=True, capture_output=True, timeout=5)
        self.assertEqual(result.returncode == 0, success, result.stderr + result.stdout)
        return result.stdout.strip()

    def test_quick_reconnect_stops_app_then_unmounts_both_old_paths(self):
        self.mounted(self.old, self.old)
        self.assertTrue(self.call("status").startswith("stale"))
        self.assertEqual(self.events.read_text(), "")
        self.call("mount")
        self.assertEqual(self.events.read_text().splitlines(), [
            "stop immich", f"umount {self.upload}", f"umount {self.admin}",
            "run admin-prep", f"mount {self.disk}"])

    def test_healthy_or_first_mount(self):
        for bind in (None, self.disk):
            self.mounted(self.disk, bind)
            self.assertEqual(self.call("status"), f"mounted {self.disk}")
            self.call("mount")
        self.assertEqual(self.events.read_text(), "")
        self.mounted(None)
        self.call("mount")
        self.assertEqual(self.events.read_text().splitlines(), ["run admin-prep", f"mount {self.disk}"])

    def test_busy_old_bind_cannot_be_covered_by_new_mount(self):
        self.mounted(self.old, self.old)
        (self.root / "busy").touch()
        self.call("mount", False)
        self.assertEqual(self.events.read_text().splitlines(), ["stop immich", f"umount {self.upload}"])

    def test_unexpected_bind_or_surviving_device_is_left_alone(self):
        self.mounted(self.disk, self.old)
        self.assertFalse(self.call("status").startswith("mounted"))
        self.call("mount", False)
        self.old.write_text("OTHER")
        self.mounted(self.old, self.old)
        self.call("mount", False)
        self.assertEqual(self.events.read_text(), "")

    def test_unrelated_volume_cannot_start_immich(self):
        self.disk.write_text("OTHER")
        self.mounted(None)
        self.call("mount", False)
        self.assertEqual(self.events.read_text(), "")
        self.assertEqual(self.call("status"), "not mounted (absent)")

    def model_disk(self):
        self.mounted(None)
        self.flag = self.root / "config/hdd-no-readahead"
        self.flag.parent.mkdir()
        self.dev = self.root / "sys/block/sdb"
        self.queue = self.dev / "queue"
        self.queue.mkdir(parents=True)
        (self.dev / "sdb1").mkdir()
        (self.dev / "sdb1/start").write_text("2048\n")
        (self.dev / "size").write_text("976773168\n")
        self.cap = self.queue / "max_sectors_kb"
        self.ahead = self.queue / "read_ahead_kb"
        self.cap.write_text("120\n")
        self.ahead.write_text("128\n")

    def limits(self):
        return self.cap.read_text().strip(), self.ahead.read_text().strip()

    def test_optional_read_ahead_change_only_on_a_fresh_mount(self):
        self.model_disk()
        self.call("mount")
        self.assertEqual(self.limits(), ("120", "128"))
        self.flag.touch()
        self.call("status")
        self.mounted(self.disk, self.disk)
        self.call("mount")
        self.assertEqual(self.limits(), ("120", "128"))
        self.mounted(None)
        self.call("mount")
        self.assertEqual(self.limits(), ("120", "0"))
        self.assertEqual(self.events.read_text().count(f"mount {self.disk}\n"), 2)

    def test_preserve_zero_read_ahead_and_leave_request_cap_alone(self):
        self.model_disk()
        self.flag.touch()
        self.cap.write_text("16\n")
        self.ahead.write_text("0\n")
        self.call("mount")
        self.assertEqual(self.limits(), ("16", "0"))

    def test_check_disk_identity_and_queue_before_tuning(self):
        self.model_disk()
        self.flag.touch()
        for path in (self.disk, self.dev / "size", self.dev / "sdb1/start", self.ahead):
            original = path.read_text()
            path.write_text("unexpected\n")
            with self.subTest(path=path):
                self.call("mount", False)
                self.assertEqual(self.events.read_text(), "")
                self.assertEqual(self.cap.read_text().strip(), "120")
                if path != self.ahead:
                    self.assertEqual(self.ahead.read_text().strip(), "128")
            path.write_text(original)

    def test_missing_queue_does_not_create_a_setting_or_mount(self):
        self.model_disk()
        self.flag.touch()
        self.ahead.unlink()
        self.call("mount", False)
        self.assertFalse(self.ahead.exists())
        self.assertEqual(self.events.read_text(), "")
