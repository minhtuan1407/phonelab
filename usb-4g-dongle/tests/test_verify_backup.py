"""Corrupt or incomplete images must not pass the firmware-backup gate."""

from pathlib import Path
import os
import struct
import tempfile
import unittest
import zlib

try:
    from tools.verify_backup import verify_pair
except ModuleNotFoundError as error:
    if error.name != 'tools.verify_backup':
        raise
    verify_pair = None


SECTOR = 512
TOTAL = 128


def fixture(*, overlap=False, outside=False):
    """Build a small GPT disk from explicit UEFI fields, not verifier helpers."""
    raw = bytearray(SECTOR * TOTAL)
    raw[510:512] = b'\x55\xaa'
    raw[450] = 0xee
    struct.pack_into('<II', raw, 454, 1, TOTAL - 1)
    entries = bytearray(SECTOR)
    for i, (name, start, end) in enumerate([
        ('boot', 8, 15), ('persist', 12 if overlap else 16, 140 if outside else 23)
    ]):
        pos = i * 128
        entries[pos:pos + 16] = bytes([i + 1]) * 16
        entries[pos + 16:pos + 32] = bytes([i + 3]) * 16
        struct.pack_into('<QQQ', entries, pos + 32, start, end, 0)
        encoded = name.encode('utf-16-le')
        entries[pos + 56:pos + 56 + len(encoded)] = encoded
    crc = zlib.crc32(entries)
    for current, alternate, array_lba in [(1, 127, 2), (127, 1, 126)]:
        header = bytearray(struct.pack('<8sIIIIQQQQ16sQIII', b'EFI PART', 0x10000, 92, 0, 0,
                                      current, alternate, 3, 125, b'D' * 16, array_lba, 4, 128, crc))
        struct.pack_into('<I', header, 16, zlib.crc32(header))
        raw[current * SECTOR:current * SECTOR + 92] = header
        raw[array_lba * SECTOR:(array_lba + 1) * SECTOR] = entries
    raw[8 * SECTOR:16 * SECTOR] = b'B' * (8 * SECTOR)
    raw[16 * SECTOR:24 * SECTOR] = b'P' * (8 * SECTOR)
    return raw


class BackupVerificationTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(verify_pair, 'Independent GPT and backup verification is not implemented')
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.a = Path(self.temp.name) / 'first.bin'
        self.b = Path(self.temp.name) / 'second.bin'
        self.a.write_bytes(fixture())
        self.b.write_bytes(fixture())

    def verify(self):
        return verify_pair(self.a, self.b, expected_bytes=65536, sector_size=512)

    def both(self, data):
        self.a.write_bytes(data)
        self.b.write_bytes(data)

    def test_valid_matching_images_report_real_partition_ranges(self):
        result = self.verify()
        self.assertTrue(result['verified'])
        self.assertEqual(result['bytes'], 65536)
        self.assertEqual([(p['name'], p['first_lba'], p['last_lba']) for p in result['partitions']],
                         [('boot', 8, 15), ('persist', 16, 23)])

    def test_primary_header_corruption_is_not_hidden_by_matching_files(self):
        raw = fixture();raw[512 + 24] ^= 1;self.both(raw)
        with self.assertRaisesRegex(ValueError, 'header.*CRC|CRC.*header'):
            self.verify()

    def test_backup_header_is_checked(self):
        raw = fixture();raw[127 * 512 + 24] ^= 1;self.both(raw)
        with self.assertRaisesRegex(ValueError, 'header.*CRC|CRC.*header'):
            self.verify()

    def test_partition_array_crc_is_checked(self):
        raw = fixture();raw[2 * 512 + 60] ^= 1;self.both(raw)
        with self.assertRaisesRegex(ValueError, 'array.*CRC|CRC.*array'):
            self.verify()

    def test_overlapping_partitions_are_rejected_even_with_valid_crcs(self):
        self.both(fixture(overlap=True))
        with self.assertRaisesRegex(ValueError, 'overlap'):
            self.verify()

    def test_partition_outside_usable_range_is_rejected(self):
        self.both(fixture(outside=True))
        with self.assertRaisesRegex(ValueError, 'range|bounds'):
            self.verify()

    def test_changed_partition_data_is_detected(self):
        raw = fixture();raw[9 * 512] ^= 1;self.b.write_bytes(raw)
        with self.assertRaisesRegex(ValueError, 'differ|match'):
            self.verify()

    def test_truncated_read_is_rejected(self):
        self.b.write_bytes(fixture()[:-512])
        with self.assertRaisesRegex(ValueError, 'size|length'):
            self.verify()

    def test_using_the_same_file_twice_is_not_independent_evidence(self):
        with self.assertRaisesRegex(ValueError, 'independent|same'):
            verify_pair(self.a, self.a, expected_bytes=65536)
        self.b.unlink();os.link(self.a, self.b)
        with self.assertRaisesRegex(ValueError, 'independent|same'):
            self.verify()

    def test_raw_boot_area_checks_length_and_hash_without_claiming_gpt(self):
        self.both(b'R' * 4096)
        try:
            result = verify_pair(self.a, self.b, expected_bytes=4096, gpt=False)
        except TypeError:
            self.fail('Raw eMMC boot-region verification is not implemented')
        self.assertTrue(result['verified'])
        self.assertFalse(result['gpt_verified'])
        self.assertEqual(result['partitions'], [])

    def test_user_area_still_requires_valid_gpt(self):
        self.both(b'\0' * 65536)
        with self.assertRaisesRegex(ValueError, 'GPT signature'):
            self.verify()


if __name__ == '__main__':
    unittest.main()
