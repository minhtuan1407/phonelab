"""Isolated checks for the Vsmart storage and HTTPS supervisor."""
import ctypes
import fcntl
import http.client
import json
import os
from pathlib import Path
import re
import socket
import stat
import struct
import sys

SYS = Path("/sys")
PROC = Path("/proc")
USB = Path("/dev/bus/usb")
RELEASE = Path("/native/immich343-20261218")
USBDEVFS_CONTROL = 0xC0185500  # Android ARM64, 24-byte usbdevfs_ctrltransfer


def require(ok):
    if not ok:
        raise ValueError("recovery precondition failed")


def read(path):
    return path.read_text().strip()


def live_profile(expected):
    # A manual maintenance profile also has a working administration socket.
    # Compare the full active document in memory, without printing it.
    require(isinstance(expected, dict) and expected.get("apps", {}).get("http"))
    client = http.client.HTTPConnection("localhost", timeout=3)
    try:
        client.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        client.sock.settimeout(3)
        client.sock.connect(str(RELEASE / "root/edge/work/admin.sock"))
        client.request("GET", "/config/")
        response = client.getresponse()
        require(response.status == 200 and json.loads(response.read(1024 * 1024)) == expected)
    finally:
        client.close()


def product(path):
    return read(path / "idVendor") + ":" + read(path / "idProduct")


def location(blk, hub, port, bridge, model):
    # The enclosure models alone cannot distinguish the two members.
    leaf = hub / (hub.name + "." + port)
    require(leaf.resolve(strict=True) == leaf and product(leaf) == bridge)
    require(read(leaf / "authorized") == "1" and read(leaf / "maxchild") == "0")
    require(read(leaf / "bDeviceClass") == "00" and read(leaf / "bNumInterfaces") == "1")
    interface = leaf / (leaf.name + ":1.0")
    require((interface / "driver").resolve(strict=True) == SYS / "bus/usb/drivers/usb-storage")
    require([read(interface / f) for f in ("bInterfaceClass", "bInterfaceSubClass", "bInterfaceProtocol")]
            == ["08", "06", "50"])
    dev = blk / "device"
    scsi = dev.resolve(strict=True).relative_to(interface)
    match = re.fullmatch(r"host(\d+)/target\1:0:0/\1:0:0:0", str(scsi))
    require(match and read(dev / "model") == model)
    require(read(dev / "ioerr_cnt") == "0x0" and read(dev / "state") == "running")
    return match[1]


def frozen(blue, black, sample):
    require(read(blue / "stat").split()[8] == "0" and read(blue / "inflight").split() == ["0", "0"])
    fields = read(black / "stat").split()
    reads, writes = read(black / "inflight").split()
    require(reads == fields[8] and int(reads) > 0 and writes == "0")
    counts = [fields[i] for i in (0, 2, 4, 6, 8)]
    require(":".join([*counts, reads, writes, read(black / "device/iodone_cnt")]) == sample)


def check_handles(blue, black, leader, host, protected):
    # Match both the canonical mounts and any aliases in the admin namespace.
    peer = read(blue / (blue.name + "1/dev"))
    target = read(black / (black.name + "1/dev"))
    ids = set()
    black_ids = set()
    peer_ids = set()
    rows = [line.split() for line in (PROC / "1/mountinfo").read_text().splitlines()]
    device_fs, = [f[2] for f in rows if f[4] == "/dev"]
    device_mounts = {f[0] for f in rows if f[2] == device_fs}
    ntfs = {"/dev/block/" + black.name + "1"}
    if not protected:
        ntfs.add("/dev/block/" + blue.name + "1")
    for fields in rows:
        ident, device = fields[0], fields[2]
        if device == peer:
            peer_ids.add(ident)
        if device == target:
            black_ids.add(ident)
        if fields[-3:-1] == ["fuse.mergerfs", "Immich"]:
            ids.add(ident)
    require(ids and black_ids and bool(peer_ids) != protected)
    ids.update(black_ids | peer_ids)
    waiting = set()
    for proc in PROC.glob("[0-9]*"):
        try:
            comm = read(proc / "comm")
            if comm == "scsi_eh_" + host and read(proc / "wchan") == "device_reset":
                waiting.add("scsi")
            if comm == "usb-storage" and read(proc / "wchan") == "usb_sg_wait":
                waiting.add("usb")
            status = dict(line.split(":", 1) for line in read(proc / "status").splitlines() if ":" in line)
            if status["Uid"].split()[0] == "57042":
                # After TERM a defunct worker can still wait for a FUSE read.
                require((proc.name == leader and comm == "tini") or status["State"].split()[0] == "Z")
            for entry in (proc / "fdinfo").iterdir():
                try:
                    info = dict(line.split(":", 1) for line in read(entry).splitlines() if ":" in line)
                except (FileNotFoundError, ProcessLookupError):
                    continue
                mount = info.get("mnt_id", "").strip()
                require(mount.isdecimal() and "flags" in info)
                if mount in ids:
                    require(comm == "mergerfs" and mount in black_ids and int(info["flags"], 8) & 3 == 0)
                elif mount in device_mounts:
                    # Include raw handles under the admin bind of /dev. Each
                    # mounted partition must have exactly its NTFS driver.
                    try:
                        path = os.readlink(proc / "fd" / entry.name)
                    except (FileNotFoundError, ProcessLookupError):
                        continue
                    if path.startswith("/dev/block/sd"):
                        require(comm == "ntfs-3g" and path in ntfs)
                        ntfs.remove(path)
        except (FileNotFoundError, ProcessLookupError):
            # A process that went away cannot issue more writes.
            if proc.exists():
                raise
    require(not ntfs and waiting == {"scsi", "usb"})


def permitted(ticket, enrollment):
    require(read(ticket / "boot") == read(PROC / "sys/kernel/random/boot_id"))
    require(read(SYS / "class/dual_role_usb/dual-role-type_c_port0/data_role") == "host")
    for flag in (".boot-paused", ".no-uploads", ".no-public"):
        require(not (RELEASE / flag).exists())
    for path, value in enrollment.items():
        require(not path.is_symlink() and read(path) == value)


def verify_node(fd, hub):
    info = os.fstat(fd)
    require(stat.S_ISCHR(info.st_mode))
    require(read(hub / "dev") == f"{os.major(info.st_rdev)}:{os.minor(info.st_rdev)}")


def port_ready(fd, port):
    buf = ctypes.create_string_buffer(4)
    packet = bytearray(struct.pack("=BBHHHI4xQ", 0xa3, 0, 0, port, 4, 1500, ctypes.addressof(buf)))
    require(fcntl.ioctl(fd, USBDEVFS_CONTROL, packet, True) == 4)
    # USB 2 high speed, powered, enabled, connected. No pending port changes.
    require(struct.unpack("<HH", buf.raw) == (0x503, 0))


def recover(action, blue_name, black_name, leader, sample):
    require(action in {"check", "interrupt"} and ctypes.sizeof(ctypes.c_void_p) == 8)
    require(leader.isdecimal() and int(leader) > 1)
    require(all(re.fullmatch("sd[a-z]", name) for name in (blue_name, black_name)))
    require({p.name for p in (SYS / "block").glob("sd?")} == {blue_name, black_name})
    blue = SYS / "block" / blue_name
    black = SYS / "block" / black_name
    ticket = RELEASE / "run/boot-incomplete"
    pin = RELEASE / "private/black-read-recovery"
    enrollment = {p: read(p) for p in (pin, RELEASE / "private/reconnect.sha256")}
    permitted(ticket, enrollment)
    hub_name, hub_id, bridge, blue_port, black_port = enrollment[pin].split()
    require(re.fullmatch(r"[1-9]\d*-[1-9]\d*(?:\.[1-9]\d*)*", hub_name))
    hub = (SYS / "bus/usb/devices" / hub_name).resolve(strict=True)
    require(hub.name == hub_name and read(hub / "bDeviceClass") == "09" and product(hub) == hub_id)
    require(blue_port != black_port and all(p.isdecimal() and 0 < int(p) <= int(read(hub / "maxchild"))
                                            for p in (blue_port, black_port)))
    location(blue, hub, blue_port, bridge, "00LPVX-75V0TT0")
    host = location(black, hub, black_port, bridge, "00LPLX-60ZNTT1")
    frozen(blue, black, sample)
    check_handles(blue, black, leader, host, action == "interrupt")
    if action == "check":
        return

    require(read(blue / "ro") == read(blue / (blue_name + "1/ro")) == "1")
    bus = int(read(hub / "busnum"))
    address = int(read(hub / "devnum"))
    port = int(black_port)
    fd = os.open(USB / f"{bus:03}/{address:03}", os.O_RDWR | os.O_CLOEXEC | os.O_NOFOLLOW)
    try:
        verify_node(fd, hub)
        port_ready(fd, port)
        frozen(blue, black, sample)
        with (ticket / "black-once").open("x") as out:
            out.write("One WD Black data interruption requested\n")
            out.flush()
            os.fsync(out.fileno())
        directory = os.open(ticket, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
        verify_node(fd, hub)
        port_ready(fd, port)
        require(location(black, hub, black_port, bridge, "00LPLX-60ZNTT1") == host)
        location(blue, hub, blue_port, bridge, "00LPVX-75V0TT0")
        require(read(blue / "ro") == read(blue / (blue_name + "1/ro")) == "1")
        permitted(ticket, enrollment)
        frozen(blue, black, sample)
        # CLEAR_FEATURE(PORT_ENABLE) on this downstream data port only. No
        # power request, device reset, hub reset or second attempt.
        packet = bytearray(struct.pack("=BBHHHI4xQ", 0x23, 1, 1, port, 0, 1500, 0))
        require(fcntl.ioctl(fd, USBDEVFS_CONTROL, packet, True) == 0)
    finally:
        os.close(fd)


if __name__ == "__main__":
    try:
        if sys.argv[1:] == ["live-profile"]:
            live_profile(json.load(sys.stdin))
        else:
            recover(*sys.argv[1:])
    except (OSError, ValueError, KeyError, IndexError, TypeError, http.client.HTTPException) as error:
        sys.exit("Recovery check stopped: " + type(error).__name__)
