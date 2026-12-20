"""Only simulated sysfs, procfs and USB control transfers. No attached hardware."""
import ctypes
import importlib.util
import os
from pathlib import Path
import struct
import tempfile
import unittest
from unittest.mock import MagicMock, patch

SOURCE = Path(__file__).resolve().parents[1] / "native/immich343-stall.py"
SPEC = importlib.util.spec_from_file_location("stall", SOURCE)
stall = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(stall)


class PortSafety(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = self.root = Path(temp.name)
        for name, value in (("SYS", root / "sys"), ("PROC", root / "proc"),
                            ("USB", root / "dev"), ("RELEASE", root / "release")):
            override = patch.object(stall, name, value)
            override.start()
            self.addCleanup(override.stop)
        self.ticket = root / "release/run/boot-incomplete"
        self.ticket.mkdir(parents=True)
        self.write(self.ticket / "boot", "test-session")
        self.write("proc/sys/kernel/random/boot_id", "test-session")
        self.write("release/private/reconnect.sha256", "hold live")
        self.write("sys/class/dual_role_usb/dual-role-type_c_port0/data_role", "host")
        self.write("release/private/black-read-recovery", "2-4.1 1234:5678 9999:1234 2 3")
        self.hub = root / "sys/bus/usb/devices/2-4.1"
        for attr, v in {"bDeviceClass": "09", "maxchild": 4, "busnum": 2, "devnum": 9,
                        "dev": "189:136", "idVendor": "1234", "idProduct": "5678"}.items():
            self.write(self.hub / attr, v)
        for disk, port, host, num, model in (("sdc", 2, 5, 32, "00LPVX-75V0TT0"),
                                            ("sda", 3, 3, 0, "00LPLX-60ZNTT1")):
            leaf = self.hub / f"2-4.1.{port}"
            for attr, v in {"bDeviceClass": "00", "bNumInterfaces": "1", "maxchild": 0,
                            "authorized": 1, "idVendor": "9999", "idProduct": "1234"}.items():
                self.write(leaf / attr, v)
            interface = leaf / (leaf.name + ":1.0")
            for k, v in (("bInterfaceClass", "08"), ("bInterfaceSubClass", "06"), ("bInterfaceProtocol", "50")):
                self.write(interface / k, v)
            driver = root / "sys/bus/usb/drivers/usb-storage"
            driver.mkdir(parents=True, exist_ok=True)
            (interface / "driver").symlink_to(driver)
            device = interface / f"host{host}/target{host}:0:0/{host}:0:0:0"
            self.write(device / "model", model)
            self.write(device / "state", "running")
            self.write(device / "iodone_cnt", "0xa1")
            self.write(device / "ioerr_cnt", "0x0")
            blk = root / "sys/block" / disk
            blk.mkdir(parents=True)
            (blk / "device").symlink_to(device)
            self.write(blk / "dev", f"8:{num}")
            self.write(blk / f"{disk}1/dev", f"8:{num+1}")
            self.write(blk / "ro", int(disk == "sdc"))
            self.write(blk / f"{disk}1/ro", int(disk == "sdc"))
            self.write(blk / "inflight", "0 0" if disk == "sdc" else "4 0")
            self.write(blk / "stat", "10 0 800 3 7 0 400 1 " + ("0" if disk == "sdc" else "4") + " 100 200")
        self.write("proc/1/mountinfo",
                   "17 1 0:16 / /dev rw - tmpfs tmpfs rw\n"
                   "18 1 0:16 / /admin/dev rw - tmpfs tmpfs rw\n"
                   "29 1 8:1 / /media/Black rw - fuseblk /dev/block/sda1 rw\n"
                   "33 1 0:38 / /media/Pool rw - fuse.mergerfs Immich rw\n"
                   "34 1 0:38 / /media/upload rw - fuse.mergerfs Immich rw\n"
                   "35 1 0:38 / /admin/alias rw - fuse.mergerfs Immich rw")
        self.process(1, "init")
        self.process(45, "scsi_eh_3", "device_reset")
        self.process(46, "usb-storage", "usb_sg_wait")
        self.process(47, "mergerfs")
        self.write("proc/47/fdinfo/5", "flags: 0100000\nmnt_id: 29")
        self.process(48, "ntfs-3g")
        self.raw_handle(48, "sda1", "18")
        self.process(60, "tini", uid=57042)
        self.process(61, "immich", uid=57042, state="Z")
        self.args = ("sdc", "sda", "60", "10:800:7:400:4:4:0:0xa1")
        self.write("dev/002/009", "")
        self.requests = []
        self.status = (0x503, 0)

    def write(self, path, data):
        p = self.root / path
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(f"{data}\n")

    def process(self, pid, comm, wchan="0", uid=0, state="S"):
        self.write(f"proc/{pid}/comm", comm)
        self.write(f"proc/{pid}/wchan", wchan)
        self.write(f"proc/{pid}/status", f"State:\t{state}\nUid:\t{uid} {uid} {uid} {uid}")
        (self.root / f"proc/{pid}/fdinfo").mkdir(exist_ok=True)

    def raw_handle(self, pid, disk, mount):
        self.write(f"proc/{pid}/fdinfo/9", f"flags: 0400002\nmnt_id: {mount}")
        link = self.root / f"proc/{pid}/fd/9"
        link.parent.mkdir()
        link.symlink_to("/dev/block/" + disk)

    def test_stale_boot_or_operator_hold_blocks_interrupt(self):
        self.write(self.ticket / "boot", "previous-session")
        self.refuse()
        self.write(self.ticket / "boot", "test-session")
        self.write("release/.boot-paused", "")
        self.refuse()

    def test_raw_device_writer_also_blocks_interrupt(self):
        self.process(92, "writer")
        self.raw_handle(92, "sda", "17")
        self.refuse()

    def test_missing_ntfs_process_or_unreadable_fd_fields_block_interrupt(self):
        self.write("proc/48/comm", "other")
        self.refuse()
        self.write("proc/48/comm", "ntfs-3g")
        self.write("proc/47/fdinfo/5", "flags: 0100002")
        self.refuse()

    def test_operator_withdraws_permission_during_hub_check(self):
        def withdraw(*args):
            (self.root / "release/private/black-read-recovery").unlink(missing_ok=True)
            return self.port_transfer(*args)
        with patch.object(stall, "verify_node"), patch.object(stall.fcntl, "ioctl", withdraw):
            with self.assertRaises((ValueError, OSError)):
                stall.recover("interrupt", *self.args)
        self.assertEqual(self.requests, [])

    def test_check_requires_both_mounts_and_never_opens_the_hub(self):
        self.process(98, "ntfs-3g")
        self.raw_handle(98, "sdc1", "18")
        with (self.root / "proc/1/mountinfo").open("a") as f:
            f.write("39 1 8:33 / /media/Blue rw - fuseblk /dev/block/sdc1 rw\n")
        with patch.object(stall.fcntl, "ioctl") as transfer:
            stall.recover("check", *self.args)
            transfer.assert_not_called()
        self.assertFalse((self.ticket / "black-once").exists())

    def test_wrong_role_or_write_to_black_during_hub_check(self):
        self.write("sys/class/dual_role_usb/dual-role-type_c_port0/data_role", "device")
        self.refuse()
        self.write("sys/class/dual_role_usb/dual-role-type_c_port0/data_role", "host")
        self.write("proc/47/fdinfo/5", "flags: 0100002\nmnt_id: 29")
        self.refuse()

    def port_transfer(self, fd, opcode, packet, mutate):
        self.assertEqual(opcode, 0xc0185500)
        self.assertTrue(mutate)
        typ, req, value, port, length, timeout, data = struct.unpack("=BBHHHI4xQ", packet)
        self.assertEqual(port, 3)
        if typ == 0xa3 and req == 0 and value == 0 and length == 4:
            ctypes.memmove(data, struct.pack("<HH", *self.status), 4)
            return 4
        self.assertTrue((self.ticket / "black-once").exists())
        self.requests.append((typ, req, value, port, length))
        return 0

    def act(self):
        with patch.object(stall, "verify_node") as verify, patch.object(stall.fcntl, "ioctl", self.port_transfer):
            stall.recover("interrupt", *self.args)
            verify.assert_called()

    def refuse(self):
        with self.assertRaises((ValueError, OSError)):
            self.act()
        self.assertEqual(self.requests, [])

    def test_only_disable_one_enrolled_port_once(self):
        self.act()
        self.assertEqual(self.requests, [(0x23, 1, 1, 3, 0)])
        with self.assertRaises((ValueError, OSError)):
            self.act()
        self.assertEqual(len(self.requests), 1)

    def test_different_controller_or_swapped_ports(self):
        for entry in ("2-4.1 1234:5678 9999:1234 3 2", "2-4.1 1234:ffff 9999:1234 2 3",
                      "2-4.1 1234:5678 9999:1234 3 3", "2-4.1 1234:5678 9999:1234 2 18"):
            self.write("release/private/black-read-recovery", entry)
            self.refuse()

    def test_active_writer_through_admin_alias(self):
        self.process(82, "other")
        self.write("proc/82/fdinfo/8", "flags: 0100002\nmnt_id: 35")
        self.refuse()

    def test_running_app_or_reused_leader_refused(self):
        self.process(61, "immich", uid=57042, state="S")
        self.refuse()
        self.process(61, "immich", uid=57042, state="Z")
        self.process(60, "different", uid=57042)
        self.refuse()

    def test_any_pending_write_or_progress_cancels(self):
        self.write("sys/block/sda/inflight", "3 1")
        self.refuse()
        self.write("sys/block/sda/inflight", "4 0")
        self.write("sys/block/sda/device/iodone_cnt", "0xa2")
        self.refuse()

    def test_peer_must_be_unmounted_and_protected(self):
        self.write("sys/block/sdc/ro", "0")
        self.refuse()
        self.write("sys/block/sdc/ro", "1")
        with (self.root / "proc/1/mountinfo").open("a") as f:
            f.write("39 1 8:33 / /media/Blue rw - fuseblk /dev/block/sdc1 rw\n")
        self.refuse()

    def test_scsi_error_handler_must_match_the_black(self):
        self.write("proc/45/comm", "scsi_eh_5")
        self.refuse()

    def test_transfer_must_be_stuck(self):
        self.write("proc/46/wchan", "usb_stor_control_thread")
        self.refuse()

    def test_port_changed_or_overcurrent(self):
        for status in ((0x50b, 0), (0x503, 1), (0x501, 0)):
            self.status = status
            self.refuse()

    def test_device_node_is_checked_before_any_operation(self):
        with self.assertRaises((ValueError, OSError)), patch.object(stall.fcntl, "ioctl", self.port_transfer):
            stall.recover("interrupt", *self.args)
        self.assertEqual(self.requests, [])

    def test_progress_while_reading_hub_status_aborts(self):
        def advance(*args):
            self.write("sys/block/sda/device/iodone_cnt", "0xa3")
            return self.port_transfer(*args)
        with patch.object(stall, "verify_node"), patch.object(stall.fcntl, "ioctl", advance):
            with self.assertRaises((ValueError, OSError)):
                stall.recover("interrupt", *self.args)
        self.assertEqual(self.requests, [])

    def test_live_profile_must_equal_the_actual_running_configuration(self):
        response = MagicMock()
        response.status = 200
        connection = MagicMock()
        connection.getresponse.return_value = response
        with patch("http.client.HTTPConnection", return_value=connection), patch("socket.socket"):
            response.read.return_value = b'{"apps":{"http":{"tls":1}}}'
            stall.live_profile({"apps": {"http": {"tls": 1}}})
            connection.request.assert_called_once_with("GET", "/config/")
            with self.assertRaises(ValueError):
                stall.live_profile({"apps": {"http": {"tls": 2}}})
            response.status = 503
            with self.assertRaises(ValueError):
                stall.live_profile({"apps": {"http": {"tls": 1}}})
