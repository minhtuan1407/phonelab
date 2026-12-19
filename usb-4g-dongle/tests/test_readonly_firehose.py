"""A rejected backup command must never reach the USB writer."""

import unittest

try:
    from tools.readonly_firehose import ReadOnlyUSB
except ModuleNotFoundError as error:
    if error.name != "tools.readonly_firehose":
        raise
    ReadOnlyUSB = None


class USBWriter:
    def __init__(self):
        self.writes = []
        self.timeout = 1000

    def write(self, packet, pktsize=None):
        self.writes.append((packet, pktsize))
        return True

    def read(self, **kwargs):
        return b"device reply"


class ReadOnlyFirehoseTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(ReadOnlyUSB, "The backup command guard is not implemented")
        self.usb = USBWriter()
        self.guard = ReadOnlyUSB(self.usb, sector_limit=4096)

    def test_read_reaches_transport_unchanged(self):
        packet = b'<data><read SECTOR_SIZE_IN_BYTES="512" num_partition_sectors="32" physical_partition_number="0" start_sector="64" /></data>'
        self.assertTrue(self.guard.write(packet, pktsize=1024))
        self.assertEqual(self.usb.writes, [(packet, 1024)])

    def test_configuration_and_storage_queries_are_allowed(self):
        for command in ["configure", "getstorageinfo", "nop"]:
            packet = f'<?xml version="1.0"?><data><{command} /></data>'
            self.assertTrue(self.guard.write(packet))
        self.assertEqual(len(self.usb.writes), 3)

    def test_storage_mutations_never_reach_transport(self):
        for command in ["program", "erase", "patch", "setbootablestoragedrive", "power"]:
            with self.subTest(command=command):
                with self.assertRaises(PermissionError):
                    self.guard.write(f'<data><{command} /></data>')
        self.assertEqual(self.usb.writes, [])

    def test_mixed_read_and_write_is_rejected_entirely(self):
        with self.assertRaises(PermissionError):
            self.guard.write('<data><nop/><erase /></data>')
        self.assertEqual(self.usb.writes, [])

    def test_binary_and_malformed_packets_are_rejected(self):
        for packet in [b'raw image payload', b'<data><read', b'<other><nop/></other>', b'<data/>']:
            with self.subTest(packet=packet):
                with self.assertRaises(PermissionError):
                    self.guard.write(packet)
        self.assertEqual(self.usb.writes, [])

    def test_entities_and_oversized_xml_are_rejected(self):
        for packet in ['<!DOCTYPE data [<!ENTITY a "x">]><data><nop>&a;</nop></data>', '<data><nop x="' + 'a' * 20000 + '"/></data>']:
            with self.assertRaises(PermissionError):
                self.guard.write(packet)
        self.assertEqual(self.usb.writes, [])

    def test_read_requires_literal_nonnegative_sector_range(self):
        for start, count in [('NUM_DISK_SECTORS-1.', '1'), ('-1', '1'), ('0', '0'), ('0', '-1')]:
            with self.subTest(start=start, count=count):
                with self.assertRaises(PermissionError):
                    self.guard.write(f'<data><read SECTOR_SIZE_IN_BYTES="512" physical_partition_number="0" start_sector="{start}" num_partition_sectors="{count}"/></data>')
        self.assertEqual(self.usb.writes, [])

    def test_read_cannot_exceed_measured_geometry_or_select_another_lun(self):
        for start, count, lun in [('4095', '2', '0'), ('0', '1', '1')]:
            with self.assertRaises(PermissionError):
                self.guard.write(f'<data><read SECTOR_SIZE_IN_BYTES="512" physical_partition_number="{lun}" start_sector="{start}" num_partition_sectors="{count}"/></data>')
        self.assertEqual(self.usb.writes, [])

    def test_read_metadata_must_be_complete_and_supported(self):
        for attrs in ['start_sector="0"', 'SECTOR_SIZE_IN_BYTES="123" physical_partition_number="0" start_sector="0" num_partition_sectors="1"', 'SECTOR_SIZE_IN_BYTES="4096" physical_partition_number="0" start_sector="0" num_partition_sectors="1"']:
            with self.assertRaises(PermissionError):
                self.guard.write(f'<data><read {attrs}/></data>')
        self.assertEqual(self.usb.writes, [])

    def test_nested_commands_and_nonwhitespace_text_are_rejected(self):
        for packet in ['<data><nop><erase/></nop></data>', '<data>payload<nop/></data>', '<data><nop/>payload</data>']:
            with self.assertRaises(PermissionError):
                self.guard.write(packet)
        self.assertEqual(self.usb.writes, [])

    def test_reads_require_measured_geometry(self):
        guard = ReadOnlyUSB(self.usb)
        with self.assertRaises(PermissionError):
            guard.write('<data><read SECTOR_SIZE_IN_BYTES="512" physical_partition_number="0" start_sector="0" num_partition_sectors="1"/></data>')
        self.assertEqual(self.usb.writes, [])

    def test_explicit_boot_region_uses_its_own_bounds_and_partition(self):
        try:
            guard = ReadOnlyUSB(self.usb, sector_limit=16, physical_partition=1)
        except TypeError:
            self.fail('Explicit measured boot-region selection is not implemented')
        packet = '<data><read SECTOR_SIZE_IN_BYTES="512" physical_partition_number="1" start_sector="0" num_partition_sectors="16"/></data>'
        self.assertTrue(guard.write(packet))
        for lun, count in [(0, 1), (1, 17), (2, 1)]:
            with self.assertRaises(PermissionError):
                guard.write(f'<data><read SECTOR_SIZE_IN_BYTES="512" physical_partition_number="{lun}" start_sector="0" num_partition_sectors="{count}"/></data>')
        self.assertEqual(self.usb.writes, [(packet, None)])

    def test_reads_and_timeout_updates_are_forwarded(self):
        self.guard.timeout = 50
        self.assertEqual(self.usb.timeout, 50)
        self.assertEqual(self.guard.read(length=48), b"device reply")


if __name__ == '__main__':
    unittest.main()
