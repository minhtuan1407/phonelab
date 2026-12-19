import sys
import errno
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import storage_pool as pool


class StoragePoolTests(unittest.TestCase):
    def test_unresponsive_usb_probe_does_not_abort_other_disks(self):
        with patch.object(subprocess, "run", side_effect=subprocess.TimeoutExpired("blkid", 10)):
            self.assertIsNone(pool.probe("sdb1"))

    def test_stopping_without_mounts_never_reads_any_usb_drive(self):
        with tempfile.TemporaryDirectory() as folder, patch.object(pool, "BASE", Path(folder)), \
                patch.object(pool, "mount_table", return_value={}), \
                patch.object(pool, "usb_nodes", side_effect=AssertionError("Unexpected disk scan")):
            pool.apply("stop")

    def test_labels_cannot_supply_an_id_and_case_is_normalized(self):
        line = '/dev/sdc1: LABEL="old UUID=FFFF-0000 disk" UUID="abcd-1234" TYPE="exfat"'
        self.assertEqual(pool.signature(line), ("ABCD-1234", "exfat"))
        self.assertIsNone(pool.signature('/dev/sdc1: LABEL="UUID=FFFF-0000" TYPE="exfat"'))
        for bad in ("../../etc", "", "A*=RW", "aaaa::bbbb", "-1234"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                pool.volume_id(bad)

    def test_usb_candidates_exclude_internal_disks_and_whole_partitioned_disks(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            index = root / "block"
            index.mkdir()
            for name, parent, seq, parts in [
                ("vda", "virtio0", 1, []),
                ("sda", "usb1", 9, ["sda1", "sda2"]),
                ("sdb", "usb2", 15, []),
            ]:
                disk = root / parent / "block" / name
                disk.mkdir(parents=True)
                (disk / "diskseq").write_text(str(seq))
                (disk / "dev").write_text("8:16" if name == "sdb" else "8:0")
                (index / name).symlink_to(disk)
                for number, part in enumerate(parts, 1):
                    node = disk / part
                    node.mkdir()
                    (node / "partition").write_text(str(number))
                    (node / "dev").write_text(f"8:{number}")
            self.assertEqual(pool.usb_nodes(index), {
                "sda1": ("8:1", "9"), "sda2": ("8:2", "9"), "sdb": ("8:16", "15")
            })

    def test_duplicate_volume_ids_are_never_selected(self):
        devices = {
            "sda1": ("AAAA-1234", "exfat"), "sdb1": ("AAAA-1234", "exfat"),
            "sdc1": ("BBBB-1234", "ext4"), "sdd1": ("CCCC-1234", "crypto_LUKS")
        }
        self.assertEqual(pool.eligible(["AAAA-1234", "BBBB-1234", "CCCC-1234"], devices),
                         {"BBBB-1234": ("sdc1", "ext4")})

    def test_branch_order_and_no_members_use_only_read_only_fallback(self):
        self.assertEqual(pool.branch_value([]), f"{pool.VIEW}/empty=RO")
        self.assertEqual(pool.branch_value(["BBBB-1234", "AAAA-1234"]),
                         f"{pool.VIEW}/BBBB-1234/VsmartPool=RW:{pool.VIEW}/AAAA-1234/VsmartPool=RW")

    def test_member_does_not_adopt_unrelated_files_or_follow_symlinks(self):
        with tempfile.TemporaryDirectory() as temp, patch.object(pool, "VIEW", Path(temp)):
            root = Path(temp) / "AAAA-1234"
            root.mkdir()
            folder = root / "VsmartPool"
            folder.mkdir()
            (folder / "existing").write_text("existing")
            with self.assertRaises(RuntimeError):
                pool.member_data(root.name)
            self.assertEqual((folder / "existing").read_text(), "existing")
            (folder / "existing").unlink()
            folder.rmdir()
            folder.symlink_to(Path(temp))
            with self.assertRaises(RuntimeError):
                pool.member_data(root.name)
            folder.unlink()
            self.assertEqual(pool.member_data(root.name), folder)
            (folder / "existing").write_text("pooled")
            self.assertEqual(pool.member_data(root.name), folder)

    def test_mountinfo_returns_visible_layer_over_read_only_guard(self):
        data = ("13 1 0:5 /guard /run/mounts ro,nosuid - tmpfs tmpfs rw\n"
                "24 13 8:1 / /run/mounts/drive rw,nodev - exfat /dev/sda1 rw\n"
                "25 24 0:33 / /run/mounts/drive rw - fuse.mergerfs vsmart-pool rw\n")
        self.assertEqual(pool.mount_table(data)[Path("/run/mounts/drive")],
                         ("0:33", "fuse.mergerfs", "vsmart-pool", {"rw"}, {"rw"}, "/", "25"))
        self.assertIn("ro", pool.mount_table(data)[Path("/run/mounts")][3])

    def test_existing_marker_needs_a_successful_durable_write_on_each_new_attachment(self):
        with tempfile.TemporaryDirectory() as temp, patch.object(pool, "VIEW", Path(temp)):
            root = Path(temp) / "AAAA-1234"
            root.mkdir()
            folder = pool.member_data(root.name)
            with patch.object(os, "fsync", side_effect=OSError(errno.EIO, "flush failed")):
                with self.assertRaises(OSError):
                    pool.member_data(root.name)
            self.assertEqual(list(folder.iterdir()), [])

    def test_same_device_bind_cannot_replace_an_owned_mount(self):
        stamp = ["8:1", "12", "sda1", "56"]
        good = pool.Mount("8:1", "exfat", "/dev/sda1", {"rw"}, {"rw"}, "/", "56")
        self.assertTrue(pool.owned_mount(stamp, good))
        self.assertFalse(pool.owned_mount(stamp, good._replace(mount_id="59")))
        self.assertFalse(pool.owned_mount(stamp, good._replace(root="/other")))


if __name__ == "__main__":
    unittest.main()
