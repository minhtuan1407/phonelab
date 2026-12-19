"""Only approved file bytes may enter an approved firmware range."""

from pathlib import Path
import hashlib
import tempfile
import unittest

try:
    from tools.planned_write import ImageWrite, PlannedWriteUSB
except ModuleNotFoundError as error:
    if error.name != 'tools.planned_write':
        raise
    ImageWrite = PlannedWriteUSB = None


class USBWriter:
    def __init__(self):
        self.packets = []
        self.reject = False

    def write(self, packet, pktsize=None):
        self.packets.append(packet)
        return not self.reject


class PlannedWriteTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(PlannedWriteUSB, 'Approved-image write protection is not implemented')
        self.temp = tempfile.TemporaryDirectory();self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name) / 'payload.bin'
        self.data = b'A' * 1024;self.path.write_bytes(self.data)
        self.sha = hashlib.sha256(self.data).hexdigest()
        self.usb = USBWriter()

    def guard(self, images=None):
        g = PlannedWriteUSB(self.usb, images or [ImageWrite(self.path, 8, self.sha)], sector_limit=128)
        self.addCleanup(g.close)
        return g

    def program(self, start=8, count=2, lun=0):
        return f'<data><program SECTOR_SIZE_IN_BYTES="512" physical_partition_number="{lun}" start_sector="{start}" num_partition_sectors="{count}"/></data>'

    def test_approved_file_stream_and_usb_terminators_are_forwarded(self):
        g = self.guard();packets = [self.program(), self.data[:512], b'', self.data[512:], b'']
        for packet in packets:self.assertTrue(g.write(packet))
        result = g.finish()
        self.assertEqual(self.usb.packets, packets)
        self.assertEqual(result[0]['start_sector'], 8)
        self.assertEqual(result[0]['sectors'], 2)
        self.assertEqual(result[0]['sha256'], self.sha)

    def test_wrong_range_or_physical_partition_never_reaches_device(self):
        for start, count, lun in [(9, 2, 0), (8, 3, 0), (8, 2, 1)]:
            g = self.guard()
            with self.assertRaises(PermissionError):g.write(self.program(start, count, lun))
        self.assertEqual(self.usb.packets, [])

    def test_unapproved_payload_is_rejected_before_any_data_write(self):
        g = self.guard();g.write(self.program())
        with self.assertRaises(PermissionError):g.write(b'B' * 512)
        self.assertEqual(self.usb.packets, [self.program()])
        with self.assertRaises(PermissionError):g.write(self.data[:512])

    def test_missing_or_extra_usb_terminators_fail_closed(self):
        g = self.guard();g.write(self.program());g.write(self.data[:512])
        with self.assertRaises(PermissionError):g.write(self.data[512:])
        self.assertEqual(len(self.usb.packets), 2)
        other = self.guard()
        with self.assertRaises(PermissionError):other.write(b'')

    def test_bad_hash_is_rejected_before_a_program_command(self):
        with self.assertRaises(ValueError):self.guard([ImageWrite(self.path, 8, '0' * 64)])
        self.assertEqual(self.usb.packets, [])

    def test_overlapping_or_out_of_bounds_image_plans_are_rejected(self):
        for images in [[ImageWrite(self.path, 8, self.sha), ImageWrite(self.path, 9, self.sha)],
                       [ImageWrite(self.path, 127, self.sha)]]:
            with self.assertRaises(ValueError):self.guard(images)
        self.assertEqual(self.usb.packets, [])

    def test_changed_source_is_rejected_before_programming(self):
        g = self.guard();self.path.write_bytes(b'B' * 1024)
        with self.assertRaises(PermissionError):g.write(self.program())
        self.assertEqual(self.usb.packets, [])

    def test_no_write_phase_is_inferred_from_raw_bytes(self):
        g = self.guard()
        with self.assertRaises(PermissionError):g.write(self.data)
        self.assertEqual(self.usb.packets, [])

    def test_erase_and_patch_remain_forbidden(self):
        for tag in ['erase','patch','setbootablestoragedrive','power']:
            g = self.guard()
            with self.assertRaises(PermissionError):g.write(f'<data><{tag}/></data>')
        self.assertEqual(self.usb.packets, [])

    def test_partial_or_missing_images_cannot_be_reported_complete(self):
        g = self.guard();g.write(self.program());g.write(self.data[:512]);g.write(b'')
        with self.assertRaises(PermissionError):g.finish()

    def test_transport_failure_latches_incomplete_state(self):
        g = self.guard();g.write(self.program());self.usb.reject = True
        with self.assertRaises(OSError):g.write(self.data[:512])
        self.usb.reject = False
        with self.assertRaises(PermissionError):g.write(self.data[:512])
        with self.assertRaises(PermissionError):g.finish()


if __name__ == '__main__':
    unittest.main()
