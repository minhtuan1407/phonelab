"""Small synthetic metadata for the second drive. No mount or live disk."""
import importlib.util
from pathlib import Path
import struct
import unittest


def entry(cluster, size, flags=3, directory=False):
    buf = bytearray(96)
    buf[0:2] = b"\x85\x02"
    buf[4] = 16 if directory else 32
    buf[32:36] = bytes((0xc0, flags, 0, 1))
    struct.pack_into("<Q", buf, 40, size)
    struct.pack_into("<IQ", buf, 52, cluster, size)
    buf[64:67] = b"\xc1\x00A"
    checksum = 0
    for b in buf[:2] + buf[4:]:
        checksum = (((checksum >> 1) | (checksum << 15)) + b) & 0xffff
    struct.pack_into("<H", buf, 2, checksum)
    return buf


class Allocations(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        path = Path(__file__).resolve().parents[1] / "native/exfat-verify.py"
        spec = importlib.util.spec_from_file_location("check_exfat", path)
        cls.helper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cls.helper)

    def setUp(self):
        self.disk = bytearray(16777216 + 12 * 131072)
        self.disk[3:11] = b"EXFAT   "
        struct.pack_into("<QQIIIIIIHHBBB", self.disk, 64, 2048, 976771120, 2048, 30720,
                         32768, 3815384, 7, 0x6b2251af, 0x100, 0, 9, 8, 1)
        self.disk[510:512] = b"\x55\xaa"
        self.disk[6144:6656] = self.disk[:512]
        for k, nxt in ((2, 3), (3, 4), (4, 5), (5, 0xffffffff), (6, 0xffffffff),
                       (7, 0xffffffff), (9, 11), (11, 0xffffffff)):
            struct.pack_into("<I", self.disk, 1048576 + k * 4, nxt)
        self.bitmap = 16777216
        self.disk[self.bitmap:self.bitmap+2] = b"\xff\x02"  # 2..9 and 11
        self.root = self.bitmap + 5 * 131072
        self.nested = self.root + 131072
        for i, kind, start, n in ((0, 0x81, 2, 476923), (32, 0x82, 6, 5836)):
            self.disk[self.root+i] = kind
            struct.pack_into("<IQ", self.disk, self.root+i+20, start, n)
        self.disk[self.root+64:self.root+160] = entry(8, 131072, directory=True)
        self.disk[self.nested:self.nested+96] = entry(9, 140000, 1)

    def check(self):
        def read_at(off, length):
            self.assertGreaterEqual(off, 0)
            self.assertLessEqual(length, 131072)
            self.assertLessEqual(off + length, self.nested + 131072)
            return bytes(self.disk[off:off+length])
        self.helper.verify(read_at)

    def test_fragmented_file_and_contiguous_directory(self):
        self.check()

    def test_orphan_in_unreferenced_bitmap_page(self):
        self.disk[self.bitmap+380000] |= 1
        with self.assertRaises(ValueError):
            self.check()

    def test_missing_cluster(self):
        self.disk[self.bitmap+1] = 0
        with self.assertRaises(ValueError):
            self.check()

    def test_shared_cluster(self):
        self.disk[self.nested+96:self.nested+192] = entry(11, 1)
        with self.assertRaises(ValueError):
            self.check()

    def test_bad_file_entry_checksum(self):
        self.disk[self.nested+67] = 9
        with self.assertRaises(ValueError):
            self.check()

    def test_deleted_entries_are_ignored(self):
        self.disk[self.nested+96:self.nested+192] = entry(11, 1)
        for i in (96, 128, 160):
            self.disk[self.nested+i] &= 0x7f
        self.check()

    def test_cycle_in_root_chain(self):
        struct.pack_into("<I", self.disk, 1048576 + 7 * 4, 7)
        with self.assertRaises(ValueError):
            self.check()

    def test_invalid_or_dirty_header_and_short_read(self):
        for offset in (80, 100, 106, 108, 110, 510):
            with self.subTest(offset=offset), self.assertRaises(ValueError):
                self.disk[offset] ^= 1
                try:
                    self.check()
                finally:
                    self.disk[offset] ^= 1
        with self.assertRaises(ValueError):
            self.helper.verify(lambda off, length: b"")
