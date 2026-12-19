"""Use sparse files and little fake directory trees. Never open real disks."""
import importlib.util
from pathlib import Path
import struct
import tempfile
import unittest
from unittest.mock import patch

CHECK = Path(__file__).resolve().parents[1] / "native" / "immich343-check.py"
PREFIX = "/usr/src/app/upload/"


def row(path, size=4):
    return f'{size}|{(PREFIX+path).encode().hex()}\n'


class Audit(unittest.TestCase):
    def setUp(self):
        self.assertTrue(CHECK.exists(), "no private pre-write catalog checker")
        spec = importlib.util.spec_from_file_location('audit', CHECK)
        self.audit = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.audit)
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.branches = [self.root / name for name in ("blue", "black")]
        for root in self.branches:
            for dirname in ("library", "upload"):
                (root / dirname).mkdir(parents=True)
        self.photo = self.branches[0] / "library/a"
        self.video = self.branches[1] / "upload/ảnh"
        self.photo.write_bytes(b"abcd")
        self.video.write_bytes(b"12345")
        self.records = [row("library/a"), row("upload/ảnh", 5), "END\n"]

    def test_valid_originals_on_different_branches_without_reading_contents(self):
        with patch("builtins.open", side_effect=AssertionError("opened file")), \
             patch("os.open", side_effect=AssertionError("opened file")):
            self.assertEqual(2, self.audit.inventory(self.records, self.branches))

    def test_incomplete_or_missing_or_duplicate_catalog(self):
        for rows in [[], ["END\n"], self.records[:-1], self.records + ["END\n"],
                     [row("library/no"), "END\n"], [row("library/a", 0), "END\n"],
                     [row("library/a", 3), "END\n"], [row("library/a")] * 2 + ["END\n"],
                     [row("library/../library/a"), "END\n"], [row("thumbs/a"), "END\n"],
                     ["4|2f6574632f706173737764\n", "END\n"]]:
            with self.subTest(rows=rows), self.assertRaises(ValueError):
                self.audit.inventory(rows, self.branches)

    def test_pending_exif_requires_nonempty_regular_file(self):
        rows = [row("library/a", -1), "END\n"]
        self.assertEqual(1, self.audit.inventory(rows, self.branches))
        self.photo.write_bytes(b"")
        with self.assertRaises(ValueError):
            self.audit.inventory(rows, self.branches)

    def test_hidden_copy_on_other_drive_blocks_start(self):
        (self.branches[1] / "library/a").write_bytes(b"other copy")
        with self.assertRaises(ValueError):
            self.audit.inventory(self.records, self.branches)

    def test_never_follow_a_directory_or_file_link(self):
        self.photo.unlink()
        self.photo.symlink_to(self.video)
        with self.assertRaises(ValueError):
            self.audit.inventory(self.records, self.branches)
        (self.branches[1] / "upload/b").symlink_to(self.branches[0])
        with self.assertRaises(ValueError):
            self.audit.inventory([row("upload/b/library/a"), "END\n"], self.branches)

    def test_identity_requires_exact_ntfs_serial_sector_and_cluster_geometry(self):
        sector = bytearray(512)
        sector[3:11] = b"NTFS    "
        struct.pack_into("<HB", sector, 11, 512, 8)
        struct.pack_into("<Q", sector, 72, 0xABCD01234567EF89)
        sector[-2:] = b"\x55\xaa"
        self.audit.identity(sector, "ABCD01234567EF89")
        with self.assertRaises(ValueError):
            self.audit.identity(sector, "1111111111111111")
        for index in (3, 11, 13, 72, 511):
            altered = sector.copy()
            altered[index] ^= 1
            with self.subTest(offset=index), self.assertRaises(ValueError):
                self.audit.identity(altered, "ABCD01234567EF89")
